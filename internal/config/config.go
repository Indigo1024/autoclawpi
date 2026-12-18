// Package config menyimpan konfigurasi runtime autoclawpi.
package config

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config adalah konfigurasi autoclawpi.
type Config struct {
	// Host untuk listen (default 127.0.0.1, jangan 0.0.0.0).
	Host string `json:"host"`
	// Port untuk listen (default 8787).
	Port int `json:"port"`
	// APIKey untuk melindungi server lokal ini. Kosong = tanpa auth.
	APIKey string `json:"api_key,omitempty"`
	// InferenceBase adalah base URL proxy AutoClaw.
	InferenceBase string `json:"inference_base,omitempty"`
	// UserAPIBase adalah base URL userapi (login/refresh).
	UserAPIBase string `json:"userapi_base,omitempty"`
	// RateLimitPerSec membatasi laju request inference (token/detik) utk hindari WAF.
	RateLimitPerSec float64 `json:"rate_limit_per_sec,omitempty"`
	// RateLimitBurst adalah kapasitas burst token bucket.
	RateLimitBurst int `json:"rate_limit_burst,omitempty"`
	// CheckinEnabled mengaktifkan fitur check-in (default true).
	CheckinEnabled *bool `json:"checkin_enabled,omitempty"`
	// CheckinDomestic mengaktifkan host domestik (default false; khusus internasional).
	CheckinDomestic bool `json:"checkin_domestic,omitempty"`
}

// IsCheckinEnabled mengembalikan status check-in (default true).
func (c *Config) IsCheckinEnabled() bool {
	if c.CheckinEnabled == nil {
		return true
	}
	return *c.CheckinEnabled
}

// Defaults mengisi nilai kosong dengan default yang aman.
func (c *Config) Defaults() {
	if c.Host == "" {
		c.Host = "127.0.0.1"
	}
	if c.Port == 0 {
		c.Port = 8787
	}
	if c.InferenceBase == "" {
		c.InferenceBase = "https://autoglm-api.autoglm.ai/autoclaw-proxy/proxy/autoclaw"
	}
	if c.UserAPIBase == "" {
		c.UserAPIBase = "https://autoglm-api.autoglm.ai"
	}
}

// Dir mengembalikan direktori data autoclawpi.
func Dir() string {
	if d := os.Getenv("AUTOCLAWPI_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".autoclawpi"
	}
	return filepath.Join(home, ".autoclawpi")
}

// Path mengembalikan path file di dalam dir autoclawpi.
func Path(name string) string {
	return filepath.Join(Dir(), name)
}

// Load membaca config dari disk (jika ada), lalu menerapkan default.
func Load() (*Config, error) {
	c := &Config{}
	b, err := os.ReadFile(Path("config.json"))
	if err == nil {
		if err := json.Unmarshal(b, c); err != nil {
			return nil, err
		}
	}
	c.Defaults()
	return c, nil
}

// Save menulis config ke disk.
func Save(c *Config) error {
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(Path("config.json"), b, 0o600)
}

// DeviceID 返回持久化的设备号（标准 UUID v4）。官方客户端用 crypto.randomUUID()
// 生成一次后长期复用；这里同样只在文件不存在时生成，之后跨进程复用。
// 上游对 device_id 要求 UUID 形，非 UUID 会回 400001。
func DeviceID() string {
	p := Path("device_id")
	if b, err := os.ReadFile(p); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			return s
		}
	}
	id := newUUIDv4()
	if err := os.MkdirAll(Dir(), 0o700); err == nil {
		_ = os.WriteFile(p, []byte(id), 0o600)
	}
	return id
}

// newUUIDv4 生成标准 UUID v4（带横线）。
func newUUIDv4() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
