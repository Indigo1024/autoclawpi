package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/hirotomasato/autoclawpi/internal/sign"
)

// catalogPath 是官方客户端启动时读取模型目录的网关路径
// （GET <gateway>/autoclaw-proxy/proxy/autoclaw-model-config），返回
// {models:[{id,name,api,reasoning,input,contextWindow,maxTokens,
//
//	creditCostFactor,reasoningLevel,metadata}]}。
const catalogPath = "/autoclaw-proxy/proxy/autoclaw-model-config"

// CatalogModel 是模型目录里的一条（只保留面板展示需要的字段）。
type CatalogModel struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Reasoning      bool     `json:"reasoning"`
	Image          bool     `json:"image"`
	ContextWindow  int      `json:"context_window"`
	MaxTokens      int      `json:"max_tokens"`
	CreditFactor   float64  `json:"credit_factor,omitempty"`
	ReasoningLevel []string `json:"reasoning_level,omitempty"`
}

// Catalog 拉取某个账号可见的模型目录。
// 用官方客户端头（X-Version 2.0.3 / X-Channel official / X-Lang en），
// 与 magpie catalogHeaders 对齐。返回的模型按上游顺序。
func (c *Client) Catalog(ctx context.Context, accessToken string) ([]CatalogModel, error) {
	token := strings.TrimSpace(accessToken)
	token = strings.TrimPrefix(token, "Bearer ")
	if token == "" {
		return nil, fmt.Errorf("缺少 access token")
	}
	base := strings.TrimRight(c.UserAPIBase, "/")
	if base == "" {
		base = "https://autoglm-api.autoglm.ai"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+catalogPath, nil)
	if err != nil {
		return nil, err
	}
	ts := time.Now().Unix()
	req.Header.Set("Accept", "*/*")
	req.Header.Set("X-Product", "autoclaw")
	req.Header.Set("X-Version", "2.0.3")
	req.Header.Set("X-Tm", "linux")
	req.Header.Set("X-Auth-Appid", "100003")
	req.Header.Set("X-Auth-TimeStamp", fmt.Sprint(ts))
	req.Header.Set("X-Auth-Sign", sign.Sign(ts))
	req.Header.Set("X-Trace-Id", sign.UUID())
	req.Header.Set("X-Lang", "en")
	req.Header.Set("X-Channel", "official")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("模型目录 HTTP %d: %s", resp.StatusCode, truncate(body, 200))
	}
	var out struct {
		Models []json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("模型目录响应不是 JSON: %v", err)
	}
	models := make([]CatalogModel, 0, len(out.Models))
	seen := map[string]bool{}
	for _, raw := range out.Models {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			s = strings.TrimSpace(s)
			if s != "" && !seen[s] {
				seen[s] = true
				models = append(models, CatalogModel{ID: s, Name: s})
			}
			continue
		}
		var m struct {
			ID             string   `json:"id"`
			Name           string   `json:"name"`
			Reasoning      bool     `json:"reasoning"`
			Input          []string `json:"input"`
			ContextWindow  int      `json:"contextWindow"`
			MaxTokens      int      `json:"maxTokens"`
			CreditFactor   float64  `json:"creditCostFactor"`
			ReasoningLevel []string `json:"reasoningLevel"`
		}
		if json.Unmarshal(raw, &m) != nil || m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		cm := CatalogModel{
			ID:             m.ID,
			Name:           m.Name,
			Reasoning:      m.Reasoning,
			ContextWindow:  m.ContextWindow,
			MaxTokens:      m.MaxTokens,
			CreditFactor:   m.CreditFactor,
			ReasoningLevel: m.ReasoningLevel,
		}
		for _, in := range m.Input {
			if in == "image" {
				cm.Image = true
			}
		}
		if cm.Name == "" {
			cm.Name = cm.ID
		}
		models = append(models, cm)
	}
	return models, nil
}
