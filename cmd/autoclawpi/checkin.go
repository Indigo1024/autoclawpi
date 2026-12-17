package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/hirotomasato/autoclawpi/internal/checkin"
	"github.com/hirotomasato/autoclawpi/internal/client"
	"github.com/hirotomasato/autoclawpi/internal/db"
	"github.com/hirotomasato/autoclawpi/internal/sign"
)

// cmdCheckin menjalankan alur check-in lengkap (magpie-style) untuk semua akun.
func cmdCheckin(args []string) error {
	fs := flag.NewFlagSet("checkin", flag.ExitOnError)
	accountID := fs.Int64("account", 0, "ID akun (0 = semua akun)")
	dryRun := fs.Bool("dry-run", false, "tampilkan rencana tanpa klaim")
	ledger := fs.Bool("ledger", true, "verifikasi ledger setelah check-in")
	fs.Parse(args)

	cfg, cl := loadAll()
	if !cfg.IsCheckinEnabled() {
		return fmt.Errorf("fitur check-in dinonaktifkan (checkin_enabled=false)")
	}
	accounts, err := db.ListAccounts()
	if err != nil {
		return err
	}
	if len(accounts) == 0 {
		return fmt.Errorf("tidak ada akun, login dulu")
	}

	runner := checkin.New(cl)
	anyClaimed := false

	for _, a := range accounts {
		if !a.Active {
			continue
		}
		if *accountID > 0 && a.ID != *accountID {
			continue
		}

		fmt.Printf("\n=== Akun #%d (%s) ===\n", a.ID, a.Name)
		if a.AccessToken == "" {
			fmt.Println("  SKIP: token kosong")
			continue
		}
		if *dryRun {
			fmt.Printf("  akan: user-info -> task-list/task-complete(daily_signin) -> checkin/card -> claim\n")
			continue
		}

		acc := checkin.Account{ID: a.ID, Name: a.Name, AccessToken: a.AccessToken, DeviceID: a.DeviceID}
		acct := a // salinan untuk closure refresh
		res := runner.Run(context.Background(), acc, checkin.Opts{
			DoLedger: *ledger,
			Retries:  1,
			Refresh:  func(ctx context.Context) (string, error) { return refreshAccountToken(cl, &acct) },
		})

		printPart("每日签到", res.Task)
		printPart("连续签到", res.Card)
		fmt.Printf("  -> outcome=%s credit=%d streak=%d\n", res.Outcome, res.Credit, res.Streak)
		if res.Message != "" {
			fmt.Printf("  note: %s\n", res.Message)
		}
		if res.Balance != nil {
			fmt.Printf("  ledger today credit: %d pts\n", res.Balance.After)
		}
		if res.Refreshed {
			fmt.Println("  token di-refresh karena 401/403")
		}

		// catat ke DB (tidak menimpa sukses hari ini)
		db.RecordCheckinResult(a.ID, a.DeviceID, res)
		if res.Outcome == "claimed" {
			anyClaimed = true
		}
	}

	if !anyClaimed && !*dryRun {
		fmt.Println("\n semua task udah di-claim hari ini / tidak ada yang baru")
	}
	return nil
}

func printPart(label string, p *checkin.Part) {
	if p == nil {
		return
	}
	icon := map[string]string{"claimed": "✅", "done": "✓", "inactive": "–", "ineligible": "–", "failed": "✗"}[p.Outcome]
	if icon == "" {
		icon = "?"
	}
	msg := p.Message
	if msg == "" {
		msg = p.Outcome
	}
	fmt.Printf("  %s %s: %s\n", icon, label, msg)
}

// refreshAccountToken me-refresh access token akun lalu menyimpannya kembali.
func refreshAccountToken(cl *client.Client, a *db.Account) (string, error) {
	if a.RefreshToken == "" {
		return "", fmt.Errorf("tidak ada refresh token")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := cl.Refresh(ctx, a.RefreshToken)
	if err != nil {
		return "", err
	}
	if out.Code != 0 || out.Data == nil || out.Data.AccessToken == "" {
		return "", fmt.Errorf("refresh gagal code=%d msg=%s", out.Code, out.Msg)
	}
	a.AccessToken = out.Data.AccessToken
	if out.Data.RefreshToken != "" {
		a.RefreshToken = out.Data.RefreshToken
	}
	if err := db.UpdateAccount(a); err != nil {
		return a.AccessToken, nil
	}
	return a.AccessToken, nil
}

// fetchBalance mengambil saldo poin terkini dari wallet-instances upstream.
func fetchBalance(token string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ts := fmt.Sprintf("%d", time.Now().Unix())
	hdr := map[string]string{
		"authorization":    token,
		"X-Lang":           "en",
		"X-Product":        "autoclaw",
		"X-Version":        "1.17.9",
		"X-Tm":             "linux",
		"X-Client-Type":    "pc",
		"X-Auth-Appid":     "100003",
		"X-Auth-TimeStamp": ts,
		"X-Auth-Sign":      sign.Sign(time.Now().Unix()),
		"X-Trace-Id":       sign.UUID(),
	}
	req, err := http.NewRequestWithContext(ctx, "GET",
		"https://autoglm-api.autoglm.ai/agent-assetmgr/api/v1/wallet-instances?biz_app_id=autoclaw", nil)
	if err != nil {
		return 0, err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var r struct {
		Data *struct {
			TotalBalance int `json:"total_balance"`
		} `json:"data"`
	}
	json.Unmarshal(b, &r)
	if r.Data != nil {
		return r.Data.TotalBalance, nil
	}
	return 0, nil
}
