// Package server menyediakan endpoint OpenAI-compatible yang
// meneruskan request ke proxy inference AutoClaw dengan round-robin multi-akun.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hirotomasato/autoclawpi/internal/client"
	"github.com/hirotomasato/autoclawpi/internal/db"
)

// Server adalah proxy server OpenAI-compatible.
type Server struct {
	cl      *client.Client
	rrIndex int
	mu      sync.Mutex
	apiKey  string
	limiter *RateLimiter
}

// New membuat server baru.
func New(cl *client.Client) *Server {
	return &Server{
		cl:      cl,
		rrIndex: 0,
		limiter: NewRateLimiter(1.0/1.5, 3), // default: 1 req/1.5s, burst 3
	}
}

// WithRateLimit mengatur rate limiter (token/detik + burst).
func (s *Server) WithRateLimit(ratePerSec float64, burst int) *Server {
	if ratePerSec > 0 && burst > 0 {
		s.limiter = NewRateLimiter(ratePerSec, burst)
	}
	return s
}

// WithAPIKey mengatur API key untuk proteksi endpoint.
func (s *Server) WithAPIKey(key string) *Server {
	if key != "" {
		s.apiKey = key
	}
	return s
}

// Handler mengembalikan http.Handler yang menangani route OpenAI.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", s.wrapAuth(s.handleChat))
	mux.HandleFunc("/v1/models", s.wrapAuth(s.handleModels))
	mux.HandleFunc("/v1/models/", s.wrapAuth(s.handleModelDetail))
	mux.HandleFunc("/healthz", s.handleHealth)
	return mux
}

// corsHeaders melengkapi respons /v1/* agar klien browser bisa memanggil langsung.
func corsHeaders(h http.Header) {
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, x-api-key, api-key, OpenAI-Organization")
	h.Set("Access-Control-Max-Age", "86400")
}

// wrapAuth melindungi endpoint dengan API key jika dikonfigurasi.
// Menerima Authorization: Bearer <key> maupun x-api-key / api-key.
func (s *Server) wrapAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			corsHeaders(w.Header())
			w.WriteHeader(http.StatusNoContent)
			return
		}
		corsHeaders(w.Header())
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		got = strings.TrimSpace(got)
		if got == "" {
			got = strings.TrimSpace(r.Header.Get("x-api-key"))
		}
		if got == "" {
			got = strings.TrimSpace(r.Header.Get("api-key"))
		}
		// 面板里创建的 API Key（/api 页面）优先匹配；同时兼容启动参数里的主 key。
		keyID := int64(0)
		if got != "" {
			if k, err := db.FindEnabledAPIKey(got); err == nil && k != nil {
				keyID = k.ID
				db.TouchAPIKey(k.ID)
			}
		}
		// 需要鉴权的条件：配置了主 key，或面板里至少存在一把启用的 key。
		needAuth := s.apiKey != "" || db.HasEnabledAPIKeys()
		if needAuth {
			if keyID == 0 && (s.apiKey == "" || got != s.apiKey) {
				writeOpenAIError(w, 401, "invalid_api_key", "本地 API Key 不正确")
				return
			}
		}
		if keyID > 0 {
			r = r.WithContext(context.WithValue(r.Context(), ctxAPIKeyID, keyID))
		}
		next(w, r)
	}
}

type ctxKey string

const ctxAPIKeyID ctxKey = "api_key_id"

func apiKeyIDFrom(ctx context.Context) int64 {
	if v, ok := ctx.Value(ctxAPIKeyID).(int64); ok {
		return v
	}
	return 0
}

