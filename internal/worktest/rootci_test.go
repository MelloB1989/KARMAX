package worktest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeHost puts an ssh on PATH that runs the command here, in a home of its own.
func fakeHost(t *testing.T) []string {
	t.Helper()
	needTools(t, "bash", "git", "go", "python3")
	bin, home := t.TempDir(), t.TempDir()
	fake := "#!/bin/sh\nwhile [ \"$1\" = -o ]; do shift 2; done\n[ \"$1\" = build-1 ] || exit 255\nshift\ncd \"$FAKE_HOME\" && HOME=$FAKE_HOME exec sh -c \"$*\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "FAKE_HOME=" + home}
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} { // keep the real caches
		out, err := exec.Command("go", "env", name).Output()
		if err != nil {
			t.Fatal(err)
		}
		env = append(env, name+"="+strings.TrimSpace(string(out)))
	}
	return env
}

func passingTest(pkg string) string {
	return "package " + pkg + "\n\nimport \"testing\"\n\nfunc TestFine(t *testing.T) {}\n"
}

func TestRootCI(t *testing.T) {
	t.Parallel()
	env := fakeHost(t)
	repo := upstream(t)
	good := map[string]string{
		"go.mod":        "module example.com/m\n\ngo 1.21\n",
		"a/a_test.go":   passingTest("a"),
		"none/none.go":  "package none\n",
		"sub/go.mod":    "module example.com/sub\n\ngo 1.21\n",
		"sub/s_test.go": "package sub\nthis is another module and must not be tested\n",
	}
	commit(t, repo, "good", good)
	commit(t, repo, "flaky", map[string]string{"f/f_test.go": `package f

import (
	"os"
	"testing"
)

func TestSometimes(t *testing.T) {
	if _, err := os.Stat("ran"); err != nil {
		_ = os.WriteFile("ran", nil, 0o644)
		t.Fatal("first time")
	}
}
`})
	commit(t, repo, "bad", map[string]string{
		"b/b_test.go": `package b

import "testing"

func TestWrong(t *testing.T) {
	t.Run("inner", func(t *testing.T) { t.Error("the reason it fails") })
}

func TestFine(t *testing.T) {}
`,
		"c/c_test.go": "package c\n\nimport \"testing\"\n\nfunc TestBoom(t *testing.T) { panic(\"boom\") }\n",
		"d/d_test.go": "package d\n\nvar x int = \"text\"\n",
		"e/e.go":      "package e\nvar   Spaced = 1\n",
	})

	run := func(branch string) (string, int) {
		return script(t, repo, "rootci.sh", env, "--host", "build-1", "--shards", "3", branch)
	}
	out, code := run("good")
	wantOutput(t, out, code, 0, "gofmt ok, vet ok", "packages: 1 ok, 0 failed, 0 flaky, 1 without tests", "tests: 1 passed", "RESULT: ok")

	out, code = run("flaky")
	wantOutput(t, out, code, 3, "=== FLAKY f TestSometimes: passed 3 of 3 reruns alone", "first time", "packages: 1 ok, 0 failed, 1 flaky")

	out, code = run("bad")
	wantOutput(t, out, code, 1,
		"=== REAL b TestWrong: passed 0 of 3 reruns alone", "the reason it fails",
		"=== REAL c TestBoom: passed 0 of 3", "panic: boom",
		"=== REAL d (whole package): does not build",
		"=== gofmt\ne/e.go", "gofmt FAILED, vet FAILED",
		"packages: 1 ok, 3 failed, 1 flaky", "RESULT: failed")
	if strings.Contains(out, "TestFine") {
		t.Errorf("a passing test is reported:\n%s", out)
	}
}

func TestRootCICannotRun(t *testing.T) {
	t.Parallel()
	env := fakeHost(t)
	repo := upstream(t)
	commit(t, repo, "empty", map[string]string{"README": "x\n"})
	for name, args := range map[string][]string{
		"origin has no branch":  {"--host", "build-1", "missing"},
		"no go.mod at its root": {"--host", "build-1", "empty"},
		"cannot prepare":        {"--host", "elsewhere", "empty"},
		"no build host":         {"empty"},
	} {
		out, code := script(t, repo, "rootci.sh", env, args...)
		wantOutput(t, out, code, 2, name)
	}
}
