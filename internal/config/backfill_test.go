package config

// backfill_thumb_on_download 配置开关的默认值、Schema 注册与 TOML 往返单测。

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBackfillThumbDefaultTrue 验证 backfill_thumb_on_download 默认开启（true）。
func TestBackfillThumbDefaultTrue(t *testing.T) {
	var zero Config
	if !zero.BackfillThumbEnabled() {
		t.Fatal("零值 Config.BackfillThumbEnabled() 默认应为 true")
	}
	if got := DefaultValue("downloads.backfill_thumb_on_download"); got != "true" {
		t.Fatalf("DefaultValue(downloads.backfill_thumb_on_download) = %q, want true", got)
	}
	found := false
	for _, info := range Schema() {
		if info.Key == "downloads.backfill_thumb_on_download" {
			found = true
			if info.Kind != "bool" {
				t.Fatalf("Schema kind = %q, want bool", info.Kind)
			}
		}
	}
	if !found {
		t.Fatal("Schema() 缺少 downloads.backfill_thumb_on_download")
	}

	p := filepath.Join(t.TempDir(), "empty.toml")
	if err := os.WriteFile(p, []byte("[mount]\nsync_seconds = 15\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.BackfillThumbOnDownload || !cfg.BackfillThumbEnabled() {
		t.Fatal("空配置中 BackfillThumbOnDownload 默认应为 true")
	}
}

// TestBackfillThumbTOMLRoundTrip 验证 SetKey / GetKey 与 Load 往返一致。
func TestBackfillThumbTOMLRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte("[web]\nport = 8720\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := SetKey(p, "downloads.backfill_thumb_on_download", "false"); err != nil {
		t.Fatalf("SetKey false: %v", err)
	}
	if v, ok, err := GetKey(p, "downloads.backfill_thumb_on_download"); err != nil || !ok || v != "false" {
		t.Fatalf("GetKey = (%q, %v, %v), want (false, true, nil)", v, ok, err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load false: %v", err)
	}
	if cfg.BackfillThumbOnDownload || cfg.BackfillThumbEnabled() {
		t.Fatal("关闭后 BackfillThumbOnDownload 应为 false")
	}

	if err := SetKey(p, "downloads.backfill_thumb_on_download", "true"); err != nil {
		t.Fatalf("SetKey true: %v", err)
	}
	if v, ok, err := GetKey(p, "downloads.backfill_thumb_on_download"); err != nil || !ok || v != "true" {
		t.Fatalf("GetKey = (%q, %v, %v), want (true, true, nil)", v, ok, err)
	}
	cfg, err = Load(p)
	if err != nil {
		t.Fatalf("Load true: %v", err)
	}
	if !cfg.BackfillThumbOnDownload || !cfg.BackfillThumbEnabled() {
		t.Fatal("重新开启后 BackfillThumbOnDownload 应为 true")
	}
}

// TestBackfillThumbTopLevelTOML 验证顶层 TOML 字段也能正确解析 true 与 false。
func TestBackfillThumbTopLevelTOML(t *testing.T) {
	pOff := filepath.Join(t.TempDir(), "top_off.toml")
	if err := os.WriteFile(pOff, []byte("backfill_thumb_on_download = false\n[web]\nport = 8720\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgOff, err := Load(pOff)
	if err != nil {
		t.Fatalf("Load top off: %v", err)
	}
	if cfgOff.BackfillThumbOnDownload || cfgOff.BackfillThumbEnabled() {
		t.Fatal("顶层 backfill_thumb_on_download = false 应生效")
	}

	pOn := filepath.Join(t.TempDir(), "top_on.toml")
	if err := os.WriteFile(pOn, []byte("backfill_thumb_on_download = true\n[web]\nport = 8720\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgOn, err := Load(pOn)
	if err != nil {
		t.Fatalf("Load top on: %v", err)
	}
	if !cfgOn.BackfillThumbOnDownload || !cfgOn.BackfillThumbEnabled() {
		t.Fatal("顶层 backfill_thumb_on_download = true 应生效")
	}
}
