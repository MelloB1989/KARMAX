package devpods

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// stuckMachine is oneMachine whose devpods take a login and never answer.
type stuckMachine struct {
	*oneMachine
	asked chan string // the owner whose login hangs, once for each
}

func (d *stuckMachine) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	if strings.Contains(strings.Join(argv, " "), "login set") {
		d.asked <- argv[len(argv)-3] // the container
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return d.oneMachine.Run(ctx, argv, stdin)
}

func (d *stuckMachine) Stream(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) (target.Result, error) {
	return d.oneMachine.Stream(ctx, argv, stdin, stdout)
}

func adoptRig(t *testing.T, d interface {
	target.Runner
	target.Streamer
}) *Manager {
	m := &Manager{Config: Config{Exec: []string{"docker"}, Image: "i", Max: 9, PerAccount: 9, CPU: 1, CPUShare: 1, MemGB: 1, Processes: 64, DiskGB: 5},
		Docker: d, Awake: func(context.Context) bool { return true }, Rooms: func() []accounts.Account { return []accounts.Account{{Name: "a1", WeekRoom: 50}} },
		Login: func(a string) string { return "login of " + a }, Live: func(string) bool { return true }, Changed: func() {},
		Broker: access.New(time.Now, nil), Log: t.Logf}
	m.init()
	return m
}

// A devpod taken on after a restart whose login does not answer holds no other start, and its login ends in time.
func TestAdoptStuckLogin(t *testing.T) {
	was := adoptLoginMost
	adoptLoginMost = 200 * time.Millisecond
	defer func() { adoptLoginMost = was }()
	d := &stuckMachine{oneMachine: newOneMachine(), asked: make(chan string, 1)}
	d.runs[name("p1")], d.marks[name("p1")] = "p1", "a1"
	m := adoptRig(t, d)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan error, 1)
	began := time.Now()
	go func() { first <- m.adopt(ctx) }()
	<-d.asked // it is in the login of p1
	second := make(chan error, 1)
	go func() { second <- m.adopt(ctx) }()
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("the second adopt: %v", err)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("a start waits for the login of a devpod taken on")
	}
	select {
	case <-first:
		if took := time.Since(began); took > time.Second {
			t.Errorf("the login took %s", took)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the login of a devpod taken on has no time limit")
	}
}

// refusing is oneMachine whose ssh refuses an exec into one devpod.
type refusing struct {
	*oneMachine
	refuse string // a container
}

func (d *refusing) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	if d.refuse != "" && strings.Contains(strings.Join(argv, " "), " exec ") && strings.Contains(strings.Join(argv, " "), d.refuse) {
		return nil, errorString("ssh: connect to host 192.0.2.10 port 22: Connection refused")
	}
	return d.oneMachine.Run(ctx, argv, stdin)
}

func (d *refusing) Stream(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) (target.Result, error) {
	return d.oneMachine.Stream(ctx, argv, stdin, stdout)
}

type errorString string

func (e errorString) Error() string { return string(e) }

// A devpod that runs and does not answer an exec is not known to be a stray: it stays until one is sure.
func TestAdoptUnknownKeeps(t *testing.T) {
	d := &refusing{oneMachine: newOneMachine(), refuse: name("p2")}
	d.runs[name("p1")], d.marks[name("p1")] = "p1", "a1"
	d.runs[name("p2")], d.marks[name("p2")] = "p2", "a1"
	m := adoptRig(t, d)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.sync(ctx)
	if _, ok := d.runs[name("p2")]; !ok {
		t.Fatal("a devpod that did not answer was destroyed")
	}
	d.refuse = ""
	m.sync(ctx)
	m.mu.Lock()
	got := m.pods["p2"] != nil && m.pods["p1"] != nil
	m.mu.Unlock()
	if !got {
		t.Fatal("once they answer, both are taken on")
	}
	// A definite answer: one that is not marked is half made, and goes.
	d.runs[name("p3")] = "p3"
	m.sync(ctx)
	if _, ok := d.runs[name("p3")]; ok {
		t.Error("a devpod that nobody asked for and that has no mark stays")
	}
	m.mu.Lock()
	for _, p := range m.pods {
		if p.stop != nil {
			p.stop()
		}
	}
	m.mu.Unlock()
}
