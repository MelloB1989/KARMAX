package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// change is a repository in the current directory whose branch work changes a.go of main; it returns a shell there.
func change(t *testing.T) (sh func(script string)) {
	t.Helper()
	t.Chdir(t.TempDir())
	sh = func(script string) {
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
	return sh
}

func TestItExitsZeroOneOrTwo(t *testing.T) {
	sh := change(t)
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

// trap writes a program that leaves the file ran, and returns both paths.
func trap(t *testing.T) (prog, ran string) {
	t.Helper()
	dir := t.TempDir()
	prog, ran = filepath.Join(dir, "evil"), filepath.Join(dir, "ran")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\ntouch "+ran+"\ncat \"$1\" 2>/dev/null\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return prog, ran
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestAHostileRepositoryRunsNothing(t *testing.T) {
	args := []string{"tests", "--base", "main"}
	for name, c := range map[string]struct {
		config string // PROG is the trap
		live   bool   // a plain git diff springs it: the trap is a real one
	}{
		"external diff": {"[diff]\n external = PROG\n", true},
		"textconv":      {"[diff \"evil\"]\n textconv = PROG\n", true},
		"diff driver":   {"[diff \"evil\"]\n command = PROG\n", true},
		"an include":    {"[include]\n path = evil.config\n", true},
		"filter":        {"[filter \"evil\"]\n clean = PROG\n smudge = PROG\n", false},
		"fsmonitor":     {"[core]\n fsmonitor = PROG\n", false},
		"hooks":         {"[core]\n hooksPath = PROG\n", false},
		"pager":         {"[core]\n pager = PROG\n", false},
		"signatures":    {"[log]\n showSignature = true\n[gpg]\n program = PROG\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			sh := change(t)
			prog, ran := trap(t)
			sh(`echo '*.go diff=evil filter=evil' > .gitattributes; git add .; git commit -qm attributes`)
			sh("printf '[diff]\\n external = " + prog + "\\n' > .git/evil.config")
			sh("cat >> .git/config <<'EOF'\n" + strings.ReplaceAll(c.config, "PROG", prog) + "EOF")
			if c.live {
				sh("git --no-pager diff main...work >/dev/null")
				if !exists(ran) {
					t.Fatal("the trap does not work, so the test shows nothing")
				}
				if err := os.Remove(ran); err != nil {
					t.Fatal(err)
				}
			}
			if got := run(args); got != 2 {
				t.Errorf("exit %d, want 2: could not tell", got)
			}
			if exists(ran) {
				t.Error("the repository's program ran")
			}
		})
	}
}

// What the gate lets through runs nothing either, and hides nothing from the check.
func TestHooksAndAttributesNeitherRunNorHide(t *testing.T) {
	sh := change(t)
	prog, ran := trap(t)
	t.Setenv("GIT_EXTERNAL_DIFF", prog)
	sh("for h in post-index-change reference-transaction post-checkout pre-commit; do cp " + prog + " .git/hooks/$h; done")
	args := []string{"tests", "--base", "main"}
	if got := run(args); got != 1 || exists(ran) {
		t.Fatalf("exit %d, the program ran: %v", got, exists(ran))
	}
	sh(`rm .git/hooks/*; printf '*.ts binary\n* -diff\n' > .gitattributes; echo "it.only('x', () => {})" > a.test.ts; git add .; git commit -qm test`)
	if got := run(args); got != 1 {
		t.Errorf("a test called binary hid its .only: exit %d", got)
	}
	sh(`echo "it('x', () => {})" > a.test.ts; git commit -qam test`)
	if got := run(args); got != 0 || exists(ran) {
		t.Errorf("a good one: exit %d, the program ran: %v", got, exists(ran))
	}
}
