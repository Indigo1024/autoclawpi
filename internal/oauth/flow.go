// Package oauth 实现 AutoClaw 国际版面板内网页 OAuth 登录流程。
//
// 链路（与 magpie-community/plugins 的 autoclaw 包、官方桌面客户端一致）：
//
//	POST /userapi/overseasv1/oauth-captcha-config    ← 是否需要阿里云滑块
//	（需要则用户在面板内页面完成滑块，拿到 ali_captcha_verify_param）
//	POST /userapi/overseasv1/{vendor}-oauth-url     ← 带 navigate_uri + 滑块回执换授权页
//	浏览器打开授权页（Google / z.ai）→ 302 回本地临时回调
//	GET  http://localhost:<port>/auth/callback-{vendor}?code=...&state=...
//	POST /userapi/overseasv1/{vendor}-oauth-login   ← code + state + 同一 navigate_uri 换 token
//
// navigate_uri 必须是官方 OAuth client 注册过的白名单形态：
// http://localhost:<18432|19654|19723|53699>/auth/callback-<vendor>，端口按序探测。
//
// 因为回调只能落在「发起登录的那台机器」的 loopback 上，面板跑在远程服务器时，
// 授权完成后的回调需要经浏览器到服务器的通路（首尔部署走 nginx 把该路径反代到
// 临时回调端口，见 handled 说明）；见 README 的「已知限制」。
package oauth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/hirotomasato/autoclawpi/internal/client"
)

// CallbackPorts 是官方 OAuth client 的 loopback 白名单端口，按序尝试。
var CallbackPorts = []int{18432, 19654, 19723, 53699}

// CallbackPath 返回 provider 对应的回调路径。
func CallbackPath(vendor string) string {
	if vendor == "google" {
		return "/auth/callback-google"
	}
	return "/auth/callback-zai"
}

// SessionTimeout 一次登录流程的最长等待时间。
const SessionTimeout = 5 * time.Minute

// Result 是一次 OAuth 登录的最终结果。
type Result struct {
	Vendor       string
	AccessToken  string
	RefreshToken string
	UserID       string
	UserName     string
	DeviceID     string
	State        string
}

// Flow 一次进行中的面板内 OAuth 登录。
//
// 状态机：waiting_captcha → waiting_authorize → exchanging → success / failed / cancelled。
type Flow struct {
	Vendor   string
	DeviceID string
	Navigate string // 交给上游的 navigate_uri
	Port     int
	PanelURL string // 用户回到面板的地址（可选，回调落地页的链接）

	mu             sync.Mutex
	status         string
	errMsg         string
	authURL        string
	expectedSt     string
	code           string
	state          string
	captchaDone    bool
	exchanging     bool
	verifyParam    string
	createdAt      time.Time
	finishedAt     time.Time
	result         *Result
	savedAccountID int64
	savedPoints    int

	server   *http.Server
	listener net.Listener
	timer    *time.Timer
	notify   chan struct{}
}

// NewFlow 分配回调端口并启动临时回调服务。成功后状态为 waiting_captcha。
func NewFlow(panelURL string, vendor string) (*Flow, error) {
	if vendor == "" {
		vendor = "zai"
	}
	if vendor != "zai" && vendor != "google" {
		return nil, fmt.Errorf("不支持的登录方式：%s", vendor)
	}
	f := &Flow{
		Vendor:    vendor,
		DeviceID:  newDeviceID(),
		PanelURL:  panelURL,
		status:    "waiting_captcha",
		createdAt: time.Now(),
		notify:    make(chan struct{}, 8),
	}
	if err := f.bind(); err != nil {
		return nil, err
	}
	f.timer = time.AfterFunc(SessionTimeout, func() { f.fail("等待授权超时（5 分钟），请重新发起登录") })
	return f, nil
}

// newDeviceID 生成标准 UUID v4（带横线）。官方客户端用 crypto.randomUUID()
// 持久化 device_id；上游对 device_id 要求 UUID 形，非 UUID 会回 400001
// （实测：缺/空 device_id 也是 400001）。
func newDeviceID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// bind 依次尝试白名单端口，都为占用才失败。
func (f *Flow) bind() error {
	var lastErr error
	for _, p := range CallbackPorts {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			lastErr = err
			continue
		}
		f.listener = ln
		f.Port = p
		f.Navigate = fmt.Sprintf("http://localhost:%d%s", p, CallbackPath(f.Vendor))
		srv := &http.Server{Handler: http.HandlerFunc(f.handleCallback)}
		f.server = srv
		go func() { _ = srv.Serve(ln) }()
		return nil
	}
	return fmt.Errorf("回调端口 %v 均被占用，无法发起登录：%v", CallbackPorts, lastErr)
}

