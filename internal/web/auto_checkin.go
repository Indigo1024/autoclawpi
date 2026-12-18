package web

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/hirotomasato/autoclawpi/internal/checkin"
	"github.com/hirotomasato/autoclawpi/internal/db"
)

// 自动签到：列表页签到页的开关存在 config 表 auto_checkin（"1"/"0"），
// 缺省为开（用户要求默认开启）。后台循环每 10 分钟检查一次，到点（北京时间
// 08:00 以后）对还没签过的启用账号跑一轮，同一天不重复触发。
const (
	cfgAutoCheckin      = "auto_checkin"
	autoCheckinHourCST  = 8 // 每天北京时间早上 8 点后开始跑第一轮
	autoCheckinTick     = 10 * time.Minute
	autoCheckinStateKey = "auto_checkin_last_run" // 最近一次自动执行的日期（UTC）
)

// AutoCheckinEnabled 返回自动签到开关（缺省 true）。
func AutoCheckinEnabled() bool {
	v, err := db.GetConfig(cfgAutoCheckin)
	if err != nil || v == "" {
		return true
	}
	return v == "1" || v == "true"
}

// SetAutoCheckin 保存开关。
func SetAutoCheckin(on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	return db.SetConfig(cfgAutoCheckin, v)
}

// autoCheckinLoop 后台线程：每分钟醒一次太密，用 10 分钟间隔。
// 到北京时间 08:00～当晚之间、且今天还没自动跑过，就执行一轮。
func (s *Server) autoCheckinLoop(ctx context.Context) {
	t := time.NewTicker(autoCheckinTick)
	defer t.Stop()
	// 启动后稍等再首查，避免重启风暴
	select {
	case <-ctx.Done():
		return
	case <-time.After(30 * time.Second):
	}
	for {
		s.maybeAutoCheckin(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// maybeAutoCheckin 判断是否该跑今天的自动签到，该跑就跑一轮。
func (s *Server) maybeAutoCheckin(ctx context.Context) {
	if !AutoCheckinEnabled() {
		return
	}
	now := time.Now().UTC()
	// 北京时间 = UTC+8
	cst := now.Add(8 * time.Hour)
	if cst.Hour() < autoCheckinHourCST {
		return
	}
	today := cst.Format("2006-01-02")
	if last, _ := db.GetConfig(autoCheckinStateKey); last == today {
		return
	}
	// 没有启用账号时不要占用今天的标记，等有账号了当天还能自动跑
	accounts, _ := db.ListAccounts()
	active := 0
	for _, a := range accounts {
		if a.Active {
			active++
		}
	}
	if active == 0 {
		return
	}
	// 先占位，避免并发重入
	if err := db.SetConfig(autoCheckinStateKey, today); err != nil {
		return
	}
	s.runCheckinAll(ctx, true)
}

// checkinMu 防止手动「一键签到」和自动签到同时跑。
var checkinMu sync.Mutex

// runCheckinAll 对全部启用账号跑一轮签到，返回结果；auto=true 时日志带上标记。
func (s *Server) runCheckinAll(ctx context.Context, auto bool) []checkin.Result {
	checkinMu.Lock()
	defer checkinMu.Unlock()
	accounts, _ := db.ListAccounts()
	runner := checkin.New(s.cl)
	results := make([]checkin.Result, 0, len(accounts))
	for _, a := range accounts {
		if !a.Active {
			continue
		}
		acc := checkin.Account{ID: a.ID, Name: a.Name, AccessToken: a.AccessToken, DeviceID: a.DeviceID}
		acct := a
		res := runner.Run(ctx, acc, checkin.Opts{
			DoLedger: false,
			Retries:  1,
			Refresh: func(c context.Context) (string, error) {
				if err := s.refreshTokenAPI(&acct); err != nil {
					return "", err
				}
				_ = db.UpdateAccount(&acct)
				return acct.AccessToken, nil
			},
		})
		results = append(results, res)
		db.RecordCheckinResult(a.ID, a.DeviceID, res)
	}
	if auto {
		var sb strings.Builder
		for _, r := range results {
			if sb.Len() > 0 {
				sb.WriteString(", ")
			}
			if r.Credit > 0 {
				fmt.Fprintf(&sb, "#%d %s +%d", r.AccountID, outcomeText(r.Outcome), r.Credit)
			} else {
				fmt.Fprintf(&sb, "#%d %s", r.AccountID, outcomeText(r.Outcome))
			}
		}
		log.Printf("[auto-checkin] 已执行一轮，账号数=%d：%s", len(results), sb.String())
	}
	return results
}

// autoCheckinLastRunText 返回上次自动签到日期（北京时间），没跑过给空串。
func autoCheckinLastRunText() string {
	v, _ := db.GetConfig(autoCheckinStateKey)
	return v
}
