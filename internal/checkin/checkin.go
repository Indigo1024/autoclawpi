// Package checkin adalah modul mandiri untuk alur check-in AutoClaw
// (versi internasional). Logika disalin dari plugin magpie
// (packages/autoclaw/index.mjs) agar bisa di-hot-update terpisah dari
// proxy chat.
//
// Urutan yang dijalankan untuk satu akun:
//
//  1. POST /userapi/v1/agent-refresh      (hanya bila access token ditolak 401/403)
//  2. POST /userapi/v1/user-info          (wajib, memicu reward aktivitas login)
//  3. GET  /autoclaw-proxy/proxy/autoclaw-task-list
//     POST /autoclaw-proxy/proxy/autoclaw-task-complete  {task_id:"daily_signin"}
//  4. GET  /asset-operation/api/v1/checkin/card
//     POST /asset-operation/api/v1/checkin/claim         {client_request_id:"<uuid>"}
//  5. GET  /agent-assetmgr/api/v1/ledgers_std?asset_type=point&wallet_type=all  (opsional)
package checkin

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/hirotomasato/autoclawpi/internal/client"
	"github.com/hirotomasato/autoclawpi/internal/sign"
)

const (
	appID  = "100003"
	appKey = "38d2391985e2369a5fb8227d8e6cd5e5"

	product = "autoclaw"

	// Header set untuk task-list / task-complete (plugin bizHeaders).
	bizChannel   = "AutoClaw4"
	bizClientVer = "1.18.1"
	userAgentBiz = "AutoClaw/1.18.1 (linux-x64)"
	// Header set untuk kartu check-in 2.6 (identity_gateway).
	officialChannel  = "official"
	checkinGlobalVer = "2.6.1"
	checkinChrome    = "152.0.7977.130"
	checkinElectron  = "44.7.0"
	// Header set untuk user-info (resep 2026-11-06: reward aktivitas login).
	userInfoChannel = "AutoClaw20"
	userInfoVersion = "2.2.0"
	userInfoTm      = "win-x64"
	userInfoUA      = "AutoClaw/2.2.0 (win-x64)"

	checkinCardPath  = "/asset-operation/api/v1/checkin/card"
	checkinClaimPath = "/asset-operation/api/v1/checkin/claim"
	ledgerPath       = "/agent-assetmgr/api/v1/ledgers_std?asset_type=point&wallet_type=all"

	taskListPath     = "/autoclaw-proxy/proxy/autoclaw-task-list"
	taskCompletePath = "/autoclaw-proxy/proxy/autoclaw-task-complete"
	userInfoPath     = "/userapi/v1/user-info"

	// Kode error checkin kartu.
	codeAlreadyClaimed = 650304
)

// --- Struktur hasil ---

// Part adalah hasil satu set check-in (outcome mengikuti kontrak magpie).
type Part struct {
	Outcome string `json:"outcome"` // claimed | done | inactive | ineligible | failed
	Credit  int    `json:"credit,omitempty"`
	Streak  int    `json:"streak,omitempty"`
	Message string `json:"message,omitempty"`
}

// Balance menyimpan saldo sebelum/sesudah bila tersedia.
type Balance struct {
	Before int `json:"before"`
	After  int `json:"after"`
}

// Result adalah hasil lengkap satu akun dalam satu round.
type Result struct {
	AccountID   int64    `json:"account_id"`
	AccountName string   `json:"account_name"`
	Outcome     string   `json:"outcome"` // outcome gabungan: failed > claimed > done > ineligible > inactive
	Credit      int      `json:"credit,omitempty"`
	Streak      int      `json:"streak,omitempty"`
	Message     string   `json:"message,omitempty"`
	Task        *Part    `json:"task,omitempty"`
	Card        *Part    `json:"card,omitempty"`
	UserInfo    bool     `json:"user_info"`
	Refreshed   bool     `json:"refreshed,omitempty"`
	Balance     *Balance `json:"balance,omitempty"`
	Error       string   `json:"error,omitempty"`
}