// handleChat menangani /v1/chat/completions.
func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	_ = r.Body.Close()
	if err != nil {
		writeOpenAIError(w, 400, "invalid_request_error", "读取请求体失败："+err.Error())
		return
	}

	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeOpenAIError(w, 400, "invalid_request_error", "解析请求体失败："+err.Error())
		return
	}
	if req.Model == "" {
		writeOpenAIError(w, 400, "invalid_request_error", "model required")
		return
	}

	route := client.RouteID(req.Model)
	upstreamBody, err := replaceModel(raw, client.BodyModel(route))
	if err != nil {
		writeOpenAIError(w, 400, "invalid_request_error", "处理请求体失败："+err.Error())
		return
	}
	// 对齐官方客户端请求体形态：首条 system 注入官方提示词，且不带 max_tokens。
	// 上游网关会以 406 拒绝非官方形态（只对齐头部不够）。
	if rewritten, rerr := officialChatBody(upstreamBody); rerr == nil {
		upstreamBody = rewritten
	}

	// Round-robin: coba setiap akun hingga salah satu berhasil
	accounts, _ := db.ListAccounts()
	if len(accounts) == 0 {
		writeOpenAIError(w, 503, "no_accounts", "没有可用账号")
		return
	}

	// Rate limit: tunggu token sebelum menyentuh upstream (hindari WAF block)
	if s.limiter != nil {
		if err := s.limiter.Wait(r.Context()); err != nil {
			writeOpenAIError(w, 503, "rate_limited", "request dibatalkan: "+err.Error())
			return
		}
	}

	s.mu.Lock()
	startIdx := s.rrIndex % len(accounts)
	s.rrIndex = (s.rrIndex + 1) % len(accounts)
	s.mu.Unlock()

	for i := 0; i < len(accounts); i++ {
		idx := (startIdx + i) % len(accounts)
		acct := accounts[idx]
		if !acct.Active || acct.AccessToken == "" {
			continue
		}

		status, _, _, ferr := s.forward(r.Context(), acct, route, upstreamBody, req.Stream, w)
		if ferr != nil {
			log.Printf("[autoclawpi] akun #%d error: %v", acct.ID, ferr)
			continue
		}
		// 401 — token expired, coba refresh
		if status == 401 {
			refreshed, rerr := s.refreshToken(&acct)
			if rerr != nil {
				log.Printf("[autoclawpi] akun #%d refresh gagal: %v", acct.ID, rerr)
				continue
			}
			// Retry dengan token baru
			status, _, _, ferr2 := s.forward(r.Context(), acct, route, upstreamBody, req.Stream, w)
			if ferr2 != nil {
				log.Printf("[autoclawpi] akun #%d retry error: %v", acct.ID, ferr2)
				continue
			}
			_ = refreshed
			if status == 200 {
				return
			}
			continue
		}
		// 403 — WAF block, coba akun berikutnya
		if status == 403 {
			log.Printf("[autoclawpi] akun #%d WAF block, coba akun berikutnya", acct.ID)
			time.Sleep(500 * time.Millisecond)
			continue
		}
		if status == 200 {
			return
		}
		// Status lain (4xx, 5xx) — coba akun berikutnya
	}

	// Semua akun gagal
	writeOpenAIError(w, 503, "all_accounts_failed", "所有账号都处理请求失败")
}

