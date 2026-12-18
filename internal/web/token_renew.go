package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/hirotomasato/autoclawpi/internal/db"
)

// 账号续期：access token 有效期只有约 1 天，到期后接口就会报登录过期，
// 只能重新登录。这里每 tokenRenewTick 检查一次所有启用账号，凡是
// access token 距过期不足 tokenRenewBefore（或没有 exp）且还有 refresh token
// 的，就主动用 refresh token 换一对新 token 写回库。
// 这样只要 refresh token 还活着（实际约 30 天），账号就一直保持在线，不用重新登录。
const (
	tokenRenewTick   = 20 * time.Minute
	tokenRenewBefore = 6 * time.Hour
)

var tokenRenewLock sync.Mutex

// tokenExp 从 JWT 里解析 exp（unix 秒）；解析不出返回 0。
func tokenExp(token string) int64 {
	t := strings.TrimSpace(token)
	t = strings.TrimPrefix(t, "Bearer ")
	if t == "" {
		return 0
	}
	parts := strings.Split(t, ".")
	if len(parts) < 2 {
		return 0
	}
	payload := parts[1]
	for len(payload)%4 != 0 {
		payload += "="
	}
	b, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		// 有的 JWT 用 URL 安全 base64，去掉 padding 再试
		payload = strings.TrimRight(payload, "=")
		b, err = base64.RawURLEncoding.DecodeString(payload)
		if err != nil {
			return 0
		}
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return 0
	}
	if f, ok := m["exp"].(float64); ok {
		return int64(f)
	}
	return 0
}

// autoRenewLoop 后台循环：定时检查并续期快到期的账号。
func (s *Server) autoRenewLoop(ctx context.Context) {
	t := time.NewTicker(tokenRenewTick)
	defer t.Stop()
	// 启动后先等一小会儿，避开启动风暴
	select {
	case <-ctx.Done():
		return
	case <-time.After(20 * time.Second):
	}
	for {
		s.renewExpiringTokens(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// renewExpiringTokens 检查所有启用账号，对即将过期的主动续期。
// 返回成功续期的账号数。
func (s *Server) renewExpiringTokens(ctx context.Context) int {
	tokenRenewLock.Lock()
	defer tokenRenewLock.Unlock()

	accounts, err := db.ListAccounts()
	if err != nil {
		return 0
	}
	now := time.Now().Unix()
	renewed := 0
	for _, a := range accounts {
		if !a.Active {
			continue
		}
		if a.RefreshToken == "" {
			continue
		}
		exp := tokenExp(a.AccessToken)
		// 有 exp 且还早，不用动；没有 exp 也尝试续一次（无法判断就先保命）
		if exp > 0 && exp-now > int64(tokenRenewBefore/time.Second) {
			continue
		}
		acct := a
		if err := s.refreshTokenAPI(&acct); err != nil {
			log.Printf("[token-renew] #%d %s 续期失败：%v", a.ID, a.Name, err)
			continue
		}
		if err := db.UpdateAccount(&acct); err != nil {
			log.Printf("[token-renew] #%d %s 写回失败：%v", a.ID, a.Name, err)
			continue
		}
		renewed++
		log.Printf("[token-renew] #%d %s 已续期，新到期 %s", a.ID, a.Name,
			time.Unix(tokenExp(acct.AccessToken), 0).Format("01-02 15:04"))
	}
	return renewed
}
