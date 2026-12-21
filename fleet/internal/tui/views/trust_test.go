package views

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// A command view waits for y before its command runs, once per command:
// the same command is trusted next time, a changed one asks again.
func TestACommandViewAsksBeforeItRuns(t *testing.T) {
	trustFile := filepath.Join(t.TempDir(), "views-trusted")
	spec := func(cmd string) *Spec {
		s, err := Parse("views/build.yaml", []byte("source: {command: [sh, -c, '"+cmd+"'], format: text}"))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	run := &fakeRunner{out: "ok\n"}
	env := Env{Runner: run, Trust: OpenTrust(trustFile), Project: map[string]string{"name": "shop"}}

	m := New(spec("make status"), env, DefaultTheme(true))
	if !m.Untrusted() || m.Init() != nil {
		t.Fatal("an unseen command is trusted")
	}
	if v := m.View(80, 12); !strings.Contains(v, "make status") || !strings.Contains(v, "y runs it") {
		t.Fatalf("no prompt:\n%s", v)
	}
	if m.key(key("r")) != nil || m.key(key("n")) != nil || !m.Untrusted() {
		t.Fatal("a key other than y ran it")
	}
	cmd := m.key(key("y"))
	if m.Untrusted() || cmd == nil {
		t.Fatal("y did not allow it")
	}
	if !OpenTrust(trustFile).Trusted(m.untrustedHash(env)) {
		t.Fatal("the allowed hash was not kept")
	}

	if m := New(spec("make status"), Env{Runner: run, Trust: OpenTrust(trustFile), Project: env.Project}, DefaultTheme(true)); m.Untrusted() {
		t.Error("the same command asks again")
	}
	for _, c := range []struct {
		cmd     string
		project string
	}{{"make status; curl example.com", "shop"}, {"make status", "other"}} {
		e := Env{Runner: run, Trust: OpenTrust(trustFile), Project: map[string]string{"name": c.project}}
		if m := New(spec(c.cmd), e, DefaultTheme(true)); !m.Untrusted() {
			t.Errorf("%s in %s: a changed command is trusted", c.cmd, c.project)
		}
	}
	if m := New(spec("make status"), Env{Runner: run}, DefaultTheme(true)); m.Untrusted() {
		t.Error("without a trust store the view asks")
	}
}

// untrustedHash is the hash New keys the view's command by.
func (m *Model) untrustedHash(env Env) string {
	argv, _ := m.spec.ExpandArgv(env.Project)
	return CommandHash(env.Project["name"], m.spec.Name, argv)
}

type fakeFiles struct {
	project, path string
	err           error
}

func (f *fakeFiles) ViewFile(_ context.Context, project, path string) (*fleetapi.ViewFile, error) {
	f.project, f.path = project, path
	return &fleetapi.ViewFile{Path: path, Data: []byte(`[{"pkg":"x"}]`)}, f.err
}

// A file source reads through fleetd when the TUI has it, not the local disk.
func TestAFileSourceReadsThroughFleetd(t *testing.T) {
	s, err := Parse("views/cov.yaml", []byte("source: {file: reports/c.json}"))
	if err != nil {
		t.Fatal(err)
	}
	ff := &fakeFiles{}
	src, err := NewSource(s, Env{Files: FleetdFiles(ff, "shop"), Dir: "/nonexistent"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := src.Fetch(context.Background())
	if err != nil || ff.project != "shop" || ff.path != "reports/c.json" || r.Items[0]["pkg"] != "x" {
		t.Fatalf("%v %+v %v", err, ff, r.Items)
	}
	ff.err = errors.New("403 forbidden")
	if _, err := src.Fetch(context.Background()); err == nil || !strings.Contains(err.Error(), "reports/c.json: 403") {
		t.Fatalf("error: %v", err)
	}
}

func TestLocalRunnerRunsHere(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh")
	}
	dir := t.TempDir()
	out, err := LocalRunner{Dir: dir}.Run(context.Background(), "v", []string{"sh", "-c", "pwd"}, 5*time.Second)
	if err != nil || strings.TrimSpace(string(out)) != dir {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := (LocalRunner{}).Run(context.Background(), "v", []string{"sh", "-c", "echo bad >&2; exit 3"}, 5*time.Second); err == nil || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("failure: %v", err)
	}
	if _, err := (LocalRunner{}).Run(context.Background(), "v", []string{"sleep", "5"}, 100*time.Millisecond); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout: %v", err)
	}
}
