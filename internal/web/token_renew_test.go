package web

import (
	"encoding/base64"
	"fmt"
	"testing"
	"time"
)

func jwtWithExp(exp int64) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d,"device_id":"abc"}`, exp)))
	return "eyJhbGciOiJIUzI1NiJ9." + payload + ".sig"
}

func TestTokenExp(t *testing.T) {
	now := time.Now().Unix()
	exp := now + 3600
	if got := tokenExp(jwtWithExp(exp)); got != exp {
		t.Fatalf("tokenExp = %d, want %d", got, exp)
	}
	if got := tokenExp("Bearer " + jwtWithExp(exp)); got != exp {
		t.Fatalf("Bearer prefix: got %d, want %d", got, exp)
	}
	if got := tokenExp("not-a-jwt"); got != 0 {
		t.Fatalf("garbage: got %d, want 0", got)
	}
	if got := tokenExp(""); got != 0 {
		t.Fatalf("empty: got %d, want 0", got)
	}
}

func TestTokenNeedsRenew(t *testing.T) {
	now := time.Now().Unix()
	// exp 还在 6 小时之外 → 不续期
	far := now + int64(tokenRenewBefore/time.Second) + 3600
	if tokenExp(jwtWithExp(far))-now <= int64(tokenRenewBefore/time.Second) {
		t.Fatalf("far token should not need renew")
	}
	// 快过期 → 需要续期
	near := now + 600
	if tokenExp(jwtWithExp(near))-now > int64(tokenRenewBefore/time.Second) {
		t.Fatalf("near token should need renew")
	}
}
