package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// What docker says decides whether a command is run again: only a clear no lets it.
func TestWhatDockerSaysOfAJobLeftBehind(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, nil)
	d := &dockerHosts{f}
	ctx := context.Background()
	docker := func(t *testing.T, cases string) sched.Host {
		p := filepath.Join(t.TempDir(), "docker")
		if err := os.WriteFile(p, []byte("#!/bin/sh\ncase $1 in\n"+cases+"\nesac\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return sched.Host{Name: "build-1", Exec: []string{p}}
	}
	const gone, none = "inspect) echo 'Error: No such object: x' >&2; exit 1 ;;", "run) echo ;;"
	for name, c := range map[string]struct {
		docker string
		begun  bool
		fails  bool
	}{
		"no container, no record":       {gone + none, false, false},
		"no container, a record":        {gone + "run) echo 0 ;;", true, false},
		"no container, record not read": {gone + "run) echo 'Cannot connect' >&2; exit 125 ;;", false, true},
		"it runs":                       {"inspect) echo running 0 ;;", true, false},
		"it has ended":                  {"inspect) echo exited 3 ;;", true, false},
		"created, and removed":          {"inspect) echo created 0 ;; rm) [ $# = 2 ] || exit 9 ;;" + none, false, false},
		"created, and started since":    {"inspect) echo created 0 ;; rm) echo 'cannot remove a running container' >&2; exit 1 ;;", false, true},
		"docker does not answer":        {"inspect) echo 'Cannot connect' >&2; exit 1 ;;", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if begun, err := d.Begun(ctx, docker(t, c.docker), f.schedConfig(), "j-1"); begun != c.begun || (err != nil) != c.fails {
				t.Errorf("begun %v, %v", begun, err)
			}
		})
	}
	t.Run("the record", func(t *testing.T) {
		t.Parallel()
		if code, ok, err := d.Recorded(ctx, docker(t, "run) echo 7 ;;"), f.schedConfig(), "j-1"); code != 7 || !ok || err != nil {
			t.Errorf("%d %v %v", code, ok, err)
		}
		if _, ok, err := d.Recorded(ctx, docker(t, "run) echo what ;;"), f.schedConfig(), "j-1"); ok || err == nil {
			t.Errorf("%v %v", ok, err)
		}
	})
	t.Run("stop", func(t *testing.T) {
		t.Parallel()
		for say, want := range map[string][2]bool{
			"kill) ;;": {true, false},
			"kill) echo 'container x is not running' >&2; exit 1 ;;": {false, false},
			"kill) echo 'Cannot connect' >&2; exit 1 ;;":             {false, true},
		} {
			if stopped, err := d.Stop(ctx, docker(t, say), "j-1"); stopped != want[0] || (err != nil) != want[1] {
				t.Errorf("%s: %v %v", say, stopped, err)
			}
		}
	})
}
