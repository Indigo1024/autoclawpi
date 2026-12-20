package web

import (
	"context"
	"crypto/md5"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hirotomasato/autoclawpi/internal/client"
	"github.com/hirotomasato/autoclawpi/internal/db"
	"github.com/hirotomasato/autoclawpi/internal/oauth"
	"github.com/hirotomasato/autoclawpi/internal/sign"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

// Server adalah web panel server.
type Server struct {
	mux      *http.ServeMux
	tmpl     *template.Template
	password string
	apiKey   string
	strategy string
	cl       *client.Client

	// oauthMu/oauthFlow 保护面板内进行中的国际版 OAuth 登录（同时只允许一个）。
	oauthMu   sync.Mutex
	oauthFlow *oauth.Flow

	// apiHandler 是 /v1/* 的 handler（测试面板内部调用，不经过网络）。
	apiHandler http.Handler
}

// Option untuk konfigurasi web panel.
type Option func(*Server)

// WithPassword mengatur password panel.
func WithPassword(pwd string) Option {
	return func(s *Server) { s.password = pwd }
}

// WithAPIKey menyimpan API key untuk fetch models internal.
func WithAPIKey(key string) Option {
	return func(s *Server) { s.apiKey = key }
}

// WithAPIHandler 注入 /v1/* 的 handler，供 API 测试面板内部发起真实调用。
func WithAPIHandler(h http.Handler) Option {
	return func(s *Server) { s.apiHandler = h }
}

// New membuat web panel server baru.
func New(cl *client.Client, opts ...Option) *Server {
	s := &Server{
		mux:      http.NewServeMux(),
		strategy: "round-robin",
		cl:       cl,
	}
	for _, o := range opts {
		o(s)
	}

	tmpl := template.New("").Funcs(templateFuncs())
	tmpl = template.Must(tmpl.ParseFS(templateFS, "templates/*.html"))
	s.tmpl = tmpl

	// Routes
	s.mux.HandleFunc("/", s.authMiddleware(s.handleDashboard))
	s.mux.HandleFunc("/accounts", s.authMiddleware(s.handleAccounts))
	s.mux.HandleFunc("/accounts/", s.authMiddleware(s.handleAccounts))
	s.mux.HandleFunc("/accounts/login", s.authMiddleware(s.handleAccountsLogin))
	s.mux.HandleFunc("/accounts/login/captcha-config", s.authMiddleware(s.handleAccountsLoginCaptchaConfig))
	s.mux.HandleFunc("/accounts/login/begin", s.authMiddleware(s.handleAccountsLoginBegin))
	s.mux.HandleFunc("/accounts/login/status", s.authMiddleware(s.handleAccountsLoginStatus))
	s.mux.HandleFunc("/accounts/login/cancel", s.authMiddleware(s.handleAccountsLoginCancel))
	s.mux.HandleFunc("/accounts/login/manual-callback", s.authMiddleware(s.handleAccountsLoginManualCallback))
	s.mux.HandleFunc("/accounts/login/captcha-result", s.authMiddleware(s.handleAccountsLoginCaptcha))
	s.mux.HandleFunc("/accounts/login/continue", s.authMiddleware(s.handleAccountsLoginContinue))
	s.mux.HandleFunc("/accounts/import", s.authMiddleware(s.handleAccountsImport))
	s.mux.HandleFunc("/checkin", s.authMiddleware(s.handleCheckin))
	s.mux.HandleFunc("/checkin/run", s.authMiddleware(s.handleCheckinRun))
	s.mux.HandleFunc("/checkin/auto", s.authMiddleware(s.handleCheckinAuto))
	s.mux.HandleFunc("/models/refresh", s.authMiddleware(s.handleModelsRefresh))
	s.mux.HandleFunc("/settings", s.authMiddleware(s.handleSettings))
	s.mux.HandleFunc("/settings/password", s.authMiddleware(s.handleSettingsPassword))
	s.mux.HandleFunc("/settings/strategy", s.authMiddleware(s.handleSettingsStrategy))
	s.mux.HandleFunc("/settings/apikey", s.authMiddleware(s.handleSettingsAPIKey))
	s.mux.HandleFunc("/settings/apikey/delete", s.authMiddleware(s.handleSettingsAPIKeyDelete))
	s.mux.HandleFunc("/api", s.authMiddleware(s.handleAPIPage))
	s.mux.HandleFunc("/api/test", s.authMiddleware(s.handleAPITestPage))
	s.mux.HandleFunc("/api/create", s.authMiddleware(s.handleAPICreate))
	s.mux.HandleFunc("/api/toggle", s.authMiddleware(s.handleAPIToggle))
	s.mux.HandleFunc("/api/delete", s.authMiddleware(s.handleAPIDelete))
	s.mux.HandleFunc("/api/test/info", s.authMiddleware(s.handleAPITestInfo))
	s.mux.HandleFunc("/api/test/chat", s.authMiddleware(s.handleAPITestChat))
	s.mux.HandleFunc("/docs", s.authMiddleware(s.handleDocs))
	s.mux.HandleFunc("/health", s.authMiddleware(s.handleHealth))
	s.mux.HandleFunc("/health/run", s.authMiddleware(s.handleHealthRun))
	s.mux.HandleFunc("/logs", s.authMiddleware(s.handleLogs))
	s.mux.HandleFunc("/logs/panel", s.authMiddleware(s.handleLogsPanel))
	s.mux.HandleFunc("/auth/callback-zai", s.handleOAuthCallback)
	s.mux.HandleFunc("/auth/callback-google", s.handleOAuthCallback)
	s.mux.HandleFunc("/login", s.handleLogin)
	s.mux.HandleFunc("/logout", s.handleLogout)
	if sub, err := fs.Sub(staticFS, "static"); err == nil {
		// 浏览器默认请求根路径的 /favicon.ico，指到内嵌资源
		s.mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
			b, err := fs.ReadFile(sub, "favicon.ico")
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "image/x-icon")
			w.Header().Set("Cache-Control", "public, max-age=86400")
			_, _ = w.Write(b)
		})
		s.mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(sub))))
	}

	return s
}