// forward mengirim request ke upstream dan menulis response ke klien.
// Untuk response non-streaming, membaca tubuh penuh dulu, parse token usage, lalu log.
// Untuk streaming, data SSE dialirkan ke klien sambil dikumpulkan; setelah selesai
// usage dari chunk terakhir diekstrak dan dicatat.
func (s *Server) forward(ctx context.Context, acct db.Account, route string, body []byte, stream bool, w http.ResponseWriter) (int, string, []byte, error) {
	baseURL := s.cl.InferenceBase
	if baseURL == "" {
		baseURL = "https://autoglm-api.autoglm.ai"
	}

	url := baseURL + "/autoclaw-proxy/proxy/autoclaw/v1/chat/completions"
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return 0, "", nil, fmt.Errorf("buat request: %w", err)
	}

	headers := s.cl.InferenceHeader(acct.AccessToken, route)
	headers["Content-Type"] = "application/json"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}

	resp, err := s.cl.Do(req)
	if err != nil {
		return 0, "", nil, fmt.Errorf("request: %w", err)
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}

	if resp.StatusCode == 401 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, ct, b, nil
	}

	// WAF 403 — pakai status 200
	statusCode := resp.StatusCode
	if statusCode == 403 {
		statusCode = 200
	}

	// Stream balik ke klien
	w.Header().Set("Content-Type", ct)
	if stream {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(statusCode)
		flusher, _ := w.(http.Flusher)
		buf := make([]byte, 32*1024)
		var usageBuf []byte // 最近一个带 usage 的 SSE data 行，流结束后解析记账
		var lineBuf []byte  // 跨 chunk 的半行缓冲
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				data := buf[:n]
				// Strip SEMUA prefix WAF "message":"forbidden" (bisa muncul berkali-kali)
				for bytes.Contains(data, []byte(`"message":"forbidden"`)) {
					idx := bytes.Index(data, []byte(`"message":"forbidden"`))
					next := bytes.Index(data[idx+1:], []byte(`{`))
					if next < 0 {
						break
					}
					data = data[idx+next+1:]
				}
				if len(data) > 0 {
					// 记录带 usage 的行（chunk 可能跨读，用行缓冲拼完整）
					lineBuf, usageBuf = scanUsageLines(lineBuf, data, usageBuf)
					if _, werr := w.Write(data); werr != nil {
						go logUsage(acct.ID, route, append([]byte(nil), usageBuf...), apiKeyIDFrom(ctx))
						return statusCode, ct, nil, nil
					}
					if flusher != nil {
						flusher.Flush()
					}
				}
			}
			if rerr != nil {
				break
			}
		}
		go logUsage(acct.ID, route, append([]byte(nil), usageBuf...), apiKeyIDFrom(ctx))
		return statusCode, ct, nil, nil
	}

	// Non-streaming: baca body, clean, kirim
	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	cleaned := stripNonStandard(rawBody)
	if cleaned == nil || isWAFBlockOnly(cleaned) {
		// Hard WAF block — return 403 agar handleChat retry akun berikutnya
		if cleaned != nil {
			log.Printf("[autoclawpi] WAF hard block: %s", truncateResp(cleaned, 80))
		}
		return http.StatusForbidden, ct, rawBody, nil
	}
	w.WriteHeader(statusCode)
	w.Write(cleaned)

	// Log token usage
	go logUsage(acct.ID, route, rawBody, apiKeyIDFrom(ctx))

	return statusCode, ct, nil, nil
}

// stripNonStandard removes non-OpenAI fields from chat completion response.
func stripNonStandard(body []byte) []byte {
	// Strip all WAF prefixes
	for {
		idx := bytes.Index(body, []byte(`"message":"forbidden"`))
		if idx < 0 {
			break
		}
		// Find the end of this forbidden object
		end := bytes.Index(body[idx+1:], []byte(`{`))
		if end < 0 {
			break
		}
		body = body[idx+end+1:]
	}
	if len(body) == 0 {
		return nil
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil
	}
	// Remove reasoning_content from choices
	if choices, ok := data["choices"].([]any); ok {
		for _, c := range choices {
			if choice, ok := c.(map[string]any); ok {
				if msg, ok := choice["message"].(map[string]any); ok {
					// Move reasoning_content to content if content is empty
					if content, _ := msg["content"].(string); content == "" {
						if reasoning, ok := msg["reasoning_content"].(string); ok && reasoning != "" {
							msg["content"] = reasoning[:min(len(reasoning), 500)]
						}
					}
					delete(msg, "reasoning_content")
				}
			}
		}
	}
	// Remove non-standard usage details
	if usage, ok := data["usage"].(map[string]any); ok {
		delete(usage, "completion_tokens_details")
		delete(usage, "prompt_tokens_details")
	}
	cleaned, _ := json.Marshal(data)
	return cleaned
}

