package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/hirotomasato/autoclawpi/internal/db"
)

// API 测试面板：在合规的同一套 /v1 handler 上，用选中的密钥 + 选中的模型
// 发一条真实 chat completion，把回复、耗时、token 用量返回给页面。

// handleAPITestPage 渲染独立的「测试」页面（侧栏 /api/test）。
func (s *Server) handleAPITestPage(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "api_test.html", "api_test", map[string]any{})
}

// handleAPITestModels 返回测试面板可选的模型（总览页同一份目录缓存）与密钥列表。
func (s *Server) handleAPITestInfo(w http.ResponseWriter, r *http.Request) {
	keys, _ := db.ListAPIKeys()
	type keyOpt struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		Key      string `json:"key"`
		Enabled  bool   `json:"enabled"`
		IsMaster bool   `json:"is_master,omitempty"`
	}
	opts := make([]keyOpt, 0, len(keys)+1)
	for _, k := range keys {
		opts = append(opts, keyOpt{ID: k.ID, Name: k.Name, Key: k.Key, Enabled: k.Enabled})
	}
	if s.apiKey != "" {
		opts = append(opts, keyOpt{ID: 0, Name: "主密钥（启动参数）", Key: s.apiKey, Enabled: true, IsMaster: true})
	}
	cache := loadModelsCache()
	models := []ModelRow{}
	if cache != nil {
		models = cache.Models
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"keys":   opts,
		"models": models,
	})
}

// handleAPITestChat 用选中的密钥调用 /v1/chat/completions（流式），返回聚合结果。
func (s *Server) handleAPITestChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "msg": "仅支持 POST"})
		return
	}
	var req struct {
		KeyID  int64  `json:"key_id"`
		Key    string `json:"key"`
		Model  string `json:"model"`
		Prompt string `json:"prompt"`
		Stream bool   `json:"stream"`
		MaxTok int    `json:"max_tokens"`
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if err := json.Unmarshal(b, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "msg": "请求体不是 JSON"})
		return
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "请输入要发送的内容"})
		return
	}
	if req.Model == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "请选择模型"})
		return
	}
	// 解析要用的密钥：优先用 key_id 指向的面板 key，否则用传入的 key 文本
	key := strings.TrimSpace(req.Key)
	if req.KeyID > 0 {
		keys, _ := db.ListAPIKeys()
		for _, k := range keys {
			if k.ID == req.KeyID {
				if !k.Enabled {
					writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "这把密钥已停用，请先启用再测试"})
					return
				}
				key = k.Key
				break
			}
		}
	}
	if key == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "请选择一把 API 密钥"})
		return
	}
	if s.apiHandler == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "服务端未启用 /v1 处理器，无法测试"})
		return
	}
	stream := req.Stream
	payload := map[string]any{
		"model":    req.Model,
		"stream":   stream,
		"messages": []map[string]any{{"role": "user", "content": prompt}},
	}
	if req.MaxTok > 0 {
		payload["max_tokens"] = req.MaxTok
	}
	body, _ := json.Marshal(payload)
	httpReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	httpReq = httpReq.WithContext(r.Context())
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()

	start := time.Now()
	s.apiHandler.ServeHTTP(rec, httpReq)
	elapsed := time.Since(start).Milliseconds()

	raw := rec.Body.Bytes()
	if rec.Code >= 400 {
		msg := fmt.Sprintf("上游错误（HTTP %d）", rec.Code)
		var e struct {
			Error struct {
				Message string `json:"message"`
				Type    string `json:"type"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error.Message != "" {
			msg = e.Error.Message
			if e.Error.Type != "" {
				msg = e.Error.Type + "：" + e.Error.Message
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": msg, "http_status": rec.Code, "elapsed_ms": elapsed})
		return
	}

	out := strings.TrimSpace(string(raw))
	content := ""
	usage := map[string]any{}
	if stream {
		// 解析 SSE，聚合 delta.content
		var sb strings.Builder
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "" || data == "[DONE]" {
				continue
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
				} `json:"choices"`
				Usage map[string]any `json:"usage"`
			}
			if json.Unmarshal([]byte(data), &chunk) != nil {
				continue
			}
			for _, c := range chunk.Choices {
				sb.WriteString(c.Delta.Content)
			}
			if chunk.Usage != nil {
				usage = chunk.Usage
			}
		}
		content = sb.String()
		if content == "" {
			// 没解析到 delta，退化为原始文本
			content = out
		}
	} else {
		var resp struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage map[string]any `json:"usage"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &resp); err == nil {
			if resp.Error != nil && resp.Error.Message != "" {
				writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "上游返回错误：" + resp.Error.Message, "elapsed_ms": elapsed})
				return
			}
			if len(resp.Choices) > 0 {
				content = resp.Choices[0].Message.Content
			}
			if resp.Usage != nil {
				usage = resp.Usage
			}
		}
		if content == "" {
			content = out
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"content":    content,
		"elapsed_ms": elapsed,
		"usage":      usage,
		"model":      req.Model,
	})
}
