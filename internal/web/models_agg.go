package web

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hirotomasato/autoclawpi/internal/db"
)

// 模型目录聚合：从每个启用账号调上游 autoclaw-model-config，把各账号可见的
// 模型合并成一个列表（去重），显示在总览页。结果缓存在内存 + config 表
// （models_catalog），刷新按钮触发重新拉取。
const cfgModelsCatalog = "models_catalog"

// ModelRow 是总览页模型列表里的一行。
type ModelRow struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Reasoning   bool     `json:"reasoning"`
	Image       bool     `json:"image"`
	Context     int      `json:"context_window,omitempty"`
	MaxTokens   int      `json:"max_tokens,omitempty"`
	CreditRate  float64  `json:"credit_factor,omitempty"`
	AccountList []string `json:"accounts,omitempty"`
}

// ModelsCache 是落盘的缓存结构。
type ModelsCache struct {
	UpdatedAt string     `json:"updated_at"`
	Models    []ModelRow `json:"models"`
}

var modelsMu sync.RWMutex
var modelsCache *ModelsCache

// loadModelsCache 读缓存（内存优先，没有就读 config）。
func loadModelsCache() *ModelsCache {
	modelsMu.RLock()
	if modelsCache != nil {
		c := modelsCache
		modelsMu.RUnlock()
		return c
	}
	modelsMu.RUnlock()
	raw, _ := db.GetConfig(cfgModelsCatalog)
	if raw == "" {
		return nil
	}
	var c ModelsCache
	if json.Unmarshal([]byte(raw), &c) != nil {
		return nil
	}
	modelsMu.Lock()
	modelsCache = &c
	modelsMu.Unlock()
	return &c
}

func saveModelsCache(c *ModelsCache) {
	modelsMu.Lock()
	modelsCache = c
	modelsMu.Unlock()
	if b, err := json.Marshal(c); err == nil {
		_ = db.SetConfig(cfgModelsCatalog, string(b))
	}
}

// buildModelsCatalog 拉取所有启用账号的模型目录并聚合。
func (s *Server) buildModelsCatalog(ctx context.Context) (*ModelsCache, error) {
	accounts, _ := db.ListAccounts()
	byID := map[string]*ModelRow{}
	for _, a := range accounts {
		if !a.Active {
			continue
		}
		acct := a
		// token 过期时先刷新一次再拉
		list, err := s.cl.Catalog(ctx, acct.AccessToken)
		if err != nil {
			if rerr := s.refreshTokenAPI(&acct); rerr == nil {
				_ = db.UpdateAccount(&acct)
				list, err = s.cl.Catalog(ctx, acct.AccessToken)
			}
			if err != nil {
				log.Printf("[models] 账号 #%d 拉取模型目录失败：%v", a.ID, err)
				continue
			}
		}
		name := acct.Name
		if name == "" {
			name = "账号 #" + itoa(acct.ID)
		}
		for _, m := range list {
			row, ok := byID[m.ID]
			if !ok {
				row = &ModelRow{
					ID: m.ID, Name: m.Name, Reasoning: m.Reasoning, Image: m.Image,
					Context: m.ContextWindow, MaxTokens: m.MaxTokens, CreditRate: m.CreditFactor,
				}
				byID[m.ID] = row
			}
			row.AccountList = append(row.AccountList, name)
		}
	}
	out := make([]ModelRow, 0, len(byID))
	for _, r := range byID {
		sort.Strings(r.AccountList)
		out = append(out, *r)
	}
	// 稳定顺序：上游 id 排序，auto/auto-fast 靠前
	sort.SliceStable(out, func(i, j int) bool {
		return modelSortKey(out[i].ID) < modelSortKey(out[j].ID)
	})
	c := &ModelsCache{UpdatedAt: time.Now().Format("2006-01-02 15:04"), Models: out}
	saveModelsCache(c)
	return c, nil
}

func modelSortKey(id string) string {
	switch {
	case strings.HasSuffix(id, "_auto"):
		return "0" + id
	case strings.HasSuffix(id, "_auto-fast"):
		return "1" + id
	}
	return "2" + id
}

// refreshModels 供路由和页面调用：重新聚合后写回缓存。
func (s *Server) refreshModels(ctx context.Context) (*ModelsCache, error) {
	return s.buildModelsCatalog(ctx)
}

// handleModelsRefresh 刷新模型列表（POST/GET 都行），返回 JSON。
func (s *Server) handleModelsRefresh(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	c, err := s.refreshModels(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "msg": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "updated_at": c.UpdatedAt, "models": c.Models, "count": len(c.Models)})
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