// logUsage parse response body dan catat ke database.
// scanUsageLines 把新读到的 SSE 数据并入行缓冲，逐行找出带 usage 的 data 行。
// 返回更新后的半行缓冲与最近一次 usage JSON（不含 "data:" 前缀）。
// 单独拆出来便于测试：SSE chunk 在任意字节处被切开时也能拼回整行。
func scanUsageLines(lineBuf, data, usageBuf []byte) (newLineBuf, newUsageBuf []byte) {
	lineBuf = append(lineBuf, data...)
	for {
		i := bytes.IndexByte(lineBuf, '\n')
		if i < 0 {
			break
		}
		line := bytes.TrimSpace(lineBuf[:i])
		lineBuf = lineBuf[i+1:]
		if bytes.HasPrefix(line, []byte("data:")) && bytes.Contains(line, []byte(`"usage"`)) {
			usageBuf = append(usageBuf[:0], bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))...)
		}
	}
	// 限制半行缓冲大小，防止异常上游无限累积
	if len(lineBuf) > 1<<20 {
		lineBuf = nil
	}
	return lineBuf, usageBuf
}

func logUsage(acctID int64, model string, body []byte, apiKeyID int64) {
	// Strip ALL WAF prefixes
	for bytes.Contains(body, []byte(`"message":"forbidden"`)) {
		idx := bytes.Index(body, []byte(`"message":"forbidden"`))
		next := bytes.Index(body[idx+1:], []byte(`{`))
		if next < 0 {
			break
		}
		body = body[idx+next+1:]
	}
	var data struct {
		Usage *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return
	}
	status := "success"
	errMsg := ""
	if data.Error != nil {
		status = "error"
		errMsg = data.Error.Message
	}
	pts := 0
	cts := 0
	tts := 0
	if data.Usage != nil {
		pts = data.Usage.PromptTokens
		cts = data.Usage.CompletionTokens
		tts = data.Usage.TotalTokens
	}
	cost := float64(tts) * 0.001 / 1000.0
	_, _ = db.AddLog(&db.LogEntry{
		AccountID:        acctID,
		Model:            model,
		PromptTokens:     pts,
		CompletionTokens: cts,
		TotalTokens:      tts,
		Cost:             cost,
		Status:           status,
		Error:            errMsg,
		APIKeyID:         apiKeyID,
	})
}

// fallbackModelIDs 是上游目录完全拉不到时的兜底（老版本上游列表）。
var fallbackModelIDs = []string{"zai_auto", "zai_auto-fast", "zai_glm-5.4", "zaicoding_glm-5.3", "zai_glm-5.3-flash"}

// liveModelIDs 从启用账号的上游 autoclaw-model-config 实时拉取可用模型；
// 全部账号都失败才退回 fallbackModelIDs。
func (s *Server) liveModelIDs(ctx context.Context) []string {
	accounts, _ := db.ListAccounts()
	ctx2, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	seen := map[string]bool{}
	ids := make([]string, 0, 8)
	for _, a := range accounts {
		if !a.Active || a.AccessToken == "" {
			continue
		}
		acct := a
		list, err := s.cl.Catalog(ctx2, acct.AccessToken)
		if err != nil {
			if _, rerr := s.refreshToken(&acct); rerr == nil {
				_ = db.UpdateAccount(&acct)
				list, err = s.cl.Catalog(ctx2, acct.AccessToken)
			}
			if err != nil {
				continue
			}
		}
		for _, m := range list {
			if m.ID != "" && !seen[m.ID] {
				seen[m.ID] = true
				ids = append(ids, m.ID)
			}
		}
		if len(ids) > 0 {
			break
		}
	}
	if len(ids) == 0 {
		return fallbackModelIDs
	}
	return ids
}

// handleModels menangani /v1/models.
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	ids := s.liveModelIDs(r.Context())
	models := make([]map[string]any, 0, len(ids))
	for _, m := range ids {
		models = append(models, map[string]any{"id": m, "object": "model", "created": 1, "owned_by": "autoclaw"})
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": models})
}