func (s *Server) Handler() http.Handler {
	return s.mux
}

// StartBackground 启动面板的后台任务（自动签到定时器）。
func (s *Server) StartBackground(ctx context.Context) {
	go s.autoCheckinLoop(ctx)
	go s.autoRenewLoop(ctx)
}

// magicToken menghitung token 免密登录，由 password 派生（静态永久有效，改密码即失效）。
func (s *Server) magicToken() string {
	if s.password == "" {
		return ""
	}
	h := md5.Sum([]byte("magic-link:" + s.password))
	return hex.EncodeToString(h[:])
}

func (s *Server) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.password != "" {
			cookie, err := r.Cookie("panel_auth")
			if err != nil || cookie.Value != s.password {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) renderTemplate(w http.ResponseWriter, page string, currentPage string, data any) {
	d := map[string]any{
		"Page":  currentPage,
		"Title": pageTitle(currentPage),
	}
	if data != nil {
		if m, ok := data.(map[string]any); ok {
			for k, v := range m {
				d[k] = v
			}
		}
	}
	tmpl := template.Must(template.Must(template.New("").Funcs(templateFuncs()).Parse(s.tmplStr("base.html"))).Parse(s.tmplStr(page)))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	err := tmpl.ExecuteTemplate(w, "base", d)
	if err != nil {
		http.Error(w, err.Error(), 500)
	}
}

// templateFuncs 提供模板用的中文文案映射。
func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"pageTitle":   pageTitle,
		"outcomeText": outcomeText,
		"outcomeClass": func(o string) string {
			switch o {
			case "claimed", "done":
				return "badge-success"
			case "failed":
				return "badge-danger"
			case "inactive", "ineligible":
				return "badge-warning"
			}
			return "badge-info"
		},
		"outcomeIcon": func(o string) string {
			switch o {
			case "claimed", "done":
				return "fa-check-circle"
			case "failed":
				return "fa-times-circle"
			}
			return "fa-info-circle"
		},
		// maskKey 把密钥打码：保留前 8 位，其余换成圆点。
		"maskKey": func(k string) string {
			if len(k) <= 8 {
				return "••••••••"
			}
			return k[:8] + "••••••••••••••••••••••••••••••••••"
		},
	}
}

// outcomeText 把签到结果码翻译成中文。
func outcomeText(o string) string {
	switch o {
	case "claimed":
		return "已领取"
	case "done":
		return "今日已签到"
	case "inactive":
		return "无活动"
	case "ineligible":
		return "不满足条件"
	case "failed":
		return "失败"
	}
	return o
}

func (s *Server) tmplStr(name string) string {
	data, err := templateFS.ReadFile("templates/" + name)
	if err != nil {
		return ""
	}
	return string(data)
}

func pageTitle(page string) string {
	switch page {
	case "dash", "dashboard":
		return "总览"
	case "accts", "accounts":
		return "账号"
	case "checkin":
		return "签到"
	case "settings":
		return "设置"
	case "login":
		return "登录"
	case "docs":
		return "接口文档"
	case "health":
		return "健康检查"
	case "logs":
		return "请求日志"
	case "api":
		return "API 密钥"
	case "api_test":
		return "测试"
	default:
		return "autoclawpi"
	}
}

func renderStandalone(w http.ResponseWriter, tmplName string, data any) {
	content, err := templateFS.ReadFile("templates/" + tmplName)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	t, err := template.New(tmplName).Parse(string(content))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	t.Execute(w, data)
}

func (s *Server) renderString(name string, data any) (string, error) {
	var buf strings.Builder
	err := s.tmpl.ExecuteTemplate(io.Writer(&buf), name, data)
	return buf.String(), err
}

