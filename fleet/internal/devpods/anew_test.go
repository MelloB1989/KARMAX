package devpods

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// breaking is oneMachine whose pipes can be broken, and whose start script says what a test sets.
type breaking struct {
	*oneMachine
	pipes  chan struct{} // one for each pipe that is opened
	broken chan struct{} // one breaks a pipe
	start  error
}

func (d *breaking) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	if d.start != nil && strings.Contains(strings.Join(argv, " "), startScript) {
		return nil, d.start
	}
	return d.oneMachine.Run(ctx, argv, stdin)
}

func (d *breaking) Stream(ctx context.Context, _ []string, _ io.Reader, _ io.Writer) (target.Result, error) {
	d.pipes <- struct{}{}
	select {
	case <-ctx.Done():
	case <-d.broken:
	}
	return target.Result{}, errors.New("the pipe broke")
}

type exits int

func (e exits) Error() string { return "it ended" }
func (e exits) ExitCode() int { return int(e) }

// A container that was started anew has nothing that was in its memory: its
// devpod is gone, and each chat in it is told. A pipe that breaks alone is not that.
func TestAContainerStartedAnewIsGone(t *testing.T) {
	wait := func(t *testing.T, what string, c chan struct{}) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(20 * time.Second):
			t.Fatal("it never came to this: ", what)
		}
	}
	for how, notice := range map[string]func(t *testing.T, r *ownRig, d *breaking){
		"the pipe breaks": func(t *testing.T, r *ownRig, d *breaking) {
			d.broken <- struct{}{}
			for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				r.mu.Lock()
				seen := r.pods["ann"].anew
				r.mu.Unlock()
				if seen {
					return
				} else if time.Now().After(end) {
					t.Fatal("it is not noticed")
				}
			}
		},
		"a turn finds no login": func(t *testing.T, r *ownRig, d *breaking) {
			d.start = exits(45)
			if err := r.Start(context.Background(), agentchat.Turn{Chat: "c-ann", ID: "1-1"}); err == nil || errors.Is(err, agentchat.ErrUnready) {
				t.Errorf("the turn's start: %v", err)
			}
		},
		"it gets another login": func(t *testing.T, r *ownRig, d *breaking) { r.Limited("c-ann", r.now.Add(time.Hour)) },
	} {
		t.Run(how, func(t *testing.T) {
			d := &breaking{oneMachine: newOneMachine(), pipes: make(chan struct{}, 9), broken: make(chan struct{})}
			r := newOwnRig(t, d.oneMachine, accounts.Account{Name: "a1", WeekRoom: 9}, accounts.Account{Name: "a2", WeekRoom: 8})
			r.Docker = d
			for _, chat := range []string{"c-ann", "c-two"} {
				r.Need(chat, "ann", r.now)
			}
			r.steps()
			r.on("ann", "a1")
			wait(t, "a pipe", d.pipes)

			d.broken <- struct{}{} // alone
			wait(t, "a new pipe", d.pipes)
			r.steps()
			r.on("ann", "a1")

			d.mu.Lock()
			delete(d.marks, name("ann"))
			d.mu.Unlock()
			notice(t, r, d)
			r.Need("c-ann", "ann", r.now)
			r.steps()
			if l, err := r.list(context.Background()); err != nil || len(l) != 0 {
				t.Errorf("left: %v %v", l, err)
			}
			for _, chat := range []string{"c-ann", "c-two"} {
				state, known := r.State(chat)
				if _, why := r.Place(chat); state != "" || !known || !strings.Contains(why, "started anew") {
					t.Errorf("%s: state %q, known %v, why %q", chat, state, known, why)
				}
			}
			r.Need("c-ann", "ann", r.now) // the next one is whole
			r.steps()
			if state, _ := r.State("c-ann"); state != devpods.Running {
				t.Errorf("the next devpod: %q", state)
			}
		})
	}
}