// handleModelDetail menangani GET /v1/models/{id}.
func (s *Server) handleModelDetail(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/v1/models/")
	for _, m := range s.liveModelIDs(r.Context()) {
		if m == id {
			writeJSON(w, 200, map[string]any{"id": id, "object": "model", "created": 1, "owned_by": "autoclaw"})
			return
		}
	}
	writeOpenAIError(w, 404, "model_not_found", "未知模型："+id)
}

// handleHealth menangani /healthz.
func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	accounts, _ := db.ListAccounts()
	activeCount := 0
	for _, a := range accounts {
		if a.Active {
			activeCount++
		}
	}
	writeJSON(w, 200, map[string]any{
		"ok":       true,
		"status":   "healthy",
		"accounts": len(accounts),
		"active":   activeCount,
		"time":     time.Now().Format(time.RFC3339),
	})
}

// refreshToken mencoba memperbarui token akun.
func (s *Server) refreshToken(acct *db.Account) (bool, error) {
	if acct.RefreshToken == "" {
		return false, fmt.Errorf("no refresh token")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := s.cl.Refresh(ctx, acct.RefreshToken)
	if err != nil {
		return false, err
	}
	if out.Code != 0 || out.Data == nil || out.Data.AccessToken == "" {
		msg := "续期失败"
		if out != nil {
			msg = out.Msg
		}
		return false, fmt.Errorf("%s", msg)
	}
	newRefresh := acct.RefreshToken
	if out.Data.RefreshToken != "" {
		newRefresh = out.Data.RefreshToken
	}
	acct.AccessToken = out.Data.AccessToken
	acct.RefreshToken = newRefresh
	_ = db.UpdateAccount(acct)
	log.Printf("[autoclawpi] akun #%d token diperbarui", acct.ID)
	return true, nil
}

// ── helpers ─────────────────────────────────────────────────────────

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeOpenAIError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"message": message,
			"type":    code,
		},
	})
}

const officialSystemPrompt = "You are AutoClaw. Answer the user directly and concisely."

// officialChatBody 把 OpenAI 兼容请求体改写成官方 AutoClaw 客户端发出的形态。
func officialChatBody(raw []byte) ([]byte, error) {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	msgs, ok := payload["messages"].([]any)
	if !ok {
		return raw, nil
	}
	for _, m := range msgs {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		if mm["content"] == nil {
			mm["content"] = ""
		}
		delete(mm, "reasoning_content")
	}
	sysIdx := -1
	for i, m := range msgs {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "system" {
			sysIdx = i
			break
		}
	}
	if sysIdx >= 0 {
		mm := msgs[sysIdx].(map[string]any)
		switch cur := mm["content"].(type) {
		case string:
			if !strings.HasPrefix(cur, officialSystemPrompt) {
				mm["content"] = officialSystemPrompt + "\n\n" + cur
			}
		case []any:
			parts := []any{map[string]any{"type": "text", "text": officialSystemPrompt}}
			mm["content"] = append(parts, cur...)
		default:
			mm["content"] = officialSystemPrompt
		}
	} else {
		payload["messages"] = append([]any{map[string]any{"role": "system", "content": officialSystemPrompt}}, msgs...)
	}
	delete(payload, "max_tokens")
	delete(payload, "max_completion_tokens")
	// 空的 tools 列表也要去掉，否则客户端会被判成 tool 模式
	if t, ok := payload["tools"].([]any); ok && len(t) == 0 {
		delete(payload, "tools")
		delete(payload, "tool_choice")
	}
	return json.Marshal(payload)
}

func replaceModel(raw []byte, model string) ([]byte, error) {
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	data["model"] = model
	return json.Marshal(data)
}

// isWAFBlockOnly checks if the response body is just a WAF block (no actual content).
func isWAFBlockOnly(body []byte) bool {
	if len(body) < 30 {
		return bytes.Contains(body, []byte(`"message":"forbidden"`))
	}
	return false
}

func truncateResp(b []byte, n int) string {
	if len(b) > n {
		return string(b[:n]) + "..."
	}
	return string(b)
}
