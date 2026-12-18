package db

import (
	"testing"

	"github.com/hirotomasato/autoclawpi/internal/checkin"
)

func TestRecordCheckinResultNoDoubleCredit(t *testing.T) {
	Init(t.TempDir())
	defer Close()
	id, err := AddAccount("a", "tok", "rt", "zai", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	// claimed 才加分
	RecordCheckinResult(id, "", checkin.Result{
		Outcome: "claimed", Credit: 200,
		Card: &checkin.Part{Outcome: "claimed", Credit: 200},
	})
	if a, _ := GetAccount(id); a.Points != 200 {
		t.Fatalf("points=%d want 200", a.Points)
	}
	// 同一天再跑，卡片已是 done（已领过），不能再加
	RecordCheckinResult(id, "", checkin.Result{
		Outcome: "done", Credit: 200,
		Card: &checkin.Part{Outcome: "done", Credit: 200},
	})
	if a, _ := GetAccount(id); a.Points != 200 {
		t.Fatalf("points=%d want 200 (done 不应重复加分)", a.Points)
	}
}

func TestRecordCheckinResultDoneNoDuplicateRows(t *testing.T) {
	Init(t.TempDir())
	defer Close()
	id, _ := AddAccount("b", "tok", "rt", "zai", "", "", "")
	card := &checkin.Part{Outcome: "done", Credit: 200}
	RecordCheckinResult(id, "", checkin.Result{Outcome: "done", Credit: 200, Card: card})
	RecordCheckinResult(id, "", checkin.Result{Outcome: "done", Credit: 200, Card: card})
	RecordCheckinResult(id, "", checkin.Result{Outcome: "done", Credit: 200, Card: card})
	logs, _ := ListCheckinLog(id, 10)
	if len(logs) != 1 {
		t.Fatalf("logs=%d want 1 (done 重复不应新增行)", len(logs))
	}
	if a, _ := GetAccount(id); a.Points != 0 {
		t.Fatalf("points=%d want 0", a.Points)
	}
}
