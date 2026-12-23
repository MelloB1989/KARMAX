package tui

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// httpErr is an answer from fleetd with its status, as fleetctl's client gives it.
type httpErr struct {
	code int
	msg  string
}

func (e *httpErr) Error() string { return e.msg }
func (e *httpErr) Status() int   { return e.code }

var errNotBuilt = &httpErr{code: http.StatusNotImplemented, msg: "not built yet in this fleetd"}

func TestACustomViewRunsItsCommandThroughFleetd(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		res  fleetapi.ViewRunResult
		want []string
	}{
		{"ok", fleetapi.ViewRunResult{State: fleetapi.ViewRunOK, Output: []byte(`[{"day":"12-21"}]`)}, []string{"12-21"}},
		{"waiting", fleetapi.ViewRunResult{State: fleetapi.ViewRunWaiting, Command: "./scripts/burndown --json", Approval: 73},
			[]string{"waiting for approval", "./scripts/burndown --json", "fleetctl approve 73"}},
		{"denied", fleetapi.ViewRunResult{State: fleetapi.ViewRunDenied, Command: "./scripts/burndown --json", Approval: 74, Note: "not on main"},
			[]string{"command denied", "not on main"}},
		{"failed", fleetapi.ViewRunResult{State: fleetapi.ViewRunOK, Error: "exit status 2"}, []string{"exit status 2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRigged(fleetapi.RoleAdmin)
			r.views = []fleetapi.ViewSpec{{Project: "shop", Name: "burndown", Title: "Burndown", File: "views/shop/burndown.yaml",
				Spec: []byte(`{"title":"Burndown","refresh":"1h","source":{"command":["./scripts/burndown","--json"],"format":"json"},"layout":"table","columns":[{"field":"day"}]}`)}}
			var asked []fleetapi.ViewRun
			r.viewRun = func(in fleetapi.ViewRun) (*fleetapi.ViewRunResult, error) {
				asked = append(asked, in)
				res := c.res
				return &res, nil
			}
			a := riggedApp(t, r, 120, 40)
			goProjTab(t, a, "Burndown")
			shows(t, a, c.want...)
			if len(asked) == 0 {
				t.Fatal("the view never asked fleetd to run its command")
			}
			if in := asked[0]; in.Project != "shop" || in.View != "burndown" || !slices.Equal(in.Argv, []string{"./scripts/burndown", "--json"}) {
				t.Errorf("asked fleetd to run %+v", in)
			}
		})
	}
}

func TestACustomViewReadsItsFileThroughFleetd(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleAdmin)
	r.views = []fleetapi.ViewSpec{{Project: "shop", Name: "status", Title: "Status", File: "views/shop/status.yaml",
		Spec: []byte(`{"title":"Status","refresh":"1h","source":{"file":"docs/status.md"},"layout":"markdown"}`)}}
	var paths []string
	r.viewFile = func(p string) (*fleetapi.ViewFile, error) {
		paths = append(paths, p)
		return &fleetapi.ViewFile{Path: p, Data: []byte("# Status\n\nCheckout is green.\n")}, nil
	}
	a := riggedApp(t, r, 120, 40)
	goProjTab(t, a, "Status")
	shows(t, a, "Checkout is green.")
	if len(paths) == 0 || paths[0] != "docs/status.md" {
		t.Errorf("read %v through fleetd, want docs/status.md", paths)
	}
}

func TestPartsFleetdLacksShowNotAvailable(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleAdmin)
	r.jobsErr, r.artsErr = errNotBuilt, errNotBuilt
	a := riggedApp(t, r, 120, 40)
	goProjTab(t, a, "Compute")
	shows(t, a, "jobs: not available in this fleetd")
	openTask(t, a, "m2-cart")
	pressSettle(a, "left")
	shows(t, a, "jobs: not available in this fleetd")
	pressSettle(a, "left")
	shows(t, a, "artifacts: not available in this fleetd")
}

func TestFetchNote(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err  error
		want string
	}{
		{errNotBuilt, "jobs: not available in this fleetd"},
		{&httpErr{code: http.StatusInternalServerError, msg: "ledger is locked"}, "jobs: ledger is locked"},
		{errors.New("fleetd unreachable\nat 192.0.2.1"), "jobs: fleetd unreachable"},
	} {
		if got := fetchNote("jobs", c.err); got != c.want {
			t.Errorf("fetchNote(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

func TestAViewReadsTheMergeQueue(t *testing.T) {
	t.Parallel()
	f := fleetapi.NewFake(fleetapi.RoleAdmin, clock)
	d, err := f.Project(t.Context(), "shop")
	if err != nil || len(d.Merges) == 0 {
		t.Fatalf("the fake's shop has no merges: %v", err)
	}
	recs, err := (&projFleet{cl: f, project: "shop"}).Records(t.Context(), "merges")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != len(d.Merges) || recs[0]["task"] != d.Merges[0].Task {
		t.Errorf("merges %v, want %d like %+v", recs, len(d.Merges), d.Merges[0])
	}
}

func TestAWakingBuildHostSaysSo(t *testing.T) {
	t.Parallel()
	th := NewTheme(true)
	got := ansi.Strip(hostLoad(th, fleetapi.BuildHostLoad{Name: "build-1", Waking: true, MaxJobs: 4}, 120))
	if !strings.Contains(got, "waking build-1") || strings.Contains(got, "cpu") {
		t.Errorf("a waking host shows %q", got)
	}
	if got := ansi.Strip(hostLoad(th, fleetapi.BuildHostLoad{Name: "build-1", Reachable: true, CPU: 8}, 120)); strings.Contains(got, "waking") {
		t.Errorf("an awake host shows %q", got)
	}
}

func TestABuildHostAsleepIsAStateNotAnError(t *testing.T) {
	t.Parallel()
	th := NewTheme(true)
	missing := "image fleet:1 not on build-1: fleetctl image ship build-1"
	for _, tc := range []struct {
		name string
		b    fleetapi.BuildHostState
		want string
	}{
		{"asleep", fleetapi.BuildHostState{Name: "build-1", Asleep: true}, "○ build-1    asleep · wakes on demand"},
		{"waking", fleetapi.BuildHostState{Name: "build-1", Waking: true, Error: "no answer in 30s"}, "◐ build-1    waking"},
		{"up", fleetapi.BuildHostState{Name: "build-1", Reachable: true}, "✓ build-1    up"},
		{"image missing", fleetapi.BuildHostState{Name: "build-1", Reachable: true, Error: missing}, "✕ build-1    " + missing},
	} {
		if got := ansi.Strip(buildHostLine(th, tc.b)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := ansi.Strip(hostLoad(th, fleetapi.BuildHostLoad{Name: "build-1", Asleep: true}, 120)); !strings.Contains(got, fleetapi.AsleepNote) || strings.Contains(got, "▲") {
		t.Errorf("the compute view shows %q", got)
	}
	if got := ansi.Strip(hostLoad(th, fleetapi.BuildHostLoad{Name: "build-1", Error: missing}, 120)); !strings.Contains(got, missing) {
		t.Errorf("the compute view shows %q", got)
	}
}
