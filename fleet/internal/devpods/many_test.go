package devpods

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// slowMachine is oneMachine over ssh: each docker command takes a while, and
// it counts how many run at once and how often the devpods were listed.
type slowMachine struct {
	*oneMachine
	now, most, lists atomic.Int32
}

func (d *slowMachine) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	if n := d.now.Add(1); n > d.most.Load() {
		d.most.Store(n) // a race between two at the top costs one, not the order of size
	}
	defer d.now.Add(-1)
	if all := strings.Join(argv, " "); strings.Contains(all, " ps -a ") && !strings.Contains(all, "--size") {
		d.lists.Add(1) // adopt's: sync asks with --size
	}
	time.Sleep(5 * time.Millisecond)
	return d.oneMachine.Run(ctx, argv, stdin)
}

func (d *slowMachine) Stream(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) (target.Result, error) {
	return d.oneMachine.Stream(ctx, argv, stdin, stdout)
}

// 25 people at once: those that asked while the machine slept all start after
// one wake, and a fleetd started anew takes on the 25 that run, looking once.
func TestTwentyFiveAtOnce(t *testing.T) {
	const people = 25
	d := &slowMachine{oneMachine: newOneMachine()}
	var rooms []accounts.Account
	for i := range (people + 1) / 2 {
		rooms = append(rooms, accounts.Account{Name: fmt.Sprintf("a%d", i+1), WeekRoom: 50})
	}
	manager := func(awake func(context.Context) bool) *Manager {
		m := &Manager{Config: Config{Exec: []string{"docker"}, Image: "i", Max: people, PerAccount: 2, CPU: 1, CPUShare: 1, MemGB: 1, Processes: 64, DiskGB: 5},
			Docker: d, Awake: awake, Rooms: func() []accounts.Account { return rooms }, Login: func(a string) string { return "login of " + a },
			Live: func(string) bool { return true }, Changed: func() {}, Broker: access.New(time.Now, nil), Log: t.Logf}
		m.init()
		m.synced = time.Now() // no sync in these steps: the starts alone look for what runs
		return m
	}
	ask := func(m *Manager, now time.Time) {
		for i := range people {
			m.Need(fmt.Sprintf("c-p%d", i), fmt.Sprintf("p%d", i), now)
		}
	}
	running := func(m *Manager) (n int) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, p := range m.pods {
			if p.state == devpods.Running {
				n++
			}
		}
		return n
	}
	stop := func(m *Manager) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, p := range m.pods {
			if p.stop != nil {
				p.stop()
			}
		}
	}

	woken := make(chan struct{})
	var waited sync.WaitGroup
	waited.Add(people)
	m := manager(func(ctx context.Context) bool {
		waited.Done()
		<-woken
		return true
	})
	now := time.Now()
	ask(m, now)
	m.step(context.Background(), now)
	waited.Wait() // all 25 wait for the one machine
	close(woken)
	m.wg.Wait()
	if n := running(m); n != people {
		t.Fatalf("after one wake %d of %d run", n, people)
	}
	for i := range people {
		if _, why := m.Place(fmt.Sprintf("c-p%d", i)); why != "" {
			t.Errorf("p%d: %s", i, why)
		}
	}
	t.Logf("a wake: %d docker commands at once at most, the devpods listed %d times", d.most.Load(), d.lists.Load())
	stop(m)

	d.most.Store(0)
	d.lists.Store(0)
	m = manager(func(context.Context) bool { return true })
	now = time.Now()
	ask(m, now)
	m.step(context.Background(), now)
	m.wg.Wait()
	defer stop(m)
	if n := running(m); n != people {
		t.Fatalf("a fleetd started anew has %d of %d", n, people)
	}
	for owner, got := range d.given {
		if len(got) != 2 {
			t.Errorf("%s was given %d logins, not one at its start and one when it was taken on", owner, len(got))
		}
	}
	// Each start that looks for itself runs 1 + 2 x 25 docker commands, one after another.
	if n := d.lists.Load(); n != 1 {
		t.Errorf("the 25 that run were looked for %d times, not once", n)
	}
	t.Logf("a restart: %d docker commands at once at most", d.most.Load())
}
