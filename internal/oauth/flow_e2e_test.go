package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hirotomasato/autoclawpi/internal/client"
)

// fakeUpstream 模拟 AutoClaw 国际版 userapi 的两个 OAuth 端点。
func fakeUpstream(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	loginCalls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/userapi/overseasv1/zai-oauth-url", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["navigate_uri"] == nil || body["navigate_uri"] == "" {
			t.Errorf("oauth-url 缺 navigate_uri")
		}
		if _, ok := body["ali_captcha_verify_param"]; !ok {
			t.Errorf("oauth-url 应带上滑块回执")
		}
		json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"oauth_url": "https://accounts.example.test/authorize?state=st-fixed",
				"state":     "st-fixed",
			},
		})
	})
	mux.HandleFunc("/userapi/overseasv1/zai-oauth-login", func(w http.ResponseWriter, r *http.Request) {
		loginCalls++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["code"] != "the-code" || body["state"] != "st-fixed" {
			json.NewEncoder(w).Encode(map[string]any{"code": 400002, "msg": "bad code"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"access_token":  "Bearer at-1",
				"refresh_token": "Bearer rt-1",
				"user_id":       "u-9",
				"user_name":     "张三",
			},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &loginCalls
}

// 完整链路：提交滑块 → 浏览器回调 → 换 token → 入库标记。
func TestFullFlowWithFakeUpstream(t *testing.T) {
	up, loginCalls := fakeUpstream(t)
	cl := client.New("https://inference.example.test", up.URL)

	f, err := NewFlow("https://panel.example.test", "zai")
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	defer f.Cancel()

	authURL, err := f.SubmitCaptcha(context.Background(), cl, `{"session":"ok"}`)
	if err != nil {
		t.Fatalf("SubmitCaptcha: %v", err)
	}
	if !strings.HasPrefix(authURL, "https://accounts.example.test/authorize") {
		t.Fatalf("授权页地址不对：%s", authURL)
	}
	if st := f.StatusValue(); st != "waiting_authorize" {
		t.Fatalf("提交滑块后状态应为 waiting_authorize，got %q", st)
	}

	// 模拟浏览器被 302 回本地回调
	done := make(chan *Result, 1)
	errc := make(chan error, 1)
	go func() {
		res, err := f.Wait(context.Background(), cl)
		if err != nil {
			errc <- err
			return
		}
		done <- res
	}()

	cbURL := fmt.Sprintf("http://127.0.0.1:%d/auth/callback-zai?code=the-code&state=st-fixed", f.Port)
	resp, err := http.Get(cbURL)
	if err != nil {
		t.Fatalf("回调请求失败：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("回调应 200，got %d", resp.StatusCode)
	}

	select {
	case res := <-done:
		if res.AccessToken != "Bearer at-1" || res.RefreshToken != "Bearer rt-1" {
			t.Fatalf("token 不对：%+v", res)
		}
		if res.UserID != "u-9" || res.UserName != "张三" {
			t.Fatalf("用户信息不对：%+v", res)
		}
		if res.DeviceID == "" {
			t.Fatalf("应生成 device_id")
		}
	case err := <-errc:
		t.Fatalf("Wait 失败：%v", err)
	case <-time.After(5 * time.Second):
		t.Fatalf("等待回调超时")
	}
	if *loginCalls != 1 {
		t.Fatalf("oauth-login 应只调一次，实际 %d", *loginCalls)
	}

	// 换到 token 后、入库前状态仍是 exchanging，面板不会提前报成功
	if st := f.StatusValue(); st != "exchanging" {
		t.Fatalf("入库前状态应为 exchanging，got %q", st)
	}
	f.MarkSaved(42, 12345)
	if st := f.StatusValue(); st != "success" {
		t.Fatalf("MarkSaved 后应为 success，got %q", st)
	}
	st := f.Status()
	if st["saved_account_id"] != int64(42) || st["points"] != 12345 {
		t.Fatalf("状态里应带入库结果：%v", st)
	}
}

// 滑块回执被上游拒绝（630014）→ 流程 failed 且错误可读，端口释放后可重试。
func TestCaptchaRejectedByUpstream(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/userapi/overseasv1/zai-oauth-url", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"code": 630014, "msg": "Verification failed"})
	})
	up := httptest.NewServer(mux)
	defer up.Close()
	cl := client.New("", up.URL)

	f, err := NewFlow("", "zai")
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	defer f.Cancel()

	_, err = f.SubmitCaptcha(context.Background(), cl, "bad")
	if err == nil || !strings.Contains(err.Error(), "滑块") {
		t.Fatalf("应返回滑块失败提示，got %v", err)
	}
	if f.StatusValue() != "failed" {
		t.Fatalf("状态应为 failed，got %q", f.StatusValue())
	}
	// 允许同一流程里重新验证：状态回到 waiting_captcha 并重新占住端口
	if _, err := f.SubmitCaptcha(context.Background(), cl, "bad2"); err == nil {
		t.Fatalf("再次提交仍应失败")
	}
	if f.StatusValue() != "failed" {
		t.Fatalf("重试失败后仍应为 failed，got %q", f.StatusValue())
	}
}

// 上游返回 400002（code 过期/state 不匹配）要给出重新登录的提示。
func TestExchangeErrorHint(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/userapi/overseasv1/zai-oauth-url", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"oauth_url": "https://accounts.example.test/a?state=st", "state": "st",
		}})
	})
	mux.HandleFunc("/userapi/overseasv1/zai-oauth-login", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"code": 400002, "msg": "code invalid"})
	})
	up := httptest.NewServer(mux)
	defer up.Close()
	cl := client.New("", up.URL)

	f, err := NewFlow("", "zai")
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	defer f.Cancel()
	if _, err := f.SubmitCaptcha(context.Background(), cl, "x"); err != nil {
		t.Fatalf("SubmitCaptcha: %v", err)
	}
	if err := f.InjectCallback("http://localhost/auth/callback-zai?code=c&state=st"); err != nil {
		t.Fatalf("InjectCallback: %v", err)
	}
	_, err = f.Wait(context.Background(), cl)
	if err == nil || !strings.Contains(err.Error(), "重新发起登录") {
		t.Fatalf("400002 应提示重新发起登录，got %v", err)
	}
	if f.StatusValue() != "failed" {
		t.Fatalf("状态应为 failed，got %q", f.StatusValue())
	}
}