func (f *Flow) handleCallback(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != CallbackPath(f.Vendor) {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	code, state := q.Get("code"), q.Get("state")
	if q.Get("error") != "" || code == "" {
		f.fail("授权被拒绝或未返回 code：" + firstNonEmpty(q.Get("error_description"), q.Get("error"), "用户可能取消了授权"))
		writePage(w, http.StatusBadRequest, false, "授权未完成，请回到面板重试。")
		return
	}
	f.mu.Lock()
	expect := f.expectedSt
	ok := expect != "" && state == expect
	if ok {
		f.code, f.state = code, state
		f.status = "exchanging"
	} else if expect == "" {
		// 授权还没发起（极快的手工回放）或已结束
	}
	f.mu.Unlock()
	if !ok {
		msg := "回调校验失败（state 不匹配），已拒绝本次回调，请重新发起登录。"
		if expect == "" {
			msg = "授权尚未发起或已结束，请回面板重新发起登录。"
		}
		writePage(w, http.StatusBadRequest, false, msg)
		return
	}
	f.signal()
	writePage(w, http.StatusOK, true, "授权成功，正在完成登录，请稍候并回到面板。")
}

// Status 返回当前状态快照，供面板轮询。
func (f *Flow) Status() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]any{
		"status":        f.status,
		"vendor":        f.Vendor,
		"port":          f.Port,
		"auth_url":      f.authURL,
		"error":         f.errMsg,
		"elapsed_s":     int(time.Since(f.createdAt).Seconds()),
		"captcha_ready": f.verifyParam != "",
	}
	if f.result != nil {
		out["account_id"] = f.result.UserID
		out["user_name"] = f.result.UserName
	}
	if f.savedAccountID > 0 {
		out["saved_account_id"] = f.savedAccountID
		out["points"] = f.savedPoints
	}
	return out
}

// StatusValue 返回状态字符串。
func (f *Flow) StatusValue() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

// WaitStateChange 阻塞到流程状态变化（或 timeout），返回当前状态。
// 给外层 runOAuthFlow 用：滑块被拒后在同一流程里重新验证时，靠它唤醒继续等回调。
func (f *Flow) WaitStateChange(ctx context.Context, maxWait time.Duration) string {
	select {
	case <-f.notify:
	case <-ctx.Done():
	case <-time.After(maxWait):
	}
	return f.StatusValue()
}

// SaveCaptcha 只保存滑块回执，不立刻换授权页。
// 官方流程（magpie 一致）是：滑块通过 → 存回执 → 用户点「继续授权」才提交，
// 给阿里云侧留出回执核验的时间；立刻提交会拿到 400001/630014。
func (f *Flow) SaveCaptcha(verifyParam string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.status {
	case "waiting_captcha", "failed":
	default:
		return fmt.Errorf("当前状态不允许提交验证（%s）", f.status)
	}
	if verifyParam == "" {
		return fmt.Errorf("验证回执为空，请重新完成滑块验证")
	}
	// 阿里 SDK 的回执是长 JSON（certifyId/deviceToken/…）。只有 "{}" / "null"
	// 之类明显无效的值在这里就拦住，别等上游回一个看不懂的 400001。
	trimmed := strings.TrimSpace(verifyParam)
	if trimmed == "{}" || trimmed == "null" || len(trimmed) < 20 {
		return fmt.Errorf("验证回执不完整（只有 %d 字符），请重新拖动一次滑块", len(trimmed))
	}
	f.verifyParam = verifyParam
	if f.status == "failed" {
		f.status = "waiting_captcha"
		f.errMsg = ""
	}
	return nil
}

// CaptchaReady 返回是否已收到滑块回执。
func (f *Flow) CaptchaReady() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.verifyParam != ""
}