// ── Handlers ────────────────────────────────────────────────────────

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	// 免密直登：/login?token=<magic>（与 password 绑定的静态令牌）
	if tok := r.URL.Query().Get("token"); tok != "" && s.magicToken() != "" && tok == s.magicToken() {
		http.SetCookie(w, &http.Cookie{
			Name: "panel_auth", Value: s.password,
			Path: "/", MaxAge: 86400 * 30,
			HttpOnly: true, SameSite: http.SameSiteLaxMode,
		})
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if r.Method == "POST" {
		pwd := r.FormValue("password")
		if pwd == s.password {
			http.SetCookie(w, &http.Cookie{
				Name: "panel_auth", Value: pwd,
				Path: "/", MaxAge: 86400 * 30,
				HttpOnly: true, SameSite: http.SameSiteLaxMode,
			})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		renderStandalone(w, "panel-login.html", map[string]any{"Error": "密码错误，请重试"})
		return
	}
	renderStandalone(w, "panel-login.html", nil)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: "panel_auth", Value: "", Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	accounts, _ := db.ListAccounts()
	totalPts := 0
	activeCount := 0
	type accountView struct {
		db.Account
		LastCheckinDate string
	}
	var views []accountView
	for _, a := range accounts {
		if a.Active {
			activeCount++
		}
		// Auto-fetch balance from server for each account
		balance := fetchBalanceDashboard(a.AccessToken)
		if balance > 0 && balance != a.Points {
			_ = db.UpdatePoints(a.ID, balance)
			a.Points = balance
		}
		totalPts += a.Points
		logs, _ := db.ListCheckinLog(a.ID, 1)
		lastDate := ""
		if len(logs) > 0 {
			lastDate = logs[0].Date
		}
		views = append(views, accountView{Account: a, LastCheckinDate: lastDate})
	}
	models := fetchModels("http://"+r.Host+"/v1/models", s.apiKey)
	// 模型目录：优先用缓存；没有缓存则同步拉一次
	cache := loadModelsCache()
	if cache == nil && len(accounts) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		if c, err := s.refreshModels(ctx); err == nil {
			cache = c
		}
		cancel()
	}
	catalog := []ModelRow{}
	updatedAt := ""
	if cache != nil {
		catalog = cache.Models
		updatedAt = cache.UpdatedAt
	}
	totalReq, totalTokens, totalCost, _ := db.LogStats()
	s.renderTemplate(w, "dashboard.html", "dashboard", map[string]any{
		"Accounts":       views,
		"TotalAccounts":  len(accounts),
		"ActiveAccounts": activeCount,
		"TotalPoints":    totalPts,
		"CheckedInToday": 0,
		"Models":         models,
		"ModelCatalog":   catalog,
		"ModelUpdatedAt": updatedAt,
		"TotalReq":       totalReq,
		"TotalTokens":    totalTokens,
		"TotalCost":      totalCost,
	})
}

