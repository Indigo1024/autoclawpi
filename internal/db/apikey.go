package db

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// APIKey 是面板里创建的一把访问密钥（OpenAI 兼容接口的 Authorization: Bearer）。
type APIKey struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Key         string `json:"key"`
	Note        string `json:"note"`
	Enabled     bool   `json:"enabled"`
	CreatedAt   string `json:"created_at"`
	LastUsedAt  string `json:"last_used_at"`
	ReqCount    int    `json:"req_count"`
	TotalTokens int    `json:"total_tokens"`
}

func migrateAPIKeys() error {
	if _, err := DB.Exec(`CREATE TABLE IF NOT EXISTS api_keys (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL DEFAULT '',
		key TEXT NOT NULL UNIQUE,
		note TEXT NOT NULL DEFAULT '',
		enabled INTEGER NOT NULL DEFAULT 1,
		created_at TEXT NOT NULL,
		last_used_at TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		return err
	}
	// logs 表增加 api_key_id 列（老库兼容）
	rows, err := DB.Query(`PRAGMA table_info(logs)`)
	if err != nil {
		return err
	}
	has := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk) == nil && name == "api_key_id" {
			has = true
		}
	}
	rows.Close()
	if !has {
		if _, err := DB.Exec(`ALTER TABLE logs ADD COLUMN api_key_id INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
}

// NewAPIKeyToken 生成一把 sk- 开头的随机密钥（48 位十六进制）。
func NewAPIKeyToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "sk-" + hex.EncodeToString(b)
}

// CreateAPIKey 新建一把密钥。
func CreateAPIKey(name, note string) (*APIKey, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("名称不能为空")
	}
	key := NewAPIKeyToken()
	now := time.Now().Format("2006-01-02 15:04:05")
	res, err := DB.Exec(`INSERT INTO api_keys (name, key, note, enabled, created_at) VALUES (?, ?, ?, 1, ?)`, name, key, note, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &APIKey{ID: id, Name: name, Key: key, Note: note, Enabled: true, CreatedAt: now}, nil
}

// ListAPIKeys 列出全部密钥，附带各 Key 的用量（来自 logs）。
func ListAPIKeys() ([]APIKey, error) {
	rows, err := DB.Query(`SELECT id, name, key, note, enabled, created_at, last_used_at FROM api_keys ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIKey
	for rows.Next() {
		var k APIKey
		var enabled int
		if err := rows.Scan(&k.ID, &k.Name, &k.Key, &k.Note, &enabled, &k.CreatedAt, &k.LastUsedAt); err != nil {
			return nil, err
		}
		k.Enabled = enabled != 0
		out = append(out, k)
	}
	for i := range out {
		_ = DB.QueryRow(`SELECT COUNT(*), COALESCE(SUM(total_tokens),0) FROM logs WHERE api_key_id = ?`, out[i].ID).Scan(&out[i].ReqCount, &out[i].TotalTokens)
	}
	return out, nil
}

// FindEnabledAPIKey 找到启用的密钥（鉴权用）。
func FindEnabledAPIKey(key string) (*APIKey, error) {
	row := DB.QueryRow(`SELECT id, name, key, note, enabled, created_at, last_used_at FROM api_keys WHERE key = ? AND enabled = 1`, strings.TrimSpace(key))
	var k APIKey
	var enabled int
	if err := row.Scan(&k.ID, &k.Name, &k.Key, &k.Note, &enabled, &k.CreatedAt, &k.LastUsedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	k.Enabled = enabled != 0
	return &k, nil
}

// SetAPIKeyEnabled 启停一把密钥。
func SetAPIKeyEnabled(id int64, enabled bool) error {
	v := 0
	if enabled {
		v = 1
	}
	_, err := DB.Exec(`UPDATE api_keys SET enabled = ? WHERE id = ?`, v, id)
	return err
}

// DeleteAPIKey 删除一把密钥。
func DeleteAPIKey(id int64) error {
	_, err := DB.Exec(`DELETE FROM api_keys WHERE id = ?`, id)
	return err
}

// TouchAPIKey 记录最近使用时间。
func TouchAPIKey(id int64) {
	if id <= 0 {
		return
	}
	_, _ = DB.Exec(`UPDATE api_keys SET last_used_at = ? WHERE id = ?`, time.Now().Format("2006-01-02 15:04:05"), id)
}

// HasEnabledAPIKeys 是否至少有一把启用的面板 key。
func HasEnabledAPIKeys() bool {
	var n int
	_ = DB.QueryRow(`SELECT COUNT(*) FROM api_keys WHERE enabled = 1`).Scan(&n)
	return n > 0
}