// SubmitCaptcha 接收面板页面上报的滑块回执，随后换授权页地址。
func (f *Flow) SubmitCaptcha(ctx context.Context, cl *client.Client, verifyParam string) (string, error) {
	f.mu.Lock()
	needRebind := false
	switch f.status {
	case "waiting_captcha":
	case "failed":
		// 上次滑块被拒（630014）：允许在同一流程里重新验证，重新占住回调端口
		f.status = "waiting_captcha"
		f.errMsg = ""
		needRebind = true
	default:
		st := f.status
		f.mu.Unlock()
		return "", fmt.Errorf("当前状态不允许提交验证（%s）", st)
	}
	if verifyParam == "" {
		// 调用方只给了空值：用之前 SaveCaptcha 存下的回执
		verifyParam = f.verifyParam
	} else {
		f.verifyParam = verifyParam
	}
	if verifyParam == "" {
		f.mu.Unlock()
		return "", fmt.Errorf("缺少滑块回执，请先完成安全验证")
	}
	f.status = "waiting_authorize"
	f.mu.Unlock()

	if needRebind {
		f.rebind()
	}

	captcha := map[string]any{"ali_captcha_verify_param": verifyParam}
	authURL, state, err := cl.OAuthURLWithDevice(ctx, f.Vendor, f.Navigate, "autoclaw", captcha, f.DeviceID)
	if err != nil {
		msg := explainOAuthErr(err)
		f.fail(msg)
		return "", fmt.Errorf("%s", msg)
	}
	if state == "" {
		// 上游把 state 放在授权页 URL 的 query 里，从 URL 抓一次兜底
		if u, perr := url.Parse(authURL); perr == nil {
			state = u.Query().Get("state")
		}
	}
	if state == "" {
		f.fail("上游授权页地址缺少 state 参数，回调校验无法进行")
		return "", fmt.Errorf("上游授权页地址缺少 state 参数")
	}
	f.mu.Lock()
	f.expectedSt = state
	f.authURL = authURL
	f.mu.Unlock()
	return authURL, nil
}