// fetchBalanceDashboard ambil balance dari server. Mirip fetchBalance di checkin.go
func fetchBalanceDashboard(token string) int {
	ts := time.Now().Unix()
	req, err := http.NewRequest("GET", "https://autoglm-api.autoglm.ai/agent-assetmgr/api/v1/wallet-instances?biz_app_id=autoclaw", nil)
	if err != nil {
		return 0
	}
	req.Header.Set("authorization", token)
	req.Header.Set("X-Auth-Appid", "100003")
	req.Header.Set("X-Auth-TimeStamp", fmt.Sprintf("%d", ts))
	req.Header.Set("X-Auth-Sign", sign.Sign(ts))
	req.Header.Set("X-Product", "autoclaw")
	req.Header.Set("X-Version", "1.17.9")
	req.Header.Set("X-Tm", "linux")
	req.Header.Set("X-Lang", "en")
	req.Header.Set("X-Client-Type", "pc")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("X-Trace-Id", sign.UUID())

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()

	var data struct {
		Data *struct {
			TotalBalance float64 `json:"total_balance"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return 0
	}
	if data.Data == nil {
		return 0
	}
	return int(data.Data.TotalBalance)
}

func fetchModels(url string, apikey string) []string {
	models := []string{}
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return models
	}
	if apikey != "" {
		req.Header.Set("Authorization", "Bearer "+apikey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		defer resp.Body.Close()
		var data struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		json.NewDecoder(resp.Body).Decode(&data)
		for _, m := range data.Data {
			models = append(models, m.ID)
		}
	}
	return models
}

func (s *Server) handleAccounts(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/accounts")
	if path != "" && path != "/" {
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) >= 2 {
			id, err := parseInt64(parts[0])
			if err == nil && id > 0 {
				switch parts[1] {
				case "delete":
					db.DeleteAccount(id)
					http.Redirect(w, r, "/accounts", http.StatusSeeOther)
					return
				case "refresh":
					s.handleAccountRefresh(w, r, id)
					return
				}
			}
		}
		if len(parts) >= 1 {
			id, err := parseInt64(parts[0])
			if err == nil && id > 0 {
				s.handleAccountDetail(w, r, id)
				return
			}
		}
		http.NotFound(w, r)
		return
	}
	accounts, _ := db.ListAccounts()
	s.renderTemplate(w, "accounts.html", "accounts", map[string]any{"Accounts": accounts})
}

func parseInt64(s string) (int64, error) {
	var id int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("not a number")
		}
		id = id*10 + int64(c-'0')
	}
	return id, nil
}

// handleAccountRefresh 真正续期：用 refresh token 换新的 access token 写回库，
// 再顺带刷新一次余额。HTMX 局部刷新时把提示换回页面上的提示框。
func (s *Server) handleAccountRefresh(w http.ResponseWriter, r *http.Request, id int64) {
	a, err := db.GetAccount(id)
	if err != nil || a == nil {
		http.NotFound(w, r)
		return
	}
	acct := *a
	werr := s.refreshTokenAPI(&acct)
	if werr == nil {
		if uerr := db.UpdateAccount(&acct); uerr != nil {
			werr = uerr
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if points := fetchBalance(ctx, acct.AccessToken, s.cl); points > 0 {
		_ = db.UpdatePoints(id, points)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if werr != nil {
		fmt.Fprintf(w, `<div style="padding:10px 12px;border-radius:10px;background:rgba(220,38,38,0.12);color:#f87171;font-size:13px"><i class="fas fa-times-circle"></i> 续期失败：%s</div>`,
			template.HTMLEscapeString(werr.Error()))
		return
	}
	fmt.Fprintf(w, `<div style="padding:10px 12px;border-radius:10px;background:rgba(5,150,105,0.12);color:#34d399;font-size:13px"><i class="fas fa-check-circle"></i> 已续期，新的 token 有效期约 1 天（%s）</div>`,
		template.HTMLEscapeString(db.NowCST().Format("01-02 15:04")))
}

func (s *Server) handleAccountDetail(w http.ResponseWriter, r *http.Request, id int64) {
	a, err := db.GetAccount(id)
	if err != nil || a == nil {
		http.NotFound(w, r)
		return
	}
	balance := refreshBalance(id)
	history, _ := db.ListCheckinLog(id, 20)

	// Decode JWT to get user info
	userEmail, userID := decodeJWT(a.AccessToken)

	// Update DB if we got user info from JWT
	if userEmail != "" && a.Name == "" {
		a.Name = userEmail
		a.UserName = userEmail
		a.UserID = userID
		_ = db.UpdateAccount(a)
	}

	s.renderTemplate(w, "account.html", "accounts", map[string]any{
		"Account":        a,
		"Balance":        balance,
		"CheckinHistory": history,
	})
}

// jwtDeviceID 从 refresh token 的 JWT 里取 device_id（refresh 必须与登录时一致）。
func jwtDeviceID(token string) string {
	raw := strings.TrimPrefix(strings.TrimSpace(token), "Bearer ")
	parts := strings.Split(strings.TrimSpace(raw), ".")
	if len(parts) < 2 {
		return ""
	}
	payload := parts[1]
	for len(payload)%4 != 0 {
		payload += "="
	}
	b, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return ""
	}
	if s, ok := m["device_id"].(string); ok {
		return s
	}
	return ""
}

// decodeJWT extracts user info from a JWT token (second segment, base64).
func decodeJWT(token string) (email, userID string) {
	// Strip "Bearer " prefix
	raw := strings.TrimPrefix(token, "Bearer ")
	parts := strings.Split(raw, ".")
	if len(parts) < 2 {
		return "", ""
	}
	// Add padding
	payload := parts[1]
	switch len(payload) % 4 {
	case 2:
		payload += "=="
	case 3:
		payload += "="
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", ""
	}
	var data struct {
		UserID any    `json:"user_id"`
		JTI    string `json:"jti"`
	}
	if err := json.Unmarshal(decoded, &data); err != nil {
		return "", ""
	}
	uid := ""
	if data.UserID != nil {
		uid = fmt.Sprint(data.UserID)
	}
	return data.JTI, uid
}

func refreshBalance(id int64) int {
	a, err := db.GetAccount(id)
	if err != nil || a == nil {
		return 0
	}
	return a.Points
}

func (s *Server) handleAccountsLogin(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/accounts/login" {
		http.NotFound(w, r)
		return
	}
	s.renderTemplate(w, "login.html", "accounts", map[string]any{"Flow": "start"})
}

// handleAccountsLoginBegin 创建一次新的国际版 OAuth 登录流程。
// POST {vendor: "zai"|"google"}；同时只允许一个流程，已有进行中的直接复用。
func (s *Server) handleAccountsLoginBegin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "msg": "仅支持 POST"})
		return
	}
	var req struct {
		Vendor string `json:"vendor"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&req)
	vendor := req.Vendor
	if vendor == "" {
		vendor = "zai"
	}

	panelURL := "http://" + r.Host
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		panelURL = "https://" + r.Host
	}

	s.oauthMu.Lock()
	if f := s.oauthFlow; f != nil {
		st := f.StatusValue()
		if st == "waiting_captcha" || st == "waiting_authorize" || st == "exchanging" {
			stMap := f.Status()
			s.oauthMu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true, "resumed": true, "status": stMap["status"],
				"vendor": stMap["vendor"], "port": stMap["port"], "auth_url": stMap["auth_url"],
			})
			return
		}
	}
	if old := s.oauthFlow; old != nil {
		// 旧流程已结束（success/failed/cancelled）：确保它的回调端口已释放再开新的
		old.Cancel()
	}
	f, err := oauth.NewFlow(panelURL, vendor)
	if err != nil {
		s.oauthMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": err.Error()})
		return
	}
	s.oauthFlow = f
	s.oauthMu.Unlock()

	go s.runOAuthFlow(f)

	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "status": "waiting_captcha", "vendor": vendor, "port": f.Port,
		"host": host,
	})
}

