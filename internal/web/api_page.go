package web

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/hirotomasato/autoclawpi/internal/db"
)

// API 密钥板块：面板里专门管理 OpenAI 兼容接口的访问密钥。
// 参照 new-api 的 tokens 表做了精简：名称/备注/启停/最近使用/请求数/Token 用量。

func (s *Server) handleAPIPage(w http.ResponseWriter, r *http.Request) {
	keys, _ := db.ListAPIKeys()
	// 面板主 key（启动参数 --api-key）也显示出来，方便客户端直接复制
	s.renderTemplate(w, "api.html", "api", map[string]any{
		"APIKeys":   keys,
		"MasterKey": s.apiKey,
		"BaseURL":   "https://" + r.Host + "/v1",
	})
}

// handleAPICreate 新建密钥（JSON 或表单都接受）。
func (s *Server) handleAPICreate(w http.ResponseWriter, r *http.Request) {
	var name, note string
	if r.Header.Get("Content-Type") != "" && r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		var body struct {
			Name string `json:"name"`
			Note string `json:"note"`
		}
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<12))
		_ = json.Unmarshal(b, &body)
		name, note = body.Name, body.Note
	} else {
		name, note = r.FormValue("name"), r.FormValue("note")
	}
	k, err := db.CreateAPIKey(name, note)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": k})
}

// handleAPIToggle 启用/停用密钥。
func (s *Server) handleAPIToggle(w http.ResponseWriter, r *http.Request) {
	id := formInt64(r, "id")
	if id <= 0 {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "缺少 id"})
		return
	}
	enabled := r.FormValue("enabled") == "1" || r.FormValue("enabled") == "true" || r.FormValue("enabled") == "on"
	if err := db.SetAPIKeyEnabled(id, enabled); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "enabled": enabled})
}

// handleAPIDelete 删除密钥。
func (s *Server) handleAPIDelete(w http.ResponseWriter, r *http.Request) {
	id := formInt64(r, "id")
	if id <= 0 {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "缺少 id"})
		return
	}
	if err := db.DeleteAPIKey(id); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func formInt64(r *http.Request, name string) int64 {
	v, _ := parseInt64(r.FormValue(name))
	return v
}
