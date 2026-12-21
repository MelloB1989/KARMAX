package views

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

type fakeRuns struct {
	res []*fleetapi.ViewRunResult
	got []fleetapi.ViewRun
}

func (f *fakeRuns) ViewRun(_ context.Context, r fleetapi.ViewRun) (*fleetapi.ViewRunResult, error) {
	f.got = append(f.got, r)
	res := f.res[0]
	if len(f.res) > 1 {
		f.res = f.res[1:]
	}
	return res, nil
}

// A command view runs through fleetd: until the operator approves it, the
// tab shows the command and waits; once approved its output is the rows.
func TestACommandViewRunsThroughFleetdOnceApproved(t *testing.T) {
	s, err := Parse("views/build.yaml", []byte("source: {command: [sh, -c, 'make status'], format: text, timeout: 90s}"))
	if err != nil {
		t.Fatal(err)
	}
	fr := &fakeRuns{res: []*fleetapi.ViewRunResult{
		{State: fleetapi.ViewRunWaiting, Command: "sh -c 'make status'", Approval: 7},
		{State: fleetapi.ViewRunDenied, Command: "sh -c 'make status'", Approval: 7, Note: "not on my host"},
		{State: fleetapi.ViewRunOK, Output: []byte("all green\n")},
	}}
	m := New(s, Env{Runner: FleetdRunner(fr, "shop")}, DefaultTheme(true))
	fetch := func() {
		t.Helper()
		m.loading = false
		m.Update(m.fetch()())
	}
	fetch()
	if v := m.View(90, 14); !strings.Contains(v, "waiting for approval") || !strings.Contains(v, "make status") || !strings.Contains(v, "approve 7") {
		t.Fatalf("waiting:\n%s", v)
	}
	if g := fr.got[0]; g.Project != "shop" || g.View != "build" || g.Argv[2] != "make status" || g.Timeout != fleetapi.ViewRunMax {
		t.Fatalf("asked %+v", g)
	}
	fetch()
	if v := m.View(90, 14); !strings.Contains(v, "denied") || !strings.Contains(v, "not on my host") {
		t.Fatalf("denied:\n%s", v)
	}
	fetch()
	if v := m.View(90, 14); !strings.Contains(v, "all green") {
		t.Fatalf("ran:\n%s", v)
	}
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