// waitOAuthResult 等待一次登录流程出结果。
// 滑块被拒（630014）等可重试的失败后，同一流程仍可让用户重新验证：Wait 会先返回错误，
// 但流程对象还在，用户重新验证后状态会推进到 waiting_captcha / waiting_authorize / exchanging。
// 所以这里循环等待，直到流程真正结束（成功 / 取消 / 超时 / 重试后再次失败）。
func (s *Server) waitOAuthResult(ctx context.Context, f *oauth.Flow) (*oauth.Result, error) {
	for {
		res, err := f.Wait(ctx, s.cl)
		if err == nil {
			return res, nil
		}
		if ctx.Err() != nil {
			return nil, err
		}
		switch f.StatusValue() {
		case "failed":
			// 等用户在同一流程里重新验证（可能几十秒后）；状态变了就回去继续等结果，
			// 否则等到 ctx 到期（SessionTimeout+30s）自然退出。
			for f.StatusValue() == "failed" {
				if ctx.Err() != nil {
					return nil, err
				}
				f.WaitStateChange(ctx, 2*time.Second)
			}
			if f.StatusValue() == "cancelled" {
				return nil, err
			}
		default:
			return nil, err
		}
	}
}

// runOAuthFlow 等回调 → 换 token → 入库 → 抓余额。
func (s *Server) runOAuthFlow(f *oauth.Flow) {
	ctx, cancel := context.WithTimeout(context.Background(), oauth.SessionTimeout+30*time.Second)
	defer cancel()

	res, err := s.waitOAuthResult(ctx, f)
	if err != nil {
		return // flow 自身已标记 failed/cancelled
	}

	name := client.CleanDisplayName(res.UserName)
	userID := res.UserID
	if name == "" || userID == "" {
		// 上游登录响应常常不带 display name：补一次 user-profile（失败不阻断入库）
		pctx, pcancel := context.WithTimeout(context.Background(), 15*time.Second)
		pn, pid := s.cl.UserProfile(pctx, res.AccessToken, res.DeviceID)
		pcancel()
		if name == "" {
			name = pn
		}
		if userID == "" {
			userID = pid
		}
	}
	if name == "" {
		name = userID
	}
	if name == "" {
		name = res.Vendor + " 账号"
	}

	acctID, err := db.AddAccount(name, res.AccessToken, res.RefreshToken, res.Vendor, userID, res.UserName, res.DeviceID)
	if err != nil {
		f.MarkFailed("保存账号失败：" + err.Error())
		return
	}

	// 同步抓一次余额，失败不影响入库
	bctx, bcancel := context.WithTimeout(context.Background(), 15*time.Second)
	points := fetchBalance(bctx, res.AccessToken, s.cl)
	bcancel()
	if points > 0 {
		_ = db.UpdatePoints(acctID, points)
	}
	f.MarkSaved(acctID, points)
}

// handleAccountsLoginCaptchaConfig 返回阿里云滑块配置（前缀/场景/区域/是否启用）。
func (s *Server) handleAccountsLoginCaptchaConfig(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	capCfg, err := s.cl.CaptchaConfig(ctx)
	out := map[string]any{"enabled": true, "region": "ga", "prefix": "sq51tr", "scene_id": "1s4pjf5u"}
	if err == nil && capCfg != nil && capCfg.Data != nil {
		out["enabled"] = capCfg.Data.Enabled
		if capCfg.Data.Region != "" {
			out["region"] = capCfg.Data.Region
		}
		if capCfg.Data.Prefix != "" {
			out["prefix"] = capCfg.Data.Prefix
		}
		if capCfg.Data.SceneID != "" {
			out["scene_id"] = capCfg.Data.SceneID
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAccountsLoginCaptcha 接收滑块回执 → 调上游换授权页地址。
func (s *Server) handleAccountsLoginCaptcha(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "msg": "仅支持 POST"})
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	verifyParam := oauth.DecodeCaptchaBody(body)
	if verifyParam == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "缺少验证参数，请重新完成滑块验证"})
		return
	}

	s.oauthMu.Lock()
	f := s.oauthFlow
	s.oauthMu.Unlock()
	if f == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "登录流程已结束，请重新发起"})
		return
	}

	// 只存回执，不立刻换授权页：等用户点「继续授权」再提交，
	// 给阿里云侧的回执核验留时间（立刻提交会拿到 400001 / 630014）。
	if err := f.SaveCaptcha(verifyParam); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": err.Error()})
		return
	}
	log.Printf("[oauth] 已收到滑块回执（%d 字符，vendor=%s）", len(verifyParam), f.Vendor)
	if os.Getenv("AUTOCLAWPI_DEBUG_OAUTH") != "" {
		// 只打前后各 160 字符与 JSON 解析结果，便于核对回执形态；不含敏感会话
		head := verifyParam
		if len(head) > 200 {
			head = head[:200]
		}
		var shape any
		if err := json.Unmarshal([]byte(verifyParam), &shape); err == nil {
			if m, ok := shape.(map[string]any); ok {
				keys := make([]string, 0, len(m))
				for k, v := range m {
					keys = append(keys, fmt.Sprintf("%s(%T)", k, v))
				}
				log.Printf("[oauth-debug] 回执可解析为 JSON 对象，字段：%v", keys)
			} else {
				log.Printf("[oauth-debug] 回执可解析为 JSON %T", shape)
			}
		} else {
			log.Printf("[oauth-debug] 回执不是 JSON（%v）", err)
		}
		log.Printf("[oauth-debug] 回执前缀：%q", head)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "captcha_ready": true})
}

