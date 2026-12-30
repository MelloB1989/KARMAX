package devpods

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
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

// slowMark is oneMachine whose first pipe breaks at once, and whose mark is
// written while a read of it, begun before, is on its way.
type slowMark struct {
	*oneMachine
	read, wrote, answered chan struct{}
	piped                 bool
}

func (d *slowMark) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	all := strings.Join(argv, " ")
	if strings.Contains(all, "/run/devpod/account.part") {
		select {
		case <-d.read:
		case <-time.After(10 * time.Second):
		}
		defer close(d.wrote)
	}
	b, err := d.oneMachine.Run(ctx, argv, stdin)
	if strings.Contains(all, markedScript) {
		select {
		case <-d.wrote:
		default:
			close(d.read)
			<-d.wrote
			time.Sleep(300 * time.Millisecond) // the devpod runs by then
			defer close(d.answered)
		}
	}
	return b, err
}

func (d *slowMark) Stream(ctx context.Context, _ []string, _ io.Reader, _ io.Writer) (target.Result, error) {
	d.mu.Lock()
	first := !d.piped
	d.piped = true
	d.mu.Unlock()
	if !first {
		<-ctx.Done()
	}
	return target.Result{}, errors.New("the pipe broke")
}

func TestADevpodThatIsBeingMadeIsNotStartedAnew(t *testing.T) {
	d := &slowMark{oneMachine: newOneMachine(), read: make(chan struct{}), wrote: make(chan struct{}), answered: make(chan struct{})}
	r := newOwnRig(t, d.oneMachine, accounts.Account{Name: "a1", WeekRoom: 9})
	r.Docker = d
	r.Need("c-ann", "ann", r.now)
	r.steps()
	select {
	case <-d.answered:
	case <-time.After(20 * time.Second):
		t.Fatal("no mark was read while it was made")
	}
	time.Sleep(100 * time.Millisecond) // what was read is looked at
	r.steps()
	r.mu.Lock()
	defer r.mu.Unlock()
	if p := r.pods["ann"]; p == nil || p.anew || p.ending || p.state != devpods.Running {
		t.Errorf("it is taken as started anew: %+v, %q", p, r.why["c-ann"])
	}
}

// oneBadRead is oneMachine on which one read of a mark fails.
type oneBadRead struct {
	*oneMachine
	bad atomic.Bool
}

func (d *oneBadRead) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	if strings.Contains(strings.Join(argv, " "), markedScript) && d.bad.CompareAndSwap(true, false) {
		return nil, errors.New("signal: killed")
	}
	return d.oneMachine.Run(ctx, argv, stdin)
}

func TestAnotherLoginDoesNotHideAStartAnew(t *testing.T) {
	d := &oneBadRead{oneMachine: newOneMachine()}
	r := newOwnRig(t, d.oneMachine, accounts.Account{Name: "a1", WeekRoom: 9}, accounts.Account{Name: "a2", WeekRoom: 8})
	r.Docker = d
	r.Need("c-ann", "ann", r.now)
	r.steps()
	r.on("ann", "a1")
	d.mu.Lock()
	delete(d.marks, name("ann"))
	d.mu.Unlock()
	d.bad.Store(true)
	r.Limited("c-ann", r.now.Add(time.Hour))
	r.Need("c-ann", "ann", r.now)
	r.steps()
	if d.bad.Load() {
		t.Fatal("no read failed")
	}
	if state, known := r.State("c-ann"); state != "" || !known {
		t.Errorf("it lives on: %q", state)
	}
}

// A mark that cannot be read is not one that is not there.
func TestAMarkThatCannotBeRead(t *testing.T) {
	file := filepath.Join(t.TempDir(), "account")
	read := func() (string, error) {
		b, err := exec.Command("sh", "-c", strings.ReplaceAll(markedScript, "/run/devpod/account", file)).Output()
		return string(b), err
	}
	if got, err := read(); got != "" || err != nil {
		t.Errorf("none: %q %v", got, err)
	}
	if err := os.WriteFile(file, []byte("a1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := read(); got != "a1" || err != nil {
		t.Errorf("one: %q %v", got, err)
	}
	if err := errors.Join(os.Remove(file), os.Mkdir(file, 0o700)); err != nil { // cat fails on it, for root too
		t.Fatal(err)
	}
	if got, err := read(); err == nil {
		t.Errorf("cat failed, and it said %q", got)
	}
}
