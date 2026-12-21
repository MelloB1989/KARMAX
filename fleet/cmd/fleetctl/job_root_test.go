package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWorktreeRootFindsTheCheckoutThroughSafegit(t *testing.T) {
	top, _ := filepath.EvalSymlinks(t.TempDir())
	if out, err := exec.Command("git", "init", "-q", top).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	sub := filepath.Join(top, "cmd", "app")
	os.MkdirAll(sub, 0o755)
	t.Chdir(sub)
	if root, rel, err := worktreeRoot(); err != nil || root != top || rel != "cmd/app" {
		t.Errorf("in a checkout: %q %q %v, want %q cmd/app", root, rel, err, top)
	}
	plain, _ := filepath.EvalSymlinks(t.TempDir())
	t.Chdir(plain)
	if root, rel, err := worktreeRoot(); err != nil || root != plain || rel != "." {
		t.Errorf("outside git: %q %q %v", root, rel, err)
	}
}
