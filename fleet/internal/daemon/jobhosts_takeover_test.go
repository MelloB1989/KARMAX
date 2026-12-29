package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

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

// The ledger has the mark before docker is called, and docker is not called without it.
func TestDockerGetsACommandOnlyAfterTheMark(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, nil)
	d, ctx, calls := &dockerHosts{f}, context.Background(), filepath.Join(t.TempDir(), "calls")
	p := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho \"$*\" >>"+calls+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.cfg.Compute.StartTimeout = time.Minute
	h, j := sched.Host{Name: "build-1", Exec: []string{p}}, sched.Job{ID: "j-1", Agent: "agent-03", Cmd: []string{"make"}, Ask: sched.Ask{CPU: 1, MemMB: 512, Timeout: time.Hour}}
	asked := 0
	mark := func(err error) func() error {
		return func() error {
			asked++
			if b, _ := os.ReadFile(calls); strings.Contains(string(b), "make") {
				t.Errorf("docker had it before the mark: %s", b)
			}
			return err
		}
	}
	if err := d.Start(ctx, h, f.schedConfig(), j, "fleet-image", nil, nil, mark(errors.New("the disk is full"))); err == nil {
		t.Error("started without the mark")
	}
	if b, err := os.ReadFile(calls); err == nil {
		t.Errorf("docker was called: %s", b)
	}
	if err := d.Start(ctx, h, f.schedConfig(), j, "fleet-image", nil, nil, mark(nil)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(calls); asked != 2 || !strings.Contains(string(b), "make") {
		t.Errorf("%d marks, docker got %q", asked, b)
	}
}
