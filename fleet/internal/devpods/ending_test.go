package devpods

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
)

// halting is oneMachine that stops in the middle of what has at in it.
type halting struct {
	*oneMachine
	at      map[string]chan error // what it says then, nil to go on
	reached chan string
	made    int
}

func (d *halting) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	all := strings.Join(argv, " ")
	if strings.Contains(all, " run -d ") {
		d.mu.Lock()
		d.made++
		d.mu.Unlock()
	}
	for at, say := range d.at {
		if strings.Contains(all, at) {
			d.reached <- at
			if err := <-say; err != nil {
				return nil, err
			}
		}
	}
	return d.oneMachine.Run(ctx, argv, stdin)
}

// A devpod whose end was decided is not lost before it is removed, takes no
// chat back, and gives on nothing that was handed over to it.
func TestADevpodThatEndsTakesNobodyBack(t *testing.T) {
	const rm = " rm -f -v "
	ctx := context.Background()
	for how, end := range map[string]func(t *testing.T, r *ownRig, d *halting){
		// Both are idle at once: the second one ends while the first is cleared.
		"both chats end at once": func(t *testing.T, r *ownRig, d *halting) {
			d.at[leaveScript] = make(chan error)
			first := make(chan error, 1)
			go func() { first <- r.End(ctx, "c-ann") }()
			<-d.reached
			if err := r.End(ctx, "c-two"); err != nil {
				t.Fatal(err)
			}
			d.at[leaveScript] <- nil
			if err := <-first; err != nil {
				t.Fatal(err)
			}
		},
		"nobody lives in it": func(t *testing.T, r *ownRig, d *halting) {
			r.Live = func(chat string) bool { return chat == "c-new" }
		},
	} {
		t.Run(how, func(t *testing.T) {
			d := &halting{oneMachine: newOneMachine(), at: map[string]chan error{}, reached: make(chan string, 9)}
			r := newOwnRig(t, d.oneMachine, accounts.Account{Name: "a1", WeekRoom: 9})
			r.Docker = d
			r.Broker.Owner = func(string) string { return "ann" }
			for _, chat := range []string{"c-ann", "c-two"} {
				r.Need(chat, "ann", r.now)
			}
			r.steps()
			r.on("ann", "a1")
			for _, chat := range []string{"c-ann", "c-two"} {
				if !r.Need(chat, "ann", r.now) {
					t.Fatalf("%s takes no turn", chat)
				}
			}

			d.at[rm] = make(chan error) // from here on: a start removes what was left before it, too

			file := filepath.Join(t.TempDir(), "backup")
			if err := os.WriteFile(file, []byte("a backup"), 0o600); err != nil {
				t.Fatal(err)
			}
			still := func(when string) {
				t.Helper()
				for _, chat := range []string{"c-ann", "c-two"} {
					if state, known := r.State(chat); state == "" || !known {
						t.Errorf("%s: %s is lost, and its devpod is there", when, chat)
					}
					if r.Need(chat, "ann", r.now) {
						t.Errorf("%s: %s has a turn in it", when, chat)
					}
					if err := r.Restore(chat, "ann", file, r.now); err != ErrThere {
						t.Errorf("%s: a backup of %s: %v", when, chat, err)
					}
				}
				if r.Need("c-new", "ann", r.now) {
					t.Errorf("%s: a new chat has a turn in it", when)
				}
			}
			next := func() {
				r.now = r.now.Add(time.Minute)
				r.step(ctx, r.now)
				<-d.reached // rm
			}
			end(t, r, d)
			if how != "nobody lives in it" { // there the step decides it
				still("before rm")
			}
			next()
			still("in rm")
			r.Live = func(string) bool { return true } // all have written
			d.at[rm] <- errors.New("the machine does not answer")
			r.wg.Wait()
			still("after an rm that failed")
			if err := r.End(ctx, "c-two"); err != nil {
				t.Error(err)
			}
			still("after one of them was ended")
			next()
			still("in the second rm")
			d.at[rm] <- nil
			r.wg.Wait()
			delete(d.at, rm)

			for _, chat := range []string{"c-ann", "c-two"} {
				if state, known := r.State(chat); state != "" || !known {
					t.Errorf("%s after rm: %q %v", chat, state, known)
				}
			}
			if !slices.ContainsFunc(r.Broker.Access("c-ann").Record, func(x api.Record) bool { return x.How == api.Ordered }) {
				t.Error("what was handed over was not taken back")
			}
			if err := r.Restore("c-ann", "ann", file, r.now); err != nil {
				t.Errorf("its backup after rm: %v", err)
			}
			r.steps()
			d.mu.Lock()
			made := d.made
			d.mu.Unlock()
			if made != 2 || !r.Need("c-ann", "ann", r.now) || !r.Need("c-new", "ann", r.now) {
				t.Errorf("%d devpods were made, not 2, or a chat takes no turn in the new one", made)
			}
		})
	}
}
