package db

import (
	"testing"
	"time"
)

// 迁移必须把历史 UTC 时间转成北京时间 +8，且只跑一次（第二次不会再 +8）。
func TestMigrateTimesToCSTOnce(t *testing.T) {
	Init(t.TempDir())
	defer Close()

	// 直接写入旧格式（UTC），跳过正常 API 的 NowDateTime
	if _, err := DB.Exec(`INSERT INTO accounts (name, created_at, last_used_at) VALUES ('x','2026-12-18T13:52:03Z','2026-12-18T15:28:47Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := DB.Exec(`INSERT INTO logs (account_id, model, created_at) VALUES (1,'m','2026-12-20 02:12:51')`); err != nil {
		t.Fatal(err)
	}
	if _, err := DB.Exec(`INSERT INTO checkin_log (account_id, date, task_id, created_at) VALUES (1,'2026-12-19','checkin_card','2026-12-19T16:06:09Z')`); err != nil {
		t.Fatal(err)
	}

	// 清掉 Init 时写入的迁移标记，重跑一次迁移
	if _, err := DB.Exec(`DELETE FROM config WHERE key = 'time_zone_cst'`); err != nil {
		t.Fatal(err)
	}
	if err := migrateTimesToCST(); err != nil {
		t.Fatal(err)
	}

	var acct, last string
	if err := DB.QueryRow(`SELECT created_at, last_used_at FROM accounts WHERE name='x'`).Scan(&acct, &last); err != nil {
		t.Fatal(err)
	}
	if acct != "2026-12-18 21:52:03" || last != "2026-12-18 23:28:47" {
		t.Fatalf("accounts = %q / %q", acct, last)
	}
	var logAt string
	if err := DB.QueryRow(`SELECT created_at FROM logs LIMIT 1`).Scan(&logAt); err != nil {
		t.Fatal(err)
	}
	if logAt != "2026-12-20 10:12:51" {
		t.Fatalf("logs = %q", logAt)
	}
	var clAt, clDate string
	if err := DB.QueryRow(`SELECT created_at, date FROM checkin_log LIMIT 1`).Scan(&clAt, &clDate); err != nil {
		t.Fatal(err)
	}
	if clAt != "2026-12-20 00:06:09" || clDate != "2026-12-20" {
		t.Fatalf("checkin_log = %q / %q", clAt, clDate)
	}

	// 第二次迁移：标记已写，不再 +8
	if err := migrateTimesToCST(); err != nil {
		t.Fatal(err)
	}
	var acct2 string
	_ = DB.QueryRow(`SELECT created_at FROM accounts WHERE name='x'`).Scan(&acct2)
	if acct2 != "2026-12-18 21:52:03" {
		t.Fatalf("重复迁移又加了一次 8 小时：%q", acct2)
	}
}

// 新写入的时间就是北京时间（与 CST 当前时间差在 5 秒内）。
func TestNowDateTimeIsCST(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	got, err := time.ParseInLocation("2006-01-02 15:04:05", NowDateTime(), cst)
	if err != nil {
		t.Fatalf("格式不对：%v", err)
	}
	want := time.Now().In(cst)
	if d := got.Sub(want); d < -5*time.Second || d > 5*time.Second {
		t.Fatalf("NowDateTime()=%v，与北京时间差 %v", got, d)
	}
	if NowDate() != want.Format("2006-01-02") {
		t.Fatalf("NowDate()=%q want %q", NowDate(), want.Format("2006-01-02"))
	}
}
