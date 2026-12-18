package db

import (
	"time"

	"github.com/hirotomasato/autoclawpi/internal/checkin"
)

// RecordCheckinResult mencatat hasil check-in (dua set: daily_signin & checkin_card)
// ke checkin_log dan menambah poin akun bila ada credit.
// Aturan penting: hasil failed tidak boleh menimpa sukses hari yang sama.
// Poin hanya ditambah saat benar-benar claimed (bukan done/already): done 表示
// 之前已经领过，再叠加会重复计分（2026-12-18 实测库余额比上游多 200）。
func RecordCheckinResult(accountID int64, deviceID string, res checkin.Result) {
	date := time.Now().UTC().Format("2006-01-02")
	if res.Task != nil && res.Task.Outcome != "inactive" {
		recordPart(accountID, date, "daily_signin", deviceID, res.Task)
	}
	if res.Card != nil {
		recordPart(accountID, date, "checkin_card", deviceID, res.Card)
	}
	if res.Outcome == "claimed" && res.Credit > 0 {
		if a, err := GetAccount(accountID); err == nil && a != nil {
			_ = UpdatePoints(accountID, a.Points+res.Credit)
		}
	}
}

func recordPart(accountID int64, date, taskID, deviceID string, p *checkin.Part) {
	if p == nil {
		return
	}
	if existing, _ := GetCheckinLog(accountID, date, taskID); existing != nil {
		if existing.Status == "success" || existing.Status == "already" {
			// 当天已有成功记录：claimed 可以追加一条新的成功；done 只是重复确认，
			// 不再新增一行（否则反复点签到日志会堆重复行）；其余失败/无活动忽略。
			if p.Outcome != "claimed" {
				return
			}
		}
	}
	switch p.Outcome {
	case "claimed":
		_ = AddCheckinLog(accountID, date, taskID, p.Credit, "success", deviceID)
	case "done":
		_ = AddCheckinLog(accountID, date, taskID, p.Credit, "already", deviceID)
	case "failed":
		_ = AddCheckinLog(accountID, date, taskID, 0, "failed: "+p.Message, deviceID)
	case "inactive", "ineligible":
		_ = AddCheckinLog(accountID, date, taskID, 0, p.Outcome, deviceID)
	}
}
