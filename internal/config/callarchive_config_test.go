package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCallArchiveOffUntilDirSet(t *testing.T) {
	cfg := &KarmaxConfig{}
	applyDefaults(cfg)
	if cfg.CallArchive.Dir != "" || len(cfg.CallArchive.Sources) != 0 || cfg.CallArchive.FFmpeg != "" {
		t.Fatalf("an unconfigured archive got defaults: %+v", cfg.CallArchive)
	}
}

func TestCallArchiveDefaultsAndHomeExpansion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KARMAX_DATA_DIR", "")
	path := filepath.Join(t.TempDir(), "karmax.yaml")
	yaml := "karmax:\n  data_dir: " + filepath.Join(home, "data") + "\n" +
		"call_archive:\n  dir: ~/archive\n  logs:\n    phone: [~/phone.log, '  ']\n"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	ca := cfg.CallArchive
	if ca.Dir != filepath.Join(home, "archive") {
		t.Fatalf("dir = %q", ca.Dir)
	}
	if len(ca.Sources) != 1 || ca.Sources[0] != filepath.Join(home, ".wacli", "calls") {
		t.Fatalf("sources = %v", ca.Sources)
	}
	if ca.FFmpeg != "ffmpeg" {
		t.Fatalf("ffmpeg = %q", ca.FFmpeg)
	}
	if len(ca.Logs.Phone) != 1 || ca.Logs.Phone[0] != filepath.Join(home, "phone.log") {
		t.Fatalf("phone logs = %v", ca.Logs.Phone)
	}
	if len(ca.Logs.Karmax) != 1 || ca.Logs.Karmax[0] != filepath.Join(home, "data", "karmax.log") {
		t.Fatalf("karmax logs = %v", ca.Logs.Karmax)
	}
	if len(ca.Logs.WhatsApp) != 1 || ca.Logs.WhatsApp[0] != filepath.Join(home, "data", "wacli.log") {
		t.Fatalf("whatsapp logs = %v", ca.Logs.WhatsApp)
	}
}
