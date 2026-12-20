package db

import (
	"time"
)

// cstZone 北京时间（UTC+8）。不依赖系统 tzdata，容器里没有 Asia/Shanghai 也能用。
var cstZone = time.FixedZone("CST", 8*3600)

// NowCST 返回北京时间当前时间。
func NowCST() time.Time {
	return time.Now().In(cstZone)
}

// NowDateTime 返回北京时间 "YYYY-MM-DD HH:MM:SS"，与面板上的展示格式一致。
// 所有写入数据库的时间字段（logs.created_at、api_keys.last_used_at 等）
// 都走这个格式，便于字符串排序与显示。
func NowDateTime() string {
	return NowCST().Format("2006-01-02 15:04:05")
}

// NowDate 返回北京时间日期 "YYYY-MM-DD"，用于签到日期分组。
func NowDate() string {
	return NowCST().Format("2006-01-02")
}

// FormatCST 把库里存的 UTC 时间字符串转成北京时间 "YYYY-MM-DD HH:MM:SS"。
// 兼容两种历史格式：
//   - RFC3339（accounts.created_at / checkin_log.created_at 旧数据，带 Z）
//   - "YYYY-MM-DD HH:MM:SS"（logs.created_at 旧数据，SQLite datetime('now') 写的 UTC 且无时区后缀）
//
// 已经是北京时间的新数据（无 Z 后缀但由 NowDateTime 写入）会被再次 +8 —— 所以只在迁移时用。
func cstFromUTC(s string) (string, bool) {
	if s == "" {
		return s, false
	}
	// RFC3339：带 Z 或 +00:00
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05Z07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.In(cstZone).Format("2006-01-02 15:04:05"), true
		}
	}
	// "YYYY-MM-DD HH:MM:SS"：旧 logs.created_at 是 UTC 但没带后缀
	if len(s) == 19 {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.UTC); err == nil {
			return t.In(cstZone).Format("2006-01-02 15:04:05"), true
		}
	}
	return s, false
}

// migrateTimesToCST 一次性把历史 UTC 时间字段转成北京时间。
// 用一个 config 标记只跑一次，避免对已迁移的北京时间重复 +8。
func migrateTimesToCST() error {
	const marker = "time_zone_cst"
	if v, _ := GetConfig(marker); v == "1" {
		return nil
	}
	// logs.created_at：旧数据是 datetime('now')（UTC 无边缀）
	rows, err := DB.Query(`SELECT id, created_at FROM logs`)
	if err != nil {
		return err
	}
	type pair struct {
		id int64
		at string
	}
	var logFix []pair
	for rows.Next() {
		var id int64
		var at string
		if err := rows.Scan(&id, &at); err != nil {
			rows.Close()
			return err
		}
		if v, ok := cstFromUTC(at); ok && v != at {
			logFix = append(logFix, pair{id, v})
		}
	}
	rows.Close()
	for _, p := range logFix {
		if _, err := DB.Exec(`UPDATE logs SET created_at = ? WHERE id = ?`, p.at, p.id); err != nil {
			return err
		}
	}

	// accounts.created_at / checkin_log.created_at：旧数据 RFC3339（Z）
	acctRows, err := DB.Query(`SELECT id, created_at FROM accounts`)
	if err != nil {
		return err
	}
	var acctFix []pair
	for acctRows.Next() {
		var id int64
		var at string
		if err := acctRows.Scan(&id, &at); err != nil {
			acctRows.Close()
			return err
		}
		if v, ok := cstFromUTC(at); ok && v != at {
			acctFix = append(acctFix, pair{id, v})
		}
	}
	acctRows.Close()
	for _, p := range acctFix {
		if _, err := DB.Exec(`UPDATE accounts SET created_at = ? WHERE id = ?`, p.at, p.id); err != nil {
			return err
		}
	}

	// accounts.last_used_at：可能为空
	lastRows, err := DB.Query(`SELECT id, last_used_at FROM accounts WHERE last_used_at != ''`)
	if err != nil {
		return err
	}
	var lastFix []pair
	for lastRows.Next() {
		var id int64
		var at string
		if err := lastRows.Scan(&id, &at); err != nil {
			lastRows.Close()
			return err
		}
		if v, ok := cstFromUTC(at); ok && v != at {
			lastFix = append(lastFix, pair{id, v})
		}
	}
	lastRows.Close()
	for _, p := range lastFix {
		if _, err := DB.Exec(`UPDATE accounts SET last_used_at = ? WHERE id = ?`, p.at, p.id); err != nil {
			return err
		}
	}

	// checkin_log.created_at：旧数据 RFC3339
	clRows, err := DB.Query(`SELECT id, created_at FROM checkin_log`)
	if err != nil {
		return err
	}
	var clFix []pair
	for clRows.Next() {
		var id int64
		var at string
		if err := clRows.Scan(&id, &at); err != nil {
			clRows.Close()
			return err
		}
		if v, ok := cstFromUTC(at); ok && v != at {
			clFix = append(clFix, pair{id, v})
		}
	}
	clRows.Close()
	for _, p := range clFix {
		if _, err := DB.Exec(`UPDATE checkin_log SET created_at = ? WHERE id = ?`, p.at, p.id); err != nil {
			return err
		}
	}

	// checkin_log.date 旧数据是 UTC 日期，可能比北京时间早一天；按 created_at
	// （已转成北京时间）重新推导日期。
	if _, err := DB.Exec(`UPDATE checkin_log SET date = substr(created_at, 1, 10)`); err != nil {
		return err
	}

	return SetConfig(marker, "1")
}