// 回归：滑块第一次被拒（630014）后，同一流程里重新验证成功并收到回调时，
// Wait 必须能继续跑完换 token（之前 Wait 失败后 runOAuthFlow 退出、exchanging 标记不复位，
// 面板会卡在「等待回调中」）。
func TestRetryAfterCaptchaRejected(t *testing.T) {
	n := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/userapi/overseasv1/zai-oauth-url", func(w http.ResponseWriter, r *http.Request) {
		n++
		if n == 1 {
			json.NewEncoder(w).Encode(map[string]any{"code": 630014, "msg": "审核失败"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"oauth_url": "https://accounts.example.test/a?state=st-retry", "state": "st-retry",
		}})
	})
	mux.HandleFunc("/userapi/overseasv1/zai-oauth-login", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"access_token": "Bearer at-r", "refresh_token": "Bearer rt-r", "user_id": "u-r", "user_name": "重试成功",
		}})
	})
	up := httptest.NewServer(mux)
	defer up.Close()
	cl := client.New("", up.URL)

	f, err := NewFlow("", "zai")
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	defer f.Cancel()
	if _, err := f.SubmitCaptcha(context.Background(), cl, "bad"); err == nil {
		t.Fatalf("第一次应被拒")
	}
	if f.StatusValue() != "failed" {
		t.Fatalf("应进入 failed，got %q", f.StatusValue())
	}

	// 同一流程里重新验证
	if _, err := f.SubmitCaptcha(context.Background(), cl, "good"); err != nil {
		t.Fatalf("重试验证应成功：%v", err)
	}
	if f.StatusValue() != "waiting_authorize" {
		t.Fatalf("重试后应为 waiting_authorize，got %q", f.StatusValue())
	}

	done := make(chan *Result, 1)
	errc := make(chan error, 1)
	go func() {
		res, err := f.Wait(context.Background(), cl)
		if err != nil {
			errc <- err
			return
		}
		done <- res
	}()
	if err := f.InjectCallback("http://localhost/auth/callback-zai?code=c&state=st-retry"); err != nil {
		t.Fatalf("InjectCallback: %v", err)
	}
	select {
	case res := <-done:
		if res.UserName != "重试成功" {
			t.Fatalf("res=%+v", res)
		}
	case err := <-errc:
		t.Fatalf("Wait 失败：%v", err)
	case <-time.After(5 * time.Second):
		t.Fatalf("重试后卡住，没换到 token")
	}
}