// Runner menjalankan alur check-in untuk akun.
type Runner struct {
	Cl       *client.Client
	Domestic bool // kalau true memakai host domestik (default false)
}

// New membuat Runner dengan client default.
func New(cl *client.Client) *Runner {
	return &Runner{Cl: cl}
}

// --- Header builders ---

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func signHeaders(ts string) map[string]string {
	return map[string]string{
		"X-Auth-Appid":     appID,
		"X-Auth-TimeStamp": ts,
		"X-Auth-Sign":      md5Hex(appID + "&" + ts + "&" + appKey),
	}
}

func bareToken(t string) string {
	t = strings.TrimSpace(t)
	for {
		if len(t) >= 7 && strings.EqualFold(t[:7], "bearer ") {
			t = strings.TrimSpace(t[7:])
			continue
		}
		break
	}
	return t
}

// bizHeaders meniru plugin bizHeaders untuk task-list/task-complete.
func bizHeaders(token string) http.Header {
	ts := fmt.Sprintf("%d", time.Now().Unix())
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "*/*")
	h.Set("User-Agent", userAgentBiz)
	h.Set("X-Version", bizClientVer)
	h.Set("X-Tm", "linux")
	h.Set("X-Product", product)
	for k, v := range signHeaders(ts) {
		h.Set(k, v)
	}
	h.Set("X-Trace-Id", strings.ToLower(sign.UUID()))
	h.Set("X-Lang", "zh-CN")
	h.Set("X-Channel", bizChannel)
	h.Set("Origin", "http://localhost:18432")
	h.Set("Referer", "http://localhost:18432/")
	if t := bareToken(token); t != "" {
		h.Set("Authorization", "Bearer "+t)
	}
	return h
}

// zworkUA meniru UA Electron zwork untuk endpoint checkin 2.6.
func zworkUA(version string) string {
	return "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) zwork/" +
		version + " Chrome/" + checkinChrome + " Electron/" + checkinElectron + " Safari/537.36"
}

// checkinHeaders meniru checkinHeaders (identity_gateway, kartu 2.6).
func checkinHeaders(token string) http.Header {
	version := checkinGlobalVer
	ts := fmt.Sprintf("%d", time.Now().Unix())
	h := http.Header{}
	h.Set("Accept", "application/json")
	h.Set("User-Agent", zworkUA(version))
	h.Set("X-Version", version)
	h.Set("X-Product", product)
	for k, v := range signHeaders(ts) {
		h.Set(k, v)
	}
	h.Set("X-Lang", "zh-CN")
	h.Set("X-Channel", officialChannel)
	h.Set("X-Request-ID", sign.UUID())
	h.Set("x-trace-id", sign.UUID())
	if t := bareToken(token); t != "" {
		h.Set("Authorization", "Bearer "+t)
	}
	return h
}

// userInfoHeaders meniru header desktop resmi untuk user-info (resep 2026-11-06).
func userInfoHeaders(token string) http.Header {
	ts := fmt.Sprintf("%d", time.Now().Unix())
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "*/*")
	h.Set("User-Agent", userInfoUA)
	h.Set("X-Version", userInfoVersion)
	h.Set("X-Tm", userInfoTm)
	h.Set("X-Product", product)
	for k, v := range signHeaders(ts) {
		h.Set(k, v)
	}
	h.Set("X-Trace-Id", strings.ToLower(sign.UUID()))
	h.Set("X-Lang", "zh-CN")
	h.Set("X-Channel", userInfoChannel)
	if t := bareToken(token); t != "" {
		h.Set("Authorization", "Bearer "+t)
	}
	return h
}

// --- HTTP helper ---

