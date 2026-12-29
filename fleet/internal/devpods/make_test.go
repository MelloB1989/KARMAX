package devpods

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// failing is a docker on which the commands that have fail in them do not work.
type failing struct {
	fail string
	laid int // backups laid out
}

func (d *failing) Run(_ context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	all := strings.Join(argv, " ")
	if d.fail != "" && strings.Contains(all, d.fail) {
		return nil, errors.New("it does not work")
	}
	if strings.Contains(all, "Lays out a backup") {
		if b, _ := io.ReadAll(stdin); string(b) == "a backup" {
			d.laid++
		}
	}
	if strings.Contains(all, "network inspect -f") {
		return []byte("devpods0 false"), nil
	}
	return nil, nil
}

func (d *failing) Stream(ctx context.Context, _ []string, _ io.Reader, _ io.Writer) (target.Result, error) {
	<-ctx.Done()
	return target.Result{}, ctx.Err()
}

// Whatever step fails, the backup is there for the next try, and is gone after the one that worked.
func TestAFailedStartKeepsTheBackup(t *testing.T) {
	for _, step := range []string{"net.nft", " run -d ", "login set", "Lays out a backup", "/run/devpod/account.part"} {
		fail := step
		if step == "net.nft" {
			fail = "/usr/sbin/nft"
		}
		file := filepath.Join(t.TempDir(), "backup")
		if err := os.WriteFile(file, []byte("a backup"), 0o600); err != nil {
			t.Fatal(err)
		}
		d := &failing{fail: fail}
		m := &Manager{Config: Config{Exec: []string{"docker"}, Image: "i"}, Docker: d, Awake: func(context.Context) bool { return true },
			Login: func(string) string { return "login" }, Changed: func() {}, Broker: access.New(time.Now, nil), Log: t.Logf}
		m.init()
		p := &pod{chat: "c", owner: "ada", account: "a1", backup: file}
		m.pods["c"] = p
		if err := m.make(context.Background(), p); err == nil {
			t.Errorf("%s: it was made", step)
		}
		if _, err := os.Stat(file); err != nil || p.backup != file {
			t.Errorf("%s failed: the backup is lost: %q %v", step, p.backup, err)
		}
		d.fail, d.laid = "", 0
		if err := m.make(context.Background(), p); err != nil || d.laid != 1 {
			t.Errorf("%s: the next try: %v, %d laid out", step, err, d.laid)
		}
		if _, err := os.Stat(file); err == nil || p.backup != "" {
			t.Errorf("%s: the backup is still with fleetd", step)
		}
		p.stop()
	}
}

// A devpod whose account ran out takes no turn, however often it is asked for, before it has another login.
func TestNoTurnOnAnAccountThatRanOut(t *testing.T) {
	now := time.Now()
	rooms := []accounts.Account{{Name: "a1", WeekRoom: 9}}
	m := &Manager{Config: Config{Exec: []string{"docker"}, Max: 1, PerAccount: 2}, Docker: &failing{}, Rooms: func() []accounts.Account { return rooms },
		Login: func(a string) string { return a }, Live: func(string) bool { return true }, Changed: func() {}, Broker: access.New(time.Now, nil), Log: t.Logf}
	m.init()
	m.adopted, m.synced = true, now
	m.pods["c"] = &pod{chat: "c", owner: "ada", account: "a1", state: devpods.Running, since: now, last: now}
	if !m.Need("c", "ada", now) {
		t.Fatal("it takes no turn")
	}
	m.Limited("c", now)
	for i := range 3 {
		if m.Need("c", "ada", now) {
			t.Fatalf("asked %d times it takes a turn on the account that ran out", i+1)
		}
		m.step(context.Background(), now)
		m.wg.Wait()
	}
	if place, _ := m.Place("c"); place != 1 {
		t.Errorf("place %d", place)
	}
	rooms = append(rooms, accounts.Account{Name: "a2", WeekRoom: 1})
	m.step(context.Background(), now)
	m.wg.Wait()
	if !m.Need("c", "ada", now) || m.pods["c"].account != "a2" {
		t.Errorf("on %q", m.pods["c"].account)
	}
}
