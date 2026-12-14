package config

// 传输通知配置开关的默认值与 TOML 往返单测。

import (
	"os"
	"path/filepath"
	"testing"
)

// TestNotifyDefaultsFalse 两个通知开关默认必须为 false。
func TestNotifyDefaultsFalse(t *testing.T) {
	var zero Config
	if zero.NotifyTransferComplete || zero.TransferCompleteNotify() {
		t.Fatal("NotifyTransferComplete 默认应为 false")
	}
	if zero.NotifyAndroidProgress || zero.AndroidProgressNotify() {
		t.Fatal("NotifyAndroidProgress 默认应为 false")
	}
	if got := DefaultValue("notify.notify_transfer_complete"); got != "false" {
		t.Fatalf("DefaultValue(notify.notify_transfer_complete) = %q, want false", got)
	}
	if got := DefaultValue("notify.notify_android_progress"); got != "false" {
		t.Fatalf("DefaultValue(notify.notify_android_progress) = %q, want false", got)
	}

	p := filepath.Join(t.TempDir(), "empty.toml")
	if err := os.WriteFile(p, []byte("[mount]\nsync_seconds = 15\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.NotifyTransferComplete || cfg.TransferCompleteNotify() {
		t.Fatal("空配置中 NotifyTransferComplete 应为 false")
	}
	if cfg.NotifyAndroidProgress || cfg.AndroidProgressNotify() {
		t.Fatal("空配置中 NotifyAndroidProgress 应为 false")
	}
}

// TestNotifyTOMLRoundTrip 验证 SetKey / GetKey 与 Load 往返一致。
func TestNotifyTOMLRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte("[web]\nport = 8720\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := SetKey(p, "notify.notify_transfer_complete", "true"); err != nil {
		t.Fatalf("SetKey notify_transfer_complete: %v", err)
	}
	if err := SetKey(p, "notify.notify_android_progress", "true"); err != nil {
		t.Fatalf("SetKey notify_android_progress: %v", err)
	}

	if v, ok, err := GetKey(p, "notify.notify_transfer_complete"); err != nil || !ok || v != "true" {
		t.Fatalf("GetKey notify_transfer_complete = (%q, %v, %v)", v, ok, err)
	}
	if v, ok, err := GetKey(p, "notify.notify_android_progress"); err != nil || !ok || v != "true" {
		t.Fatalf("GetKey notify_android_progress = (%q, %v, %v)", v, ok, err)
	}

	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.NotifyTransferComplete || !cfg.TransferCompleteNotify() {
		t.Fatal("往返后 NotifyTransferComplete 应为 true")
	}
	if !cfg.NotifyAndroidProgress || !cfg.AndroidProgressNotify() {
		t.Fatal("往返后 NotifyAndroidProgress 应为 true")
	}

	// 关闭后再次往返
	if err := SetKey(p, "notify.notify_transfer_complete", "false"); err != nil {
		t.Fatal(err)
	}
	if err := SetKey(p, "notify.notify_android_progress", "false"); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(p)
	if err != nil {
		t.Fatalf("Load after disable: %v", err)
	}
	if cfg.NotifyTransferComplete || cfg.TransferCompleteNotify() {
		t.Fatal("关闭后 NotifyTransferComplete 应为 false")
	}
	if cfg.NotifyAndroidProgress || cfg.AndroidProgressNotify() {
		t.Fatal("关闭后 NotifyAndroidProgress 应为 false")
	}
}

// TestNotifyTopLevelTOML 验证顶层 TOML 字段也能正确解析。
func TestNotifyTopLevelTOML(t *testing.T) {
	p := filepath.Join(t.TempDir(), "top.toml")
	body := "notify_transfer_complete = true\nnotify_android_progress = true\n[web]\nport = 8720\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.NotifyTransferComplete || !cfg.TransferCompleteNotify() {
		t.Fatal("顶层 notify_transfer_complete 应为 true")
	}
	if !cfg.NotifyAndroidProgress || !cfg.AndroidProgressNotify() {
		t.Fatal("顶层 notify_android_progress 应为 true")
	}
}