type envelope struct {
	Code    int             `json:"code"`
	Msg     string          `json:"msg"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (e envelope) said() string {
	if e.Message != "" {
		return e.Message
	}
	return e.Msg
}

// do mengirim request dan mengembalikan body mentah + status HTTP.
func doReq(ctx context.Context, cl *client.Client, method, url string, hdr http.Header, body any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return 0, nil, err
	}
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := cl.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, b, nil
}

func parseEnv(b []byte) (*envelope, error) {
	var e envelope
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, err
	}
	return &e, nil
}

// --- Step 2: user-info ---

// UserInfo memanggil POST /userapi/v1/user-info dengan sidik desktop resmi.
// Mengembalikan true bila code=0 dan HTTP 2xx (berarti event aktivitas tercatat).
func (r *Runner) UserInfo(ctx context.Context, token, deviceID string) bool {
	base := r.Cl.UserAPIBase
	if deviceID == "" {
		deviceID = sign.UUID()
	}
	st, b, err := doReq(ctx, r.Cl, http.MethodPost, base+userInfoPath, userInfoHeaders(token),
		map[string]any{"source_id": product, "device_id": deviceID})
	if err != nil || st < 200 || st >= 300 {
		return false
	}
	e, err := parseEnv(b)
	if err != nil {
		return false
	}
	return e.Code == 0
}

// --- Step 3: task-list + task-complete ---

// TaskList mengembalikan daftar tugas; error bila 401/403 (login expired).
func (r *Runner) TaskList(ctx context.Context, token string) ([]map[string]any, error) {
	st, b, err := doReq(ctx, r.Cl, http.MethodGet, r.Cl.UserAPIBase+taskListPath, bizHeaders(token), nil)
	if err != nil {
		return nil, err
	}
	if st == 401 || st == 403 {
		return nil, &AuthError{Status: st, Body: string(b)}
	}
	if st < 200 || st >= 300 {
		return nil, fmt.Errorf("task-list HTTP %d", st)
	}
	e, err := parseEnv(b)
	if err != nil {
		return nil, err
	}
	var list []map[string]any
	if err := json.Unmarshal(e.Data, &list); err != nil {
		return nil, fmt.Errorf("task-list data bukan array: %v", err)
	}
	return list, nil
}

// AuthError menandai access token ditolak (bisa dicoba refresh).
type AuthError struct {
	Status int
	Body   string
}

func (e *AuthError) Error() string { return fmt.Sprintf("login expired (HTTP %d)", e.Status) }

// DailySignin menjalankan bagian task-list -> task-complete untuk daily_signin.
func (r *Runner) DailySignin(ctx context.Context, token string) *Part {
	tasks, err := r.TaskList(ctx, token)
	if err != nil {
		if ae, ok := err.(*AuthError); ok {
			return &Part{Outcome: "failed", Message: ae.Error()}
		}
		return &Part{Outcome: "failed", Message: err.Error()}
	}
	var task map[string]any
	for _, t := range tasks {
		if id, _ := t["task_id"].(string); id == "daily_signin" {
			task = t
			break
		}
	}
	if task == nil {
		return &Part{Outcome: "inactive", Message: "当前没有签到活动"}
	}
	if st, _ := task["status"].(string); st == "completed" {
		return &Part{Outcome: "done", Credit: intOf(task["reward_points"])}
	}
	// task-complete (idempotent di server)
	st, b, err := doReq(ctx, r.Cl, http.MethodPost, r.Cl.UserAPIBase+taskCompletePath,
		bizHeaders(token), map[string]any{"task_id": "daily_signin", "source_id": product})
	if err != nil {
		return &Part{Outcome: "failed", Message: "签到接口无响应: " + err.Error()}
	}
	// 2026-12-18 起上游 task-complete 已下线（全部 host 返回 404），每日签到改由
	// 连续签到卡片（checkin/card）领取。记 inactive 而不是 failed：不让整次签到判失败
	// 反复重试，当天由卡片的结果决定。
	if st == http.StatusNotFound {
		return &Part{Outcome: "inactive", Message: "每日签到接口已下线（HTTP 404），由连续签到卡片替代"}
	}
	if st < 200 || st >= 300 {
		return &Part{Outcome: "failed", Message: fmt.Sprintf("签到接口 HTTP %d: %s", st, truncateText(b, 200))}
	}
	e, err := parseEnv(b)
	if err != nil {
		return &Part{Outcome: "failed", Message: "签到回复无法解析"}
	}
	var d struct {
		Success         bool `json:"success"`
		AlreadyComplete bool `json:"already_completed"`
		RewardPoints    int  `json:"reward_points"`
		ContinuousDays  int  `json:"continuous_days"`
	}
	_ = json.Unmarshal(e.Data, &d)
	if d.Success {
		msg := fmt.Sprintf("已签到 +%d", d.RewardPoints)
		if d.ContinuousDays > 0 {
			msg += fmt.Sprintf(" · 连续 %d 天", d.ContinuousDays)
		}
		return &Part{Outcome: "claimed", Credit: d.RewardPoints, Streak: d.ContinuousDays, Message: msg}
	}
	if d.AlreadyComplete {
		return &Part{Outcome: "done", Credit: d.RewardPoints}
	}
	return &Part{Outcome: "failed", Message: fmt.Sprintf("签到失败: %s", e.said())}
}

func intOf(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}

func truncateText(b []byte, n int) string {
	if len(b) > n {
		return string(b[:n]) + "..."
	}
	return string(b)
}

// --- Step 4: kartu checkin (2.6) ---

type checkinCardData struct {
	BizDate       string `json:"biz_date"`
	CardVisible   bool   `json:"card_visible"`
	ClaimStatus   string `json:"claim_status"`
	ClaimedAmount any    `json:"claimed_amount"`
	Daily         *struct {
		Streak *struct {
			CurrentStreakDays      int  `json:"current_streak_days"`
			ProjectedCurrentStreak *int `json:"projected_current_streak_days"`
		} `json:"streak"`
	} `json:"daily"`
}

func cardRefusal(e *envelope) *Part {
	if e.Code == 650301 {
		msg := "连续签到不可领"
		if s := e.said(); s != "" {
			msg += "（" + s + "）"
		}
		return &Part{Outcome: "ineligible", Message: msg}
	}
	if e.Code == codeAlreadyClaimed {
		return &Part{Outcome: "done"}
	}
	return &Part{Outcome: "failed", Message: fmt.Sprintf("连续签到失败：%s（%d）", e.said(), e.Code)}
}

// CheckinCard menjalankan GET card -> POST claim (bila belum diklaim).
func (r *Runner) CheckinCard(ctx context.Context, token string) *Part {
	base := r.Cl.UserAPIBase
	st, b, err := doReq(ctx, r.Cl, http.MethodGet, base+checkinCardPath, checkinHeaders(token), nil)
	if err != nil {
		return &Part{Outcome: "failed", Message: "连续签到卡片无响应: " + err.Error()}
	}
	if st < 200 || st >= 300 {
		return &Part{Outcome: "failed", Message: fmt.Sprintf("连续签到卡片 HTTP %d: %s", st, truncateText(b, 200))}
	}
	e, err := parseEnv(b)
	if err != nil {
		return &Part{Outcome: "failed", Message: "连续签到卡片无法解析"}
	}
	if e.Code != 0 {
		return cardRefusal(e)
	}
	var card checkinCardData
	if err := json.Unmarshal(e.Data, &card); err != nil || card.BizDate == "" {
		return &Part{Outcome: "failed", Message: "连续签到卡片无法解析"}
	}
	if !card.CardVisible {
		return &Part{Outcome: "inactive", Message: "此账号无连续签到卡片"}
	}
	streakBefore := 0
	var projected *int
	if card.Daily != nil && card.Daily.Streak != nil {
		streakBefore = card.Daily.Streak.CurrentStreakDays
		projected = card.Daily.Streak.ProjectedCurrentStreak
	}
	if card.ClaimStatus == "claimed" {
		return &Part{Outcome: "done", Credit: intOf(card.ClaimedAmount), Streak: pick(streakBefore, projected)}
	}
	if card.ClaimStatus == "processing" {
		return &Part{Outcome: "failed", Message: "连续签到奖励发放中，稍后再查"}
	}
	// claim dengan client_request_id uuid (idempotent)
	body := map[string]any{"client_request_id": sign.UUID()}
	hdr := checkinHeaders(token)
	hdr.Set("Content-Type", "application/json")
	st, b, err = doReq(ctx, r.Cl, http.MethodPost, base+checkinClaimPath, hdr, body)
	if err != nil {
		return &Part{Outcome: "failed", Message: "连续签到领取无响应: " + err.Error()}
	}
	if st < 200 || st >= 300 {
		return &Part{Outcome: "failed", Message: fmt.Sprintf("连续签到领取 HTTP %d: %s", st, truncateText(b, 200))}
	}
	e, err = parseEnv(b)
	if err != nil {
		return &Part{Outcome: "failed", Message: "连续签到领取结果无法解析"}
	}
	if e.Code != 0 {
		p := cardRefusal(e)
		if p.Outcome != "done" {
			return p
		}
		// 650304: sudah diklaim di tempat lain. Baca kartu lagi untuk credit/streak.
		p.Credit = intOf(card.ClaimedAmount)
		p.Streak = pick(streakBefore, projected)
		return p
	}
	var d struct {
		Result        string `json:"result"`
		ClaimedAmount any    `json:"claimed_amount"`
		Streak        any    `json:"streak"`
		Items         []struct {
			Replayed bool `json:"replayed"`
		} `json:"items"`
	}
	_ = json.Unmarshal(e.Data, &d)
	streak := pick(streakBefore, projected)
	if s, ok := d.Streak.(map[string]any); ok {
		if v := intOf(s["current_streak_days"]); v > 0 {
			streak = v
		}
	}
	if d.Result == "partial_success" {
		return &Part{Outcome: "failed", Credit: intOf(d.ClaimedAmount), Streak: streak,
			Message: "连续签到部分到账，其余稍后重试"}
	}
	if d.Result != "success" {
		res := d.Result
		if res == "" {
			res = "无结果"
		}
		return &Part{Outcome: "failed", Message: "连续签到领取失败（" + res + "）"}
	}
	allReplayed := len(d.Items) > 0
	for _, it := range d.Items {
		if !it.Replayed {
			allReplayed = false
			break
		}
	}
	if allReplayed {
		return &Part{Outcome: "done", Credit: intOf(d.ClaimedAmount), Streak: streak}
	}
	return &Part{Outcome: "claimed", Credit: intOf(d.ClaimedAmount), Streak: streak,
		Message: fmt.Sprintf("连续签到 +%d", intOf(d.ClaimedAmount))}
}

func pick(a int, b *int) int {
	if a > 0 {
		return a
	}
	if b != nil {
		return *b
	}
	return 0
}

// LedgerEntry satu baris流水 dari ledgers_std.
// --- Step 5 (opsional): ledger ---

// Ledger mengembalikan total credit hari ini dari ledgers_std (asset_type=point,
// wallet_type=all). Dipakai sebagai bukti复核 bila perlu. 0 bila gagal/bentuk beda.
func (r *Runner) Ledger(ctx context.Context, token string) int {
	st, b, err := doReq(ctx, r.Cl, http.MethodGet, r.Cl.UserAPIBase+ledgerPath, bizHeaders(token), nil)
	if err != nil || st < 200 || st >= 300 {
		return 0
	}
	var env struct {
		Code int `json:"code"`
		Data struct {
			Entries []struct {
				WalletScope  string  `json:"wallet_scope"`
				MutationType string  `json:"mutation_type"`
				Amount       float64 `json:"amount"`
				WalletType   string  `json:"wallet_type"`
			} `json:"entries"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &env); err != nil || env.Code != 0 {
		return 0
	}
	total := 0
	for _, e := range env.Data.Entries {
		if strings.EqualFold(e.MutationType, "credit") {
			total += int(e.Amount)
		}
	}
	return total
}

