package config

import (
	"os"
	"testing"
)

// device_id 必须持久化：同目录两次调用返回同一个 UUID，且文件存在。
func TestDeviceIDPersists(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AUTOCLAWPI_DIR", dir)

	first := DeviceID()
	if first == "" {
		t.Fatal("DeviceID 返回空")
	}
	if len(first) != 36 {
		t.Fatalf("应为 UUID v4（36 字符），got %q", first)
	}
	if _, err := os.Stat(dir + "/device_id"); err != nil {
		t.Fatalf("device_id 文件未写出：%v", err)
	}
	if second := DeviceID(); second != first {
		t.Fatalf("两次调用不一致：%q vs %q", first, second)
	}
}