// Wait 等待回调（或失败/取消/超时），拿到 code 后换 token 并返回结果。
func (f *Flow) Wait(ctx context.Context, cl *client.Client) (*Result, error) {	deadline := time.Now().Add(SessionTimeout)
	for {
		f.mu.Lock()
		st, code, state, errMsg := f.status, f.code, f.state, f.errMsg
		res := f.result
		f.mu.Unlock()
		if res != nil {
			return res, nil
		}
		switch st {
		case "success":
			return f.result, nil
		case "failed", "cancelled":
			return nil, fmt.Errorf("%s", firstNonEmpty(errMsg, "登录已取消"))
		case "exchanging":
			return f.exchange(ctx, cl, code, state)
		}
		if time.Now().After(deadline) {
			f.fail("等待回调超时，请重新发起登录")
			return nil, fmt.Errorf("等待回调超时")
		}
		select {
		case <-f.notify:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// exchange 用回调里的 code/state 调 oauth-login 换 token。
func (f *Flow) exchange(ctx context.Context, cl *client.Client, code, state string) (*Result, error) {
	f.mu.Lock()
	if f.result != nil {
		r := f.result
		f.mu.Unlock()
		return r, nil
	}
	if f.exchanging {
		f.mu.Unlock()
		return nil, fmt.Errorf("正在换取 Token")
	}
	f.exchanging = true
	f.mu.Unlock()

	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := cl.LoginWithDevice(cctx, f.Vendor, code, state, f.Navigate, f.DeviceID)
	if err != nil {
		msg := explainOAuthErr(err)
		log.Printf("[oauth] 换取 Token 失败（vendor=%s）：%v", f.Vendor, err)
		f.mu.Lock()
		f.exchanging = false
		f.mu.Unlock()
		f.fail(msg)
		return nil, fmt.Errorf("%s", msg)
	}
	if out.Code != 0 || out.Data == nil || out.Data.AccessToken == "" {
		msg := fmt.Sprintf("换取 Token 失败（%d）%s", out.Code, out.Msg)
		switch out.Code {
		case 400002:
			msg = fmt.Sprintf("换取 Token 失败（400002 %s）：code 已用过或 state 不匹配，请重新发起登录", out.Msg)
		case 630000, 631000:
			msg = fmt.Sprintf("换取 Token 失败（%d %s）：登录授权已失效，请重新发起登录", out.Code, out.Msg)
		case 631001:
			msg = "换取 Token 失败（631001）：回调里的 code 已失效（超过 5 分钟或已用过），请重新发起登录"
		case 429, 429000, 429001, 630429:
			msg = fmt.Sprintf("换取 Token 失败（%d %s）：上游限流，请稍等后再试", out.Code, out.Msg)
		case 630014:
			msg = "换取 Token 失败（630014）：授权被上游审核拒绝（常见原因：该 z.ai 账号尚未注册/被风控/同设备登录了多个号）。请确认该账号已在 z.ai 官网注册并正常登录过，或换个账号/网络环境后再试"
		}
		if out.Code == 429000 || strings.Contains(out.Msg, "too many") || strings.Contains(out.Msg, "频繁") {
			msg = fmt.Sprintf("换取 Token 失败（%d）：上游限流，请稍等一会儿再试", out.Code)
		}
		log.Printf("[oauth] 换取 Token 失败（vendor=%s code=%d msg=%s）", f.Vendor, out.Code, out.Msg)
		f.mu.Lock()
		f.exchanging = false
		f.mu.Unlock()
		f.fail(msg)
		return nil, fmt.Errorf("%s", msg)
	}
	userID := ""
	if out.Data.UserID != nil {
		userID = fmt.Sprint(out.Data.UserID)
	}
	if userID == "" {
		userID = firstNonEmpty(jwtClaim(out.Data.AccessToken, "user_id"), jwtClaim(out.Data.RefreshToken, "user_id"))
	}
	// 上游把 device_id 写进 refresh token 的 JWT；后续 refresh 要与它一致，
	// 否则换出来的 token 不被认（magpie 同样从 RT 取 device_id）。
	deviceID := f.DeviceID
	if d := jwtClaim(out.Data.RefreshToken, "device_id"); d != "" {
		deviceID = d
	}
	res := &Result{
		Vendor:       f.Vendor,
		AccessToken:  out.Data.AccessToken,
		RefreshToken: out.Data.RefreshToken,
		UserID:       userID,
		UserName:     out.Data.UserName,
		DeviceID:     deviceID,
		State:        state,
	}
	f.mu.Lock()
	f.result = res
	// 状态保持 exchanging：真正变为 success 由调用方入库成功后 MarkSaved 设置，
	// 这样面板不会在账号尚未写出前就报「登录成功」。
	if f.savedAccountID > 0 {
		f.status = "success"
	}
	f.mu.Unlock()
	f.closeListener()
	f.signal()
	return res, nil
}

// InjectCallback 接收用户手动粘贴的回调地址（浏览器被带到 localhost 但连不通时
// 的兜底通路）：校验 state 后与自动回调同样进入换取 Token 阶段。
func (f *Flow) InjectCallback(raw string) error {
	raw = strings.TrimSpace(raw)
	// 用户可能只粘了 query 片段（code=..&state=..）或整条 URL，两种都收
	if !strings.Contains(raw, "code=") && !strings.Contains(raw, "state=") && strings.Contains(raw, "/auth/callback-") {
		raw = "http://localhost/" + raw
	}
	if !strings.Contains(raw, "?") && (strings.Contains(raw, "code=") || strings.Contains(raw, "state=")) {
		raw = "http://localhost/?" + raw
	}
	// 去掉复制时常带的换行/空白
	raw = strings.Join(strings.Fields(raw), "")
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("回调地址无法解析：%v", err)
	}
	q := u.Query()
	code := q.Get("code")
	if q.Get("error") != "" || code == "" {
		return fmt.Errorf("回调地址里没有 code：%s", firstNonEmpty(q.Get("error_description"), q.Get("error"), "请确认复制完整"))
	}
	state := q.Get("state")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.status {
	case "success", "failed", "cancelled":
		return fmt.Errorf("本次登录已结束，请重新发起")
	case "waiting_captcha":
		return fmt.Errorf("授权尚未发起，请先完成安全验证")
	}
	if f.expectedSt == "" || state != f.expectedSt {
		return fmt.Errorf("回调地址里的 state 与本次登录不匹配，已拒绝")
	}
	f.code, f.state = code, state
	f.status = "exchanging"
	f.signal()
	return nil
}

// Cancel 取消进行中的登录并关闭临时回调端口。
func (f *Flow) Cancel() {
	f.mu.Lock()
	if f.status != "success" && f.status != "failed" && f.result == nil {
		f.status = "cancelled"
		f.errMsg = "已取消登录"
		f.finishedAt = time.Now()
	}
	f.mu.Unlock()
	f.closeListener()
	f.signal()
}

// MarkFailed 由调用方标记流程失败（例如入库失败）。
func (f *Flow) MarkFailed(msg string) { f.fail(msg) }

// MarkSaved 记录账号已入库与余额，供面板显示最终结果。
func (f *Flow) MarkSaved(accountID int64, points int) {
	f.mu.Lock()
	f.savedAccountID = accountID
	f.savedPoints = points
	if f.status == "exchanging" {
		f.status = "success"
		f.finishedAt = time.Now()
	}
	f.mu.Unlock()
	f.signal()
}

// rebind 在失败重试时重新占住回调端口与超时定时器。
func (f *Flow) rebind() {
	f.mu.Lock()
	need := f.listener == nil || f.server == nil
	f.listener, f.server = nil, nil
	f.mu.Unlock()
	if !need {
		return
	}
	if err := f.bind(); err != nil {
		// 端口被别的进程抢走：明确告知，面板会提示重新发起
		f.fail(err.Error())
		return
	}
	f.mu.Lock()
	if f.timer == nil {
		f.timer = time.AfterFunc(SessionTimeout, func() { f.fail("等待授权超时（5 分钟），请重新发起登录") })
	}
	f.mu.Unlock()
}

func (f *Flow) fail(msg string) {
	f.mu.Lock()
	if f.status != "success" {
		f.status = "failed"
		f.errMsg = msg
		f.finishedAt = time.Now()
	}
	f.mu.Unlock()
	f.closeListener()
	f.signal()
}

func (f *Flow) closeListener() {
	f.mu.Lock()
	srv, ln, timer := f.server, f.listener, f.timer
	f.server, f.listener, f.timer = nil, nil, nil
	f.mu.Unlock()
	if timer != nil {
		timer.Stop()
	}
	if srv != nil {
		_ = srv.Close()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

func (f *Flow) signal() {
	select {
	case f.notify <- struct{}{}:
	default:
	}
}

func writePage(w http.ResponseWriter, status int, ok bool, note string) {
	title, color := "授权失败", "#d43c3c"
	if ok {
		title, color = "授权成功", "#1a9c5b"
	}
	html := fmt.Sprintf(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>AutoClaw 登录</title>
<style>body{font-family:-apple-system,"PingFang SC",sans-serif;display:flex;justify-content:center;align-items:center;min-height:100vh;margin:0;background:#f5f6fa;padding:16px;box-sizing:border-box}
.c{background:#fff;border-radius:16px;box-shadow:0 8px 30px rgba(0,0,0,.08);padding:36px 32px;text-align:center;max-width:420px}
h1{font-size:18px;margin:0 0 8px;color:%s}p{color:#666;font-size:14px;line-height:1.7;margin:0}</style></head>
<body><div class="c"><h1>%s</h1><p>%s</p></div></body></html>`, color, title, note)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(html))
}

// explainOAuthErr 把上游错误翻成可操作的中文提示。
func explainOAuthErr(err error) string {
	msg := err.Error()
	if c := extractCode(msg); c != 0 {
		switch c {
		case 630014:
			return "安全验证（滑块）校验失败，请重新点击验证后再试"
		case 400001:
			return "请求参数被上游拒绝（400001）：请确认滑块已完成且回调地址在白名单内"
		case 630000, 631000:
			return "需要重新登录授权（账号态失效）"
		case 631001:
			return "登录失败：回调里的 code 已失效（超过 5 分钟或已用过），请重新发起登录"
		}
	}
	if len(msg) > 220 {
		msg = msg[:220] + "…"
	}
	return msg
}

func extractCode(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '=' {
			n := 0
			j := i + 1
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				n = n*10 + int(s[j]-'0')
				j++
			}
			if j > i+1 {
				return n
			}
		}
	}
	return 0
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// jwtClaim 从 token（可能是 "Bearer x.y.z"）的 payload 里取一个字符串 claim。
func jwtClaim(token, key string) string {
	raw := strings.TrimSpace(token)
	raw = strings.TrimPrefix(raw, "Bearer ")
	raw = strings.TrimSpace(raw)
	parts := strings.Split(raw, ".")
	if len(parts) < 2 {
		return ""
	}
	payload := strings.NewReplacer("-", "+", "_", "/").Replace(parts[1])
	if m := len(payload) % 4; m != 0 {
		payload += strings.Repeat("=", 4-m)
	}
	b, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return ""
	}
	switch v := m[key].(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%.0f", v)
	}
	return ""
}

// DecodeCaptchaBody 从 POST body 中取出滑块回执（兼容两种字段名）。
func DecodeCaptchaBody(body []byte) string {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return ""
	}
	for _, k := range []string{"verifyParam", "captchaVerifyParam", "receipt", "ali_captcha_verify_param"} {
		if raw, ok := m[k]; ok {
			var s string
			if json.Unmarshal(raw, &s) == nil && s != "" {
				return s
			}
			return string(raw)
		}
	}
	return ""
}
