package daemon

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// stuckBox's look at the worktrees goes through look.
type stuckBox struct {
	*box
	look func(ctx context.Context) error
}

func (b *stuckBox) Worktrees(ctx context.Context) ([]agent.Worktree, error) { return nil, b.look(ctx) }

// rotating is a fleet whose agent-03 has a done task and an archive that
// goes through look.
func rotating(t *testing.T, look func(ctx context.Context) error) (*Fleet, *box) {
	t.Helper()
	f, boxes, _ := newFleet(t)
	b := boxes["agent-03"]
	b.transcript["s-agent-03"] = transcript
	if err := f.Assign(context.Background(), "agent-03", "T1", "operator", "", t0); err != nil {
		t.Fatal(err)
	}
	if err := f.Done("agent-03", "T1", "done", "", "", t0); err != nil {
		t.Fatal(err)
	}
	// From here on: Done looks at the worktrees too (syncBack).
	f.box = func(name string) Box {
		if name == "agent-03" {
			return &stuckBox{b, look}
		}
		return boxes[name]
	}
	return f, b
}

func TestAFailedRotationWaitsLongerEachTime(t *testing.T) {
	t.Parallel()
	var tried []int
	sec, fail := 0, true
	f, b := rotating(t, func(context.Context) error {
		tried = append(tried, sec)
		if fail {
			return errors.New("too slow")
		}
		return nil
	})
	tick := func() { f.tickOne(context.Background(), "agent-03", t0.Add(time.Duration(sec)*time.Second)) }
	for ; sec <= 36*60; sec += 30 {
		tick()
		if st := f.State("agent-03"); !st.Done || st.Task != "T1" {
			t.Fatalf("after %d s it no longer shows as rotating: %+v", sec, st)
		}
	}
	if want := []int{0, 60, 180, 420, 900, 1500, 2100}; !slices.Equal(tried, want) {
		t.Fatalf("tried at %v s, want %v", tried, want)
	}
	if slices.Contains(b.calls, "fresh") {
		t.Fatalf("rotated without an archive: %q", b.calls)
	}

	// Asked for by a person, it goes at once, and its success ends the wait.
	fail = false
	n := len(tried)
	if _, err := f.Rotate("agent-03", false, t0.Add(time.Duration(sec)*time.Second)); err != nil {
		t.Fatal(err)
	}
	tick()
	if len(tried) == n || !slices.Contains(b.calls, "fresh") {
		t.Fatalf("a person's rotate waited: tried %v, %q", tried, b.calls)
	}
	if len(f.archiveWaits.by) != 0 {
		t.Errorf("still waiting: %+v", f.archiveWaits.by)
	}
}

func TestARestartedAgentRotatesAtOnce(t *testing.T) {
	t.Parallel()
	tried := 0
	f, b := rotating(t, func(context.Context) error { tried++; return errors.New("too slow") })
	b.obs.Proc = "b0/7"
	f.tickOne(context.Background(), "agent-03", t0)
	f.tickOne(context.Background(), "agent-03", t0.Add(time.Second))
	if tried != 1 {
		t.Fatalf("tried %d times, want 1", tried)
	}
	b.obs.Proc = "b0/8"
	f.tickOne(context.Background(), "agent-03", t0.Add(2*time.Second))
	if tried != 2 {
		t.Fatalf("tried %d times after the restart, want 2", tried)
	}
}

// hereRunner runs a container's command here; like docker's client, it leaves
// the command running when its context ends.
type hereRunner struct{}

func (hereRunner) Run(ctx context.Context, argv []string, _ io.Reader) ([]byte, error) {
	cmd := exec.Command(argv[3], argv[4:]...) // after: docker exec <name>
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case err := <-done:
		return nil, err
	}
}

// The pile-up seen live: a look at the worktrees that never ends, cut off by
// every tick. Twenty ticks, a minute apart, start at most five.
func TestTwentyFailingTicksDoNotPileUp(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"timeout", "flock"} {
		if _, err := exec.LookPath(c); err != nil {
			t.Skip(c + " not installed (it is in the image)")
		}
	}
	dir := t.TempDir()
	c := target.Container{Exec: []string{"docker"}, Name: "agent-03", Runner: hereRunner{}}
	looks := 0
	f, _ := rotating(t, func(ctx context.Context) error {
		looks++
		ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		_, err := c.Read(ctx, filepath.Join(dir, "lock"), `echo x >> "$1/started"; while :; do sleep 0.1; done`, dir)
		return err
	})
	for i := range 20 {
		f.tickOne(context.Background(), "agent-03", t0.Add(time.Duration(i)*time.Minute))
	}
	b, err := os.ReadFile(filepath.Join(dir, "started"))
	if n := strings.Count(string(b), "x"); err != nil || n < 1 || n > 5 || looks > 5 {
		t.Fatalf("%d scripts started in %d looks (%v), want at most 5", n, looks, err)
	}
}
