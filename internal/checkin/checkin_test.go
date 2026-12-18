package checkin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hirotomasato/autoclawpi/internal/client"
)

type upstream struct {
	mu       sync.Mutex
	order    []string
	ua       map[string]string
	taskDone bool
	cardDone bool
	claimID  string
	authFail int // berapa kali task-list mengembalikan 401 sebelum sukses
}

func (u *upstream) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/userapi/v1/user-info", func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.order = append(u.order, "user-info")
		u.ua["user-info"] = r.Header.Get("X-Channel") + "|" + r.Header.Get("X-Version") + "|" + r.Header.Get("X-Tm")
		u.mu.Unlock()
		w.Write([]byte(`{"code":0,"data":{"daily_check_in_completed_on_request":false}}`))
	})
	mux.HandleFunc("/autoclaw-proxy/proxy/autoclaw-task-list", func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.order = append(u.order, "task-list")
		u.ua["task-list"] = r.Header.Get("X-Channel") + "|" + r.Header.Get("Authorization")
		fail := u.authFail > 0
		if fail {
			u.authFail--
		}
		u.mu.Unlock()
		if fail {
			w.WriteHeader(401)
			w.Write([]byte(`{"code":401000,"message":"unauthorized"}`))
			return
		}
		st := "pending"
		if u.taskDone {
			st = "completed"
		}
		w.Write([]byte(`{"code":0,"data":[{"task_id":"daily_signin","status":"` + st + `","reward_points":400}]}`))
	})
	mux.HandleFunc("/autoclaw-proxy/proxy/autoclaw-task-complete", func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.order = append(u.order, "task-complete")
		u.ua["task-complete"] = r.Header.Get("X-Channel")
		u.taskDone = true
		u.mu.Unlock()
		w.Write([]byte(`{"code":0,"data":{"success":true,"already_completed":false,"reward_points":400,"continuous_days":3}}`))
	})
	mux.HandleFunc("/asset-operation/api/v1/checkin/card", func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.order = append(u.order, "card")
		u.ua["card"] = r.Header.Get("X-Channel") + "|" + r.Header.Get("X-Version") + "|" + r.Header.Get("X-Request-ID")
		done := u.cardDone
		u.mu.Unlock()
		status := "unclaimed"
		if done {
			status = "claimed"
		}
		w.Write([]byte(`{"code":0,"data":{"biz_date":"2026-12-14","card_visible":true,"claim_status":"` + status + `","claimed_amount":0,"daily":{"streak":{"current_streak_days":3}}}}`))
	})
	mux.HandleFunc("/asset-operation/api/v1/checkin/claim", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ClientRequestID string `json:"client_request_id"`
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		u.mu.Lock()
		u.order = append(u.order, "claim")
		u.claimID = body.ClientRequestID
		u.cardDone = true
		u.ua["claim"] = r.Header.Get("X-Channel") + "|" + r.Header.Get("Authorization")
		u.mu.Unlock()
		w.Write([]byte(`{"code":0,"data":{"result":"success","claimed_amount":200,"streak":{"current_streak_days":4},"items":[{"replayed":false}]}}`))
	})
	mux.HandleFunc("/agent-assetmgr/api/v1/ledgers_std", func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.order = append(u.order, "ledger")
		u.mu.Unlock()
		w.Write([]byte(`{"code":0,"data":{"entries":[{"wallet_scope":"point","mutation_type":"credit","amount":400},{"wallet_scope":"campaign","mutation_type":"credit","amount":200}]}}`))
	})
	return mux
}

func newRunner(t *testing.T, u *upstream) *Runner {
	t.Helper()
	srv := httptest.NewServer(u.handler())
	t.Cleanup(srv.Close)
	cl := client.New(srv.URL+"/autoclaw-proxy/proxy/autoclaw", srv.URL)
	cl.HTTP = srv.Client()
	return New(cl)
}

func TestRunSequenceAndResults(t *testing.T) {
	u := &upstream{ua: map[string]string{}}
	r := newRunner(t, u)
	acc := Account{ID: 1, Name: "a", AccessToken: "Bearer tok", DeviceID: "dev1"}
	res := r.Run(context.Background(), acc, Opts{DoLedger: true})
	if res.Outcome != "claimed" {
		t.Fatalf("outcome=%s msg=%s", res.Outcome, res.Message)
	}
	if res.Credit != 600 {
		t.Fatalf("credit=%d want 600", res.Credit)
	}
	if res.Task == nil || res.Task.Outcome != "claimed" || res.Card == nil || res.Card.Outcome != "claimed" {
		t.Fatalf("task=%+v card=%+v", res.Task, res.Card)
	}
	if res.Balance == nil || res.Balance.After != 600 {
		t.Fatalf("ledger balance=%+v", res.Balance)
	}
	// urutan: user-info -> card -> task-list -> task-complete -> claim -> ledger
	want := []string{"user-info", "task-list", "task-complete", "card", "claim", "ledger"}
	if strings.Join(u.order, ",") != strings.Join(want, ",") {
		t.Fatalf("order=%v want %v", u.order, want)
	}
	if u.ua["user-info"] != "AutoClaw20|2.2.0|win-x64" {
		t.Fatalf("user-info headers=%s", u.ua["user-info"])
	}
	if !strings.HasPrefix(u.ua["card"], "official|2.6.1|") {
		t.Fatalf("card headers=%s", u.ua["card"])
	}
	if !strings.HasPrefix(u.ua["claim"], "official|Bearer tok") {
		t.Fatalf("claim headers=%s", u.ua["claim"])
	}
	if u.claimID == "" || len(u.claimID) != 36 {
		t.Fatalf("client_request_id should be uuid, got %q", u.claimID)
	}
	if u.ua["task-list"] != "AutoClaw4|Bearer tok" {
		t.Fatalf("task-list headers=%s", u.ua["task-list"])
	}
}