// handleAccountsLoginContinue 用已保存的滑块回执换授权页地址。
func (s *Server) handleAccountsLoginContinue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "msg": "仅支持 POST"})
		return
	}
	s.oauthMu.Lock()
	f := s.oauthFlow
	s.oauthMu.Unlock()
	if f == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "登录流程已结束，请重新发起"})
		return
	}
	if !f.CaptchaReady() {
		// 上游当前始终要求滑块（oauth-captcha-config enabled=true）；没有回执时
		// 提交会拿到 400001 这种没信息量的错，这里提前给出可操作提示。
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "还没收到滑块验证结果，请先完成安全验证"})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	authURL, err := f.SubmitCaptcha(ctx, s.cl, "")
	if err != nil {
		log.Printf("[oauth] 换授权页失败：%v", err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": err.Error()})
		return
	}
	log.Printf("[oauth] 已拿到授权页地址（vendor=%s port=%d）", f.Vendor, f.Port)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "url": authURL})
}

// handleAccountsLoginStatus 返回当前流程状态（面板轮询）。
func (s *Server) handleAccountsLoginStatus(w http.ResponseWriter, r *http.Request) {
	s.oauthMu.Lock()
	f := s.oauthFlow
	s.oauthMu.Unlock()
	if f == nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "idle"})
		return
	}
	st := f.Status()
	st["ok"] = true
	writeJSON(w, http.StatusOK, st)
}

// handleAccountsLoginCancel 取消进行中的登录。
func (s *Server) handleAccountsLoginCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "msg": "仅支持 POST"})
		return
	}
	s.oauthMu.Lock()
	f := s.oauthFlow
	s.oauthMu.Unlock()
	if f != nil {
		f.Cancel()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleAccountsLoginManualCallback 接收用户粘贴的完整回调地址（含 code/state）。
// 远程面板（服务器没有桌面浏览器）时，浏览器会被带到本机 localhost 端口，
// 连不通就把地址栏整条地址粘回来完成登录。
func (s *Server) handleAccountsLoginManualCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "msg": "仅支持 POST"})
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<14))
	_ = json.Unmarshal(body, &req)
	if req.URL == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "粘贴的地址为空"})
		return
	}

	s.oauthMu.Lock()
	f := s.oauthFlow
	s.oauthMu.Unlock()
	if f == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": "没有进行中的登录，请重新发起"})
		return
	}
	if err := f.InjectCallback(req.URL); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "msg": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "msg": "回调已接收，正在兑换 Token"})
}