// --- Orkestrasi: satu akun satu round ---

// RefreshFunc mengganti access token akun (dipanggil hanya bila 401/403).
type RefreshFunc func(ctx context.Context) (newAccess string, err error)

// Account adalah input minimal untuk Run.
type Account struct {
	ID          int64
	Name        string
	AccessToken string
	DeviceID    string
}

// Opts mengatur Run.
type Opts struct {
	Refresh  RefreshFunc
	DoLedger bool
	Retries  int // retry task/card bila failed (default 1)
}

var outcomeRank = map[string]int{"failed": 0, "claimed": 1, "done": 2, "ineligible": 3, "inactive": 4}

// merge menggabungkan dua Part dengan aturan magpie:
// outcome = paling buruk (failed > claimed > done > ineligible > inactive);
// credit = jumlah semua; streak = dari daily bila ada.
func merge(parts ...*Part) *Part {
	out := &Part{Outcome: "failed"}
	best := 99
	var msgs []string
	for _, p := range parts {
		if p == nil {
			continue
		}
		if r, ok := outcomeRank[p.Outcome]; ok && r < best {
			best = r
			out.Outcome = p.Outcome
		}
		if p.Credit > 0 && (p.Outcome == "claimed" || p.Outcome == "done" || p.Outcome == "failed") {
			out.Credit += p.Credit
		}
		if p.Streak > 0 && out.Streak == 0 {
			out.Streak = p.Streak
		}
		if p.Message != "" {
			msgs = append(msgs, p.Message)
		}
	}
	if len(msgs) > 0 {
		out.Message = strings.Join(msgs, " · ")
	}
	return out
}