func TestRunAlreadyDoneIsSuccess(t *testing.T) {
	u := &upstream{ua: map[string]string{}, taskDone: true, cardDone: true}
	r := newRunner(t, u)
	res := r.Run(context.Background(), Account{ID: 2, AccessToken: "t"}, Opts{})
	if res.Outcome != "done" {
		t.Fatalf("outcome=%s want done, msg=%s", res.Outcome, res.Message)
	}
	if res.Task.Outcome != "done" || res.Card.Outcome != "done" {
		t.Fatalf("task=%+v card=%+v", res.Task, res.Card)
	}
}

func TestRunRefreshOn401(t *testing.T) {
	u := &upstream{ua: map[string]string{}, authFail: 1}
	r := newRunner(t, u)
	refreshed := false
	res := r.Run(context.Background(), Account{ID: 3, AccessToken: "old"}, Opts{
		Refresh: func(ctx context.Context) (string, error) {
			refreshed = true
			return "newtok", nil
		},
	})
	if !refreshed || !res.Refreshed {
		t.Fatalf("refresh not called: %v %v", refreshed, res.Refreshed)
	}
	if res.Outcome != "claimed" {
		t.Fatalf("outcome=%s msg=%s", res.Outcome, res.Message)
	}
}

func TestCardInactiveWhenHidden(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/asset-operation/api/v1/checkin/card":
			w.Write([]byte(`{"code":0,"data":{"biz_date":"2026-12-14","card_visible":false}}`))
		case "/userapi/v1/user-info":
			w.Write([]byte(`{"code":0}`))
		case "/autoclaw-proxy/proxy/autoclaw-task-list":
			w.Write([]byte(`{"code":0,"data":[{"task_id":"daily_signin","status":"completed","reward_points":400}]}`))
		}
	}))
	defer srv.Close()
	cl := client.New(srv.URL+"/autoclaw-proxy/proxy/autoclaw", srv.URL)
	cl.HTTP = srv.Client()
	res := New(cl).Run(context.Background(), Account{ID: 4, AccessToken: "t"}, Opts{})
	if res.Card.Outcome != "inactive" {
		t.Fatalf("card=%+v", res.Card)
	}
	if res.Task.Outcome != "done" {
		t.Fatalf("task=%+v", res.Task)
	}
	if res.Outcome != "done" {
		t.Fatalf("merged=%s want done", res.Outcome)
	}
}

// task-complete 返回 404（2026-12-18 起上游下线）时，每日签到记 inactive，
// 由连续签到卡片决定当天结果，不能把整次签到判成 failed。
func TestTaskComplete404FallsBackToCard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/userapi/v1/user-info":
			w.Write([]byte(`{"code":0}`))
		case "/autoclaw-proxy/proxy/autoclaw-task-list":
			w.Write([]byte(`{"code":0,"data":[{"task_id":"daily_signin","status":"incomplete","reward_points":400}]}`))
		case "/autoclaw-proxy/proxy/autoclaw-task-complete":
			http.NotFound(w, r)
		case "/asset-operation/api/v1/checkin/card":
			w.Write([]byte(`{"code":0,"data":{"biz_date":"2026-12-18","card_visible":true,"claim_status":"claimed","claimed_amount":200,"daily":{"streak":{"current_streak_days":4}}}}`))
		}
	}))
	defer srv.Close()
	cl := client.New(srv.URL+"/autoclaw-proxy/proxy/autoclaw", srv.URL)
	cl.HTTP = srv.Client()
	res := New(cl).Run(context.Background(), Account{ID: 5, AccessToken: "t"}, Opts{})
	if res.Task == nil || res.Task.Outcome != "inactive" {
		t.Fatalf("task=%+v want inactive", res.Task)
	}
	if res.Card == nil || res.Card.Outcome != "done" || res.Card.Credit != 200 {
		t.Fatalf("card=%+v want done credit 200", res.Card)
	}
	if res.Outcome != "done" || res.Credit != 200 {
		t.Fatalf("merged outcome=%s credit=%d want done/200", res.Outcome, res.Credit)
	}
}
