package fleetctl

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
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

func TestTheJobsTableSaysWhichHostIsWaking(t *testing.T) {
	var out strings.Builder
	b := &fleetapi.JobBoard{Hosts: []fleetapi.BuildHostLoad{{Name: "build-1", Waking: true}, {Name: "build-2", Reachable: true}, {Name: "build-3"}}}
	if err := jobsTable(&out, b, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"build-1  waking build-1", "build-2  yes", "build-3  no"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
}

func TestTheJobsTableSaysWhichHostIsAsleepAndWhatIsWrong(t *testing.T) {
	var out strings.Builder
	b := &fleetapi.JobBoard{Hosts: []fleetapi.BuildHostLoad{{Name: "build-1", Asleep: true}, {Name: "build-2", Error: "no answer in 30s"}}}
	if err := jobsTable(&out, b, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{fleetapi.AsleepNote, "build-2: no answer in 30s"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "build-1: ") {
		t.Errorf("a sleeping host is an error:\n%s", out.String())
	}
}

func TestTheJobsTableSaysWhyAJobWaits(t *testing.T) {
	var out strings.Builder
	const why = "needs 6 of 7 processors, build-1 is kept for it from 18:25"
	b := &fleetapi.JobBoard{Jobs: []fleetapi.Job{{ID: "job-1", State: "queued", Cmd: "make", Why: why}}}
	if err := jobsTable(&out, b, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "make  "+why+"\n") {
		t.Errorf("no reason in\n%s", out.String())
	}
}

func TestJobLsListsTheJobs(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = w.Write([]byte(`{"hosts":[],"jobs":[]}`))
	}))
	defer srv.Close()
	t.Setenv("FLEETD_URL", srv.URL)
	if err := jobCmd("job", []string{"ls"}); err != nil || path != fleetapi.PathJobs {
		t.Errorf("asked for %q: %v", path, err)
	}
}