// handleOAuthCallback 是面板域名上的 /auth/callback-{vendor} 路径。
// OAuth 回调只能落在发起登录那台机器的 localhost 白名单端口上，公网域名收不到
// 上游回调；这里给一页说明，避免 404。
func (s *Server) handleOAuthCallback(w http.ResponseWriter, r *http.Request) {
	vendor := "zai"
	if strings.Contains(r.URL.Path, "google") {
		vendor = "google"
	}
	port := oauth.CallbackPorts[0]
	s.oauthMu.Lock()
	if s.oauthFlow != nil && s.oauthFlow.Port != 0 {
		port = s.oauthFlow.Port
	}
	s.oauthMu.Unlock()
	html := fmt.Sprintf(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>AutoClaw 登录回调</title>
<style>body{font-family:-apple-system,"PingFang SC",sans-serif;display:flex;justify-content:center;align-items:center;min-height:100vh;margin:0;background:#f5f6fa;padding:16px;box-sizing:border-box}
.c{background:#fff;border-radius:16px;box-shadow:0 8px 30px rgba(0,0,0,.08);padding:32px;max-width:460px}
h1{font-size:18px;margin:0 0 10px}p{color:#555;font-size:14px;line-height:1.8;margin:6px 0}
code{background:#f0f1f6;padding:2px 6px;border-radius:5px;font-size:12px;word-break:break-all}</style></head>
<body><div class="c"><h1>授权回调需要在本地端口完成</h1>
<p>AutoClaw 的 OAuth 只接受白名单本地回调端口（<code>localhost:%d/auth/callback-%s</code>）。面板跑在服务器上时，请在你自己的电脑上先开一条 SSH 隧道，再走面板里的「国际版登录」：</p>
<p><code>ssh -L %d:127.0.0.1:%d root@%s</code></p>
<p>打开隧道后回到面板重新发起登录即可。</p></div></body></html>`, port, vendor, port, port, r.Host)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(html))
}

func (s *Server) handleAccountsImport(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" {
		name := r.FormValue("name")
		accessToken := r.FormValue("access_token")
		refreshToken := r.FormValue("refresh_token")
		if accessToken == "" {
			s.renderTemplate(w, "import.html", "accounts", map[string]any{"Error": "Access Token 不能为空", "Name": name})
			return
		}
		deviceID := "import-" + fmt.Sprintf("%x", time.Now().UnixNano())
		_, err := db.AddAccount(name, accessToken, refreshToken, "zai", "", "", deviceID)
		if err != nil {
			s.renderTemplate(w, "import.html", "accounts", map[string]any{"Error": err.Error(), "Name": name})
			return
		}
		http.Redirect(w, r, "/accounts", http.StatusSeeOther)
		return
	}
	s.renderTemplate(w, "import.html", "accounts", nil)
}

func (s *Server) handleCheckin(w http.ResponseWriter, r *http.Request) {
	accounts, _ := db.ListAccounts()
	logs, _ := db.ListRecentCheckinLogs(50)
	s.renderTemplate(w, "checkin.html", "checkin", map[string]any{
		"Accounts":    accounts,
		"CheckinLogs": logs,
		"AutoCheckin": AutoCheckinEnabled(),
		"AutoLastRun": autoCheckinLastRunText(),
	})
}

// handleCheckinAuto 开关自动签到（POST auto=1/0）。
func (s *Server) handleCheckinAuto(w http.ResponseWriter, r *http.Request) {
	on := r.FormValue("auto") == "1" || r.FormValue("auto") == "on" || r.FormValue("auto") == "true"
	if err := SetAutoCheckin(on); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "msg": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "auto": on})
}

func (s *Server) handleCheckinRun(w http.ResponseWriter, r *http.Request) {
	results := s.runCheckinAll(r.Context(), false)
	logs, _ := db.ListRecentCheckinLogs(50)
	// 手动点击后只返回日志面板片段（htmx outerHTML 替换 #checkin-logbox）
	s.renderFragment(w, "checkin.html", "checkin_logbox", map[string]any{
		"Results":     results,
		"CheckinLogs": logs,
	})
}

// renderFragment 渲染模板里单个 define 片段（用于 htmx 局部刷新）。
// name 是模板文件名（如 checkin.html / logs.html），define 是其中的片段名。
func (s *Server) renderFragment(w http.ResponseWriter, name, define string, data map[string]any) {
	tmpl := template.Must(template.New("").Funcs(templateFuncs()).Parse(s.tmplStr(name)))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(w, define, data); err != nil {
		http.Error(w, err.Error(), 500)
	}
}

func ifEmpty(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	apikey, _ := db.GetConfig("api_key")
	apiKeys := loadAPIKeys()
	accounts, _ := db.ListAccounts()
	// Fetch models with API key
	models := []string{}
	modelsReq, _ := http.NewRequest("GET", "http://"+r.Host+"/v1/models", nil)
	if s.apiKey != "" {
		modelsReq.Header.Set("Authorization", "Bearer "+s.apiKey)
	}
	resp, err := http.DefaultClient.Do(modelsReq)
	if err == nil {
		defer resp.Body.Close()
		var data struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		json.NewDecoder(resp.Body).Decode(&data)
		for _, m := range data.Data {
			models = append(models, m.ID)
		}
	}
	s.renderTemplate(w, "settings.html", "settings", map[string]any{
		"Strategy":      s.strategy,
		"DBPath":        "~/.autoclawpi/autoclawpi.db",
		"DBSize":        "OK",
		"TotalAccounts": len(accounts),
		"Models":        models,
		"APIKey":        apikey,
		"APIKeys":       apiKeys,
	})
}

type apiKeyEntry struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

func loadAPIKeys() []apiKeyEntry {
	data, _ := db.GetConfig("api_keys")
	if data == "" {
		return nil
	}
	var keys []apiKeyEntry
	json.Unmarshal([]byte(data), &keys)
	return keys
}

func saveAPIKeys(keys []apiKeyEntry) {
	b, _ := json.Marshal(keys)
	db.SetConfig("api_keys", string(b))
}

func (s *Server) handleSettingsPassword(w http.ResponseWriter, r *http.Request) {
	pwd := r.FormValue("password")
	if pwd == "" {
		w.Write([]byte(`<span style="color:#f87171">密码不能为空</span>`))
		return
	}
	s.password = pwd
	http.SetCookie(w, &http.Cookie{Name: "panel_auth", Value: pwd, Path: "/", MaxAge: 86400 * 30, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	w.Write([]byte(`<span style="color:#34d399">密码已更新</span>`))
}

func (s *Server) handleSettingsStrategy(w http.ResponseWriter, r *http.Request) {
	strat := r.FormValue("strategy")
	if strat != "" {
		s.strategy = strat
	}
	w.Write([]byte(`<span style="color:#34d399">轮询策略已更新</span>`))
}

func (s *Server) handleSettingsAPIKey(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	key := r.FormValue("apikey")
	if name == "" || key == "" {
		w.Write([]byte(`<span style="color:#f87171">名称和 Key 不能为空</span>`))
		return
	}
	keys := loadAPIKeys()
	keys = append(keys, apiKeyEntry{Name: name, Key: key})
	saveAPIKeys(keys)
	w.Write([]byte(`<span style="color:#34d399">API Key 已添加</span>`))
}

func (s *Server) handleSettingsAPIKeyDelete(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	if name == "" {
		w.Write([]byte(`<span style="color:#f87171">名称不能为空</span>`))
		return
	}
	keys := loadAPIKeys()
	filtered := keys[:0]
	for _, k := range keys {
		if k.Name != name {
			filtered = append(filtered, k)
		}
	}
	saveAPIKeys(filtered)
	w.Write([]byte(`<span style="color:#34d399">API Key 已删除</span>`))
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	logs, _ := db.ListLogs(100)
	totalReq, totalTokens, totalCost, _ := db.LogStats()
	s.renderTemplate(w, "logs.html", "logs", map[string]any{
		"BaseURL":     baseURLOf(r),
		"Logs":        logs,
		"TotalReq":    totalReq,
		"TotalTokens": totalTokens,
		"TotalCost":   totalCost,
	})
}

// handleLogsPanel 只渲染请求日志面板片段（htmx 每 3 秒轮询，实时刷新）。
func (s *Server) handleLogsPanel(w http.ResponseWriter, r *http.Request) {
	logs, _ := db.ListLogs(100)
	totalReq, totalTokens, totalCost, _ := db.LogStats()
	s.renderFragment(w, "logs.html", "logs_panel", map[string]any{
		"BaseURL":     baseURLOf(r),
		"Logs":        logs,
		"TotalReq":    totalReq,
		"TotalTokens": totalTokens,
		"TotalCost":   totalCost,
	})
}

func (s *Server) handleDocs(w http.ResponseWriter, r *http.Request) {
	models := fetchModels("http://"+r.Host+"/v1/models", s.apiKey)
	s.renderTemplate(w, "docs.html", "docs", map[string]any{"Models": models, "BaseURL": baseURLOf(r)})
}

// baseURLOf 返回当前请求的对外地址（协议+主机），用于文档里的 curl 示例，
// 不把部署域名写死在模板里。
func baseURLOf(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	accounts, _ := db.ListAccounts()
	s.renderTemplate(w, "health.html", "health", map[string]any{"Accounts": accounts})
}

func (s *Server) handleHealthRun(w http.ResponseWriter, r *http.Request) {
	accounts, _ := db.ListAccounts()
	type result struct {
		ID        int64  `json:"id"`
		OK        bool   `json:"ok"`
		Refreshed bool   `json:"refreshed"`
		Error     string `json:"error,omitempty"`
	}
	var results []result
	for _, a := range accounts {
		if !a.Active {
			results = append(results, result{ID: a.ID, OK: false, Error: "已停用"})
			continue
		}
		// Try refresh directly
		rerr := s.refreshTokenAPI(&a)
		if rerr == nil {
			_ = db.UpdateAccount(&a)
			results = append(results, result{ID: a.ID, OK: true, Refreshed: true})
			continue
		}
		a.Active = false
		_ = db.UpdateAccount(&a)
		results = append(results, result{ID: a.ID, OK: false, Error: rerr.Error()})
	}
	writeJSON(w, 200, map[string]any{"results": results})
}

func (s *Server) refreshTokenAPI(acct *db.Account) error {
	if acct.RefreshToken == "" {
		return fmt.Errorf("缺少 refresh token")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	devID := acct.DeviceID
	if v := jwtDeviceID(acct.RefreshToken); v != "" {
		devID = v
	}
	out, err := s.cl.RefreshWithDevice(ctx, acct.RefreshToken, devID)
	if err != nil {
		return err
	}
	if out.Code != 0 || out.Data == nil || out.Data.AccessToken == "" {
		return fmt.Errorf("续期失败 code=%d msg=%s", out.Code, out.Msg)
	}
	acct.AccessToken = out.Data.AccessToken
	if out.Data.RefreshToken != "" {
		acct.RefreshToken = out.Data.RefreshToken
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// fetchBalance mengambil saldo points dari server.
func fetchBalance(ctx context.Context, token string, cl *client.Client) int {
	ts := time.Now().Unix()
	hdrs := map[string]string{
		"authorization":    token,
		"X-Lang":           "en",
		"X-Product":        "autoclaw",
		"X-Version":        "1.17.9",
		"X-Tm":             "linux",
		"X-Client-Type":    "pc",
		"X-Auth-Appid":     "100003",
		"X-Auth-TimeStamp": fmt.Sprintf("%d", ts),
		"X-Auth-Sign":      sign.Sign(ts),
		"X-Trace-Id":       sign.UUID(),
	}
	req, err := http.NewRequestWithContext(ctx, "GET", cl.UserAPIBase+"/agent-assetmgr/api/v1/wallet-instances?biz_app_id=autoclaw", nil)
	if err != nil {
		return 0
	}
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var data struct {
		Code int `json:"code"`
		Data *struct {
			TotalBalance float64 `json:"total_balance"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return 0
	}
	if data.Data == nil {
		return 0
	}
	return int(data.Data.TotalBalance)
}
