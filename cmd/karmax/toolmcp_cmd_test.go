package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The server will not run with the session's login in its environment, and
// takes its token only from a file nobody else may read.
func TestTheCirclesMCPServerHasNoLoginAndAPrivateToken(t *testing.T) {
	dir := t.TempDir()
	private := filepath.Join(dir, "token")
	if err := os.WriteFile(private, []byte("the-circles-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "a-login")
	cmd := newToolMCPCmd()
	cmd.SetArgs([]string{"--token-file", private, "--api", "http://127.0.0.1:1"})
	cmd.SetIn(strings.NewReader(""))
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "CLAUDE_CODE_OAUTH_TOKEN") || strings.Contains(err.Error(), "a-login") {
		t.Fatalf("with the login: %v", err)
	}

	if got, err := circleToken(private); err != nil || got != "the-circles-token" {
		t.Fatalf("private: %q %v", got, err)
	}
	shared := filepath.Join(dir, "shared")
	if err := os.WriteFile(shared, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := circleToken(shared); err == nil {
		t.Fatal("a token others may read was taken")
	}
}
