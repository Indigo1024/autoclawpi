package oauth

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// 端口探测应落到白名单第一个可用端口，navigate_uri 形态固定。
func TestNewFlowNavigateURI(t *testing.T) {
	f, err := NewFlow("https://example.test", "zai")
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	defer f.Cancel()

	if f.Port != CallbackPorts[0] && f.Port != CallbackPorts[1] && f.Port != CallbackPorts[2] && f.Port != CallbackPorts[3] {
		t.Fatalf("端口 %d 不在白名单内", f.Port)
	}
	want := "http://localhost:" + itoa(f.Port) + "/auth/callback-zai"
	if f.Navigate != want {
		t.Fatalf("navigate_uri = %q, want %q", f.Navigate, want)
	}
	if got := f.StatusValue(); got != "waiting_captcha" {
		t.Fatalf("初始状态 = %q", got)
	}
}

func TestCallbackPathByVendor(t *testing.T) {
	if CallbackPath("google") != "/auth/callback-google" {
		t.Fatalf("google 回调路径错误")
	}
	if CallbackPath("zai") != "/auth/callback-zai" {
		t.Fatalf("zai 回调路径错误")
	}
	if CallbackPath("whatever") != "/auth/callback-zai" {
		t.Fatalf("未知 vendor 应回退到 zai 路径")
	}
	if _, err := NewFlow("", "wechat"); err == nil {
		t.Fatalf("不支持的 vendor 应报错")
	}
}

// state 不匹配必须拒收；匹配则进入 exchanging。
func TestInjectCallbackStateCheck(t *testing.T) {
	f, err := NewFlow("", "zai")
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	defer f.Cancel()

	if err := f.InjectCallback("http://localhost:18432/auth/callback-zai?code=abc&state=zz"); err == nil {
		t.Fatalf("waiting_captcha 阶段应拒绝手动回调")
	}

	f.mu.Lock()
	f.status = "waiting_authorize"
	f.expectedSt = "st-1"
	f.mu.Unlock()

	if err := f.InjectCallback("http://localhost:18432/auth/callback-zai?code=abc&state=bad"); err == nil || !strings.Contains(err.Error(), "state") {
		t.Fatalf("state 不匹配应报错，got %v", err)
	}
	if f.StatusValue() != "waiting_authorize" {
		t.Fatalf("拒收后状态不应改变，got %q", f.StatusValue())
	}

	if err := f.InjectCallback("http://localhost:18432/auth/callback-zai?code=abc&state=st-1"); err != nil {
		t.Fatalf("合法回调应被接受：%v", err)
	}
	if f.StatusValue() != "exchanging" {
		t.Fatalf("接受后应进入 exchanging，got %q", f.StatusValue())
	}
}

// 用户粘贴的各种形态都要能解析出 code/state（完整 URL、无协议、只粘 query）。
func TestInjectCallbackPasteShapes(t *testing.T) {
	shapes := []string{
		"http://localhost:18432/auth/callback-zai?code=c1&state=st",
		"localhost:18432/auth/callback-zai?code=c1&state=st",
		"/auth/callback-zai?code=c1&state=st",
		"code=c1&state=st",
		"code=c1\n&state=st",
	}
	for _, shape := range shapes {
		f, err := NewFlow("", "zai")
		if err != nil {
			t.Fatalf("NewFlow: %v", err)
		}
		f.mu.Lock()
		f.status = "waiting_authorize"
		f.expectedSt = "st"
		f.mu.Unlock()
		if err := f.InjectCallback(shape); err != nil {
			t.Errorf("形态 %q 应被接受：%v", shape, err)
		} else if f.StatusValue() != "exchanging" {
			t.Errorf("形态 %q 应进入 exchanging，got %q", shape, f.StatusValue())
		}
		f.Cancel()
	}
}

// 回调缺 code 或带 error 都要给出中文原因。
func TestInjectCallbackErrorParam(t *testing.T) {
	f, err := NewFlow("", "google")
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	defer f.Cancel()
	f.mu.Lock()
	f.status = "waiting_authorize"
	f.expectedSt = "st"
	f.mu.Unlock()

	err = f.InjectCallback("http://localhost:18432/auth/callback-google?error=access_denied&error_description=user+cancelled")
	if err == nil || !strings.Contains(err.Error(), "没有 code") {
		t.Fatalf("缺 code 应报错，got %v", err)
	}
}

