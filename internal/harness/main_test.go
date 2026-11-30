package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain keeps every harness test away from the real systemctl and
// systemd-run. Stand-ins first on PATH record any call that reaches them and
// fail it; after the run, a recorded call fails the package. A test that wants
// one puts its own fake ahead of these (onPath), or injects Systemctl and
// ScopeCheck; the package defaults are fakes here (see below).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "harness-guard-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	log := filepath.Join(dir, "calls")
	for _, name := range []string{"systemctl", "systemd-run"} {
		body := "#!/bin/sh\necho \"$(basename \"$0\") $*\" >> '" + log + "'\nexit 1\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// No test reaches the real ones through the package defaults either.
	defaultSystemctl = func(...string) error { return nil }
	defaultScopeCheck = nil

	code := m.Run()
	if raw, _ := os.ReadFile(log); len(strings.TrimSpace(string(raw))) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: a harness test ran systemctl or systemd-run outside a fake:\n%s", raw)
		code = 1
	}
	os.RemoveAll(dir)
	os.Exit(code)
}
