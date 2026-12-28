package main

import (
	"os"
	"os/exec"
	"testing"
)

func TestItExitsZeroOneOrTwo(t *testing.T) {
	t.Chdir(t.TempDir())
	sh := func(script string) {
		t.Helper()
		if out, err := exec.Command("sh", "-ec", script).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "op")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "op@example.com")
	}
	sh(`git init -q -b main; echo a > a.go; git add .; git commit -qm base; git checkout -qb work; echo b > a.go; git commit -qam change`)
	args := []string{"tests", "--base", "main"}
	if got := run(args); got != 1 {
		t.Fatalf("source alone: exit %d", got)
	}
	if got := run([]string{"tests", "--base", "origin/main"}); got != 2 {
		t.Fatalf("no such base: exit %d", got)
	}
	if got := run(nil); got != 2 {
		t.Fatalf("no command: exit %d", got)
	}
	if err := os.WriteFile("a_test.go", []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sh(`git add .; git commit -qm test`)
	if got := run(args); got != 0 {
		t.Fatalf("with a test: exit %d", got)
	}
}
