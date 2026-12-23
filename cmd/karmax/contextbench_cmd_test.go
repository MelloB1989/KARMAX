package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/contextbench"
)

func TestContextbenchCompareExitsOnWorse(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")
	contextbench.SaveResult(a, &contextbench.Result{Surfaces: []contextbench.SurfaceResult{{Name: "s"}}})
	contextbench.SaveResult(b, &contextbench.Result{Surfaces: []contextbench.SurfaceResult{{Name: "s", Scores: contextbench.Scores{Forbidden: 1}}}})
	cmd := newContextbenchCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"compare", a, b})
	if err := cmd.Execute(); err == nil || !strings.Contains(out.String(), "WORSE") {
		t.Fatalf("err %v out %q", err, out.String())
	}
	cmd.SetArgs([]string{"compare", b, a})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("better run reported as worse: %v", err)
	}
	if st, _ := os.Stat(a); st.Mode().Perm() != 0o600 {
		t.Errorf("saved run mode %o", st.Mode().Perm())
	}
}

func TestContextbenchRunRefusesOpenFolder(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0o755)
	cmd := newContextbenchCmd()
	cmd.SetArgs([]string{"run", "--cases", dir})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "others can read") {
		t.Fatalf("err %v", err)
	}
}

func TestContextbenchRunRefusesARemoteGitLoom(t *testing.T) {
	cmd := newContextbenchCmd()
	cmd.SetArgs([]string{"run", "--gitloom-url", "http://192.0.2.7:8080"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("err %v", err)
	}
}