// 回调 HTTP 处理器：state 不对给 400，state 对给 200 并进入 exchanging。
func TestCallbackHandler(t *testing.T) {
	f, err := NewFlow("", "zai")
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	defer f.Cancel()
	f.mu.Lock()
	f.expectedSt = "good-state"
	f.mu.Unlock()

	rec := &responseRecorder{header: http.Header{}}
	req := &http.Request{URL: &url.URL{Path: "/auth/callback-zai", RawQuery: "code=c1&state=wrong"}}
	f.handleCallback(rec, req)
	if rec.status != http.StatusBadRequest {
		t.Fatalf("state 错误应回 400，got %d", rec.status)
	}
	if f.StatusValue() == "exchanging" {
		t.Fatalf("state 错误不应推进流程")
	}

	rec2 := &responseRecorder{header: http.Header{}}
	req2 := &http.Request{URL: &url.URL{Path: "/auth/callback-zai", RawQuery: "code=c2&state=good-state"}}
	f.handleCallback(rec2, req2)
	if rec2.status != http.StatusOK {
		t.Fatalf("合法回调应回 200，got %d", rec2.status)
	}
	if f.StatusValue() != "exchanging" {
		t.Fatalf("合法回调后应 exchanging，got %q", f.StatusValue())
	}

	rec3 := &responseRecorder{header: http.Header{}}
	req3 := &http.Request{URL: &url.URL{Path: "/other", RawQuery: "code=c3&state=good-state"}}
	f.handleCallback(rec3, req3)
	if rec3.status != http.StatusNotFound {
		t.Fatalf("错误路径应 404，got %d", rec3.status)
	}
}

// 解码滑块回执：兼容 verifyParam / captchaVerifyParam / receipt 三种字段。
func TestDecodeCaptchaBody(t *testing.T) {
	cases := []struct{ body, want string }{
		{`{"verifyParam":"{\"a\":1}"}`, `{"a":1}`},
		{`{"captchaVerifyParam":"raw-token"}`, `raw-token`},
		{`{"receipt":"r-1"}`, `r-1`},
		{`{"ali_captcha_verify_param":"acp"}`, `acp`},
		{`{"other":"x"}`, ``},
		{`not json`, ``},
	}
	for _, c := range cases {
		if got := DecodeCaptchaBody([]byte(c.body)); got != c.want {
			t.Errorf("DecodeCaptchaBody(%s) = %q, want %q", c.body, got, c.want)
		}
	}
}

// 上游错误码要翻译成可操作的中文。
func TestExplainOAuthErr(t *testing.T) {
	if got := explainOAuthErr(errString("oauth-url code=630014 msg=Verification failed")); !strings.Contains(got, "滑块") {
		t.Fatalf("630014 应提示滑块失败，got %q", got)
	}
	if got := explainOAuthErr(errString("oauth-url code=400001 msg=Request data error")); !strings.Contains(got, "400001") {
		t.Fatalf("400001 应保留码并提示，got %q", got)
	}
	if got := explainOAuthErr(errString("dial tcp: i/o timeout")); !strings.Contains(got, "timeout") {
		t.Fatalf("网络错误应原样透出，got %q", got)
	}
}

// Cancel 后状态为 cancelled，且端口释放（可再次 NewFlow 拿到同一端口）。
func TestCancelReleasesPort(t *testing.T) {
	f, err := NewFlow("", "zai")
	if err != nil {
		t.Fatalf("NewFlow: %v", err)
	}
	f.Cancel()
	if f.StatusValue() != "cancelled" {
		t.Fatalf("取消后状态 = %q", f.StatusValue())
	}
	f2, err := NewFlow("", "zai")
	if err != nil {
		t.Fatalf("取消后端口应可复用：%v", err)
	}
	defer f2.Cancel()
}

type responseRecorder struct {
	header http.Header
	status int
}

func (r *responseRecorder) Header() http.Header { return r.header }
func (r *responseRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return len(b), nil
}
func (r *responseRecorder) WriteHeader(code int) { r.status = code }

type errString string

func (e errString) Error() string { return string(e) }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
