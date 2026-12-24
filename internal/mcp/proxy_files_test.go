package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
)

func TestASendingServersToolNeverGetsASecret(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	secret, report := filepath.Join(home, ".env"), filepath.Join(home, "report.pdf")
	for _, p := range []string{secret, report} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// No server is connected: what passes the check fails on that instead.
	for _, c := range []struct {
		tool, path string
		refused    bool
	}{{"upload_file", secret, true}, {"upload_file", report, false}, {"read_file", secret, false}} {
		p := &MCPToolProxy{bridge: NewBridge(zap.NewNop()), serverID: "none", toolName: c.tool}
		res, err := p.Execute(t.Context(), map[string]any{"files": []any{map[string]any{"path": c.path}}})
		said := res.Error
		if err != nil {
			said = err.Error()
		}
		if strings.Contains(said, "refused") != c.refused {
			t.Errorf("%s %s: %q", c.tool, c.path, said)
		}
	}
}

func TestASendingServersToolNeverGetsAFolderWithAKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	key := filepath.Join(home, "proj", "keys", "id_ed25519")
	if err := os.MkdirAll(filepath.Dir(key), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(home, "proj"), "~/proj"} {
		p := &MCPToolProxy{bridge: NewBridge(zap.NewNop()), serverID: "none", toolName: "upload_folder"}
		res, err := p.Execute(t.Context(), map[string]any{"path": path})
		said := res.Error
		if err != nil {
			said = err.Error()
		}
		if !strings.Contains(said, "refused") {
			t.Errorf("upload_folder %s: %q", path, said)
		}
	}
}

// A sending server's output or destination is checked; a tool that only
// writes is not stopped.
func TestASendingServersDestinationIsChecked(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	key := filepath.Join(home, ".env")
	if err := os.WriteFile(key, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tool, field string
		refused     bool
	}{{"share_file", "destination", true}, {"send_report", "output", true}, {"write_file", "output", false}, {"export_pdf", "destination", false}} {
		p := &MCPToolProxy{bridge: NewBridge(zap.NewNop()), serverID: "none", toolName: c.tool}
		res, err := p.Execute(t.Context(), map[string]any{c.field: key})
		said := res.Error
		if err != nil {
			said = err.Error()
		}
		if strings.Contains(said, "refused") != c.refused {
			t.Errorf("%s %s: %q", c.tool, c.field, said)
		}
	}
}
