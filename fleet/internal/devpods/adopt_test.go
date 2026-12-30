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