// Run menjalankan seluruh urutan check-in untuk satu akun:
// refresh (bila perlu) -> user-info -> task-complete(daily_signin) -> checkin/card -> claim -> ledger opsional.
func (r *Runner) Run(ctx context.Context, acc Account, opts Opts) Result {
	res := Result{AccountID: acc.ID, AccountName: acc.Name}
	if strings.TrimSpace(acc.AccessToken) == "" {
		res.Outcome = "failed"
		res.Error = "token kosong"
		return res
	}
	retries := opts.Retries
	if retries <= 0 {
		retries = 1
	}

	token := acc.AccessToken
	// satu round penuh; bila task menolak login -> refresh sekali lalu ulang
	round := func(tok string) (*Part, *Part) {
		// 2. user-info wajib sebelum签到
		res.UserInfo = r.UserInfo(ctx, tok, acc.DeviceID)
		// 3. task-list -> task-complete (daily_signin)
		task := r.DailySignin(ctx, tok)
		// 4. checkin/card -> claim (2.6)
		card := r.CheckinCard(ctx, tok)
		return task, card
	}

	var taskPart, cardPart *Part
	for i := 0; i <= retries; i++ {
		taskPart, cardPart = round(token)
		// task melaporkan login expired -> coba refresh lalu ulang round.
		if taskPart != nil && taskPart.Outcome == "failed" &&
			strings.Contains(taskPart.Message, "login expired") && !res.Refreshed && opts.Refresh != nil {
			newTok, err := opts.Refresh(ctx)
			if err == nil && newTok != "" {
				token = newTok
				res.Refreshed = true
				continue
			}
		}
		// dua-duanya final (bukan failed) -> selesai
		if taskPart != nil && taskPart.Outcome != "failed" && cardPart != nil && cardPart.Outcome != "failed" {
			break
		}
		// salah satu masih failed -> retry bila sisa
	}

	res.Task = taskPart
	res.Card = cardPart
	m := merge(taskPart, cardPart)
	res.Outcome = m.Outcome
	res.Credit = m.Credit
	res.Streak = m.Streak
	res.Message = m.Message
	if !res.UserInfo {
		if res.Message != "" {
			res.Message += " · 活动奖励未触发（登录未上报）"
		} else {
			res.Message = "活动奖励未触发（登录未上报）"
		}
	}
	if opts.DoLedger {
		res.Balance = &Balance{After: r.Ledger(ctx, token)}
	}
	return res
}
