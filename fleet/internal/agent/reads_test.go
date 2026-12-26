package agent

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/target"
)

type gatedRunner struct {
	calls   atomic.Int32
	started chan struct{}
	open    chan struct{}
}

func (g *gatedRunner) Run(context.Context, []string, io.Reader) ([]byte, error) {
	if g.calls.Add(1) == 1 {
		close(g.started)
	}
	<-g.open
	return []byte(`{"path":"/work/wt/a","dirty":0,"unpushed":0,"used_by":[1]}` + "\n" +
		`{"path":"/work/wt/b","dirty":0,"unpushed":0,"used_by":[2]}` + "\n"), nil
}

// Two slots that look at the same time read the container once, and each sees
// the other's worktree as its sibling's.
func TestSlotsShareOneLookAtTheirWorktrees(t *testing.T) {
	t.Parallel()
	g := &gatedRunner{started: make(chan struct{}), open: make(chan struct{})}
	reads := &Reads{}
	c := target.Container{Exec: []string{"docker"}, Name: "agent-03", Runner: g}
	slots := []*Agent{{Name: "agent-03", C: c, Reads: reads}, {Name: "agent-03:2", Slot: 2, C: c, Reads: reads}}
	got := make([][]Worktree, 2)
	var wg sync.WaitGroup
	look := func(i int) {
		defer wg.Done()
		var err error
		if got[i], err = slots[i].Worktrees(context.Background()); err != nil {
			t.Error(err)
		}
	}
	wg.Add(2)
	go look(0)
	<-g.started
	go look(1)
	time.Sleep(100 * time.Millisecond) // slot 2 is waiting by now
	close(g.open)
	wg.Wait()
	if n := g.calls.Load(); n != 1 {
		t.Errorf("%d reads, want 1", n)
	}
	for i, want := range [][2]int{{0, 2}, {1, 0}} {
		if len(got[i]) != 2 || got[i][0].UsedBySlot != want[0] || got[i][1].UsedBySlot != want[1] {
			t.Errorf("slot %d: %+v, want used by %v", i+1, got[i], want)
		}
	}
	if _, err := slots[0].Worktrees(context.Background()); err != nil || g.calls.Load() != 2 {
		t.Errorf("a later look is a new read: %d reads, %v", g.calls.Load(), err)
	}
}
