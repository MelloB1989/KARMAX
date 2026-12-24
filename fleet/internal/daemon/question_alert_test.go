package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

type askDesk struct {
	s    fleetapi.DeskSession
	more []fleetapi.DeskSession
	err  error
}

func (d *askDesk) List(context.Context, int) (fleetapi.DeskList, error) {
	return fleetapi.DeskList{Sessions: append([]fleetapi.DeskSession{{Name: "idle"}, d.s}, d.more...)}, d.err
}

type failingNotifier struct {
	n   int
	err error
}

func (f *failingNotifier) Notify(context.Context, string) error { f.n++; return f.err }

func TestAQuestionLeftOpenIsToldOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, _, out := newFleet(t)
	d := &askDesk{s: fleetapi.DeskSession{Name: "api", Label: "Shop API", AskedAt: t0, Title: "Drop the users table?",
		Note: &fleetapi.DeskNote{Kind: fleetapi.NoteNeeds, Text: "Drop the users table?", At: t0}}}
	look := func(f *Fleet, after time.Duration, want int) {
		t.Helper()
		f.alertQuestions(ctx, d, t0.Add(after))
		if len(out.alerts) != want {
			t.Fatalf("after %s: %q, want %d", after, out.alerts, want)
		}
	}
	look(f, 5*time.Minute-time.Second, 0)
	look(f, 5*time.Minute, 1)
	if a := out.alerts[0]; !strings.Contains(a, "Shop API") || strings.Contains(a, "users") {
		t.Errorf("alert %q: the label, and nothing of the question", a)
	}
	look(f, time.Hour, 1)

	fresh, _, _ := newFleet(t) // fleetd restarted: only the ledger remembers
	fresh.db, fresh.notify = f.db, f.notify
	look(fresh, 2*time.Hour, 1)

	d.s.AskedAt = t0.Add(3*time.Hour + 200*time.Millisecond) // answered, and the next one asked at once
	look(fresh, 3*time.Hour+time.Minute, 1)
	look(fresh, 3*time.Hour+6*time.Minute, 2)

	d.s.AskedAt = t0.Add(4 * time.Hour)
	look(fresh, 4*time.Hour+4*time.Minute, 2)
	d.s.AskedAt = time.Time{} // answered in time
	look(fresh, 5*time.Hour, 2)
}

func TestNoQuestionIsToldWhenTurnedOff(t *testing.T) {
	t.Parallel()
	f, _, out := newFleet(t)
	off := config.Wait(0)
	f.cfg.Desk.QuestionAlert = &off
	d := &askDesk{s: fleetapi.DeskSession{Name: "api", AskedAt: t0}}
	f.alertQuestions(context.Background(), d, t0.Add(24*time.Hour))
	f.WatchQuestions(context.Background(), d) // returns at once
	if len(out.alerts) != 0 {
		t.Errorf("alerts %q", out.alerts)
	}
}

func TestAQuestionThatCouldNotBeToldIsTriedAgainLater(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	d := &askDesk{s: fleetapi.DeskSession{Name: "api", AskedAt: t0}}
	bad := &failingNotifier{err: errors.New("KARMAX: 502 Bad Gateway")}
	f.notify = bad
	var at []time.Duration
	const m = time.Minute
	for _, after := range []time.Duration{5 * m, 5*m + questionLook, 6*m - questionLook, 6 * m, 7 * m, 11*m - questionLook, 11 * m, 12 * m, 41*m - questionLook, 41 * m, 42 * m, 72 * m, 180 * m} {
		n := bad.n
		if f.alertQuestions(context.Background(), d, t0.Add(after)); bad.n > n {
			at = append(at, after)
		}
	}
	if want := []time.Duration{5 * time.Minute, 6 * time.Minute, 11 * time.Minute, 41 * time.Minute}; !slices.Equal(at, want) {
		t.Errorf("tried at %v, want %v", at, want)
	}
	d.s.AskedAt = t0.Add(4 * time.Hour)
	n := bad.n
	if f.alertQuestions(context.Background(), d, t0.Add(4*time.Hour+5*time.Minute)); bad.n != n+1 {
		t.Error("the next question is not tried")
	}
}

// A push whose answer never came may have arrived: it is not sent twice. One that never connected did not.
func TestAPushThatMayHaveArrivedIsNotRepeated(t *testing.T) {
	t.Parallel()
	timeout := &url.Error{Op: "Post", URL: "http://192.0.2.1", Err: context.DeadlineExceeded}
	dial := &url.Error{Op: "Post", URL: "http://192.0.2.1", Err: &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}}
	for _, c := range []struct {
		err  error
		want int
	}{{timeout, 1}, {dial, 2}} {
		f, _, _ := newFleet(t)
		bad := &failingNotifier{err: fmt.Errorf("app.push: %w", c.err)}
		f.notify = bad
		d := &askDesk{s: fleetapi.DeskSession{Name: "api", AskedAt: t0}}
		f.alertQuestions(context.Background(), d, t0.Add(5*time.Minute))
		f.alertQuestions(context.Background(), d, t0.Add(6*time.Minute))
		if bad.n != c.want {
			t.Errorf("%v: sent %d times, want %d", c.err, bad.n, c.want)
		}
	}
}

func TestQuestionsOpenTogetherAreOnePush(t *testing.T) {
	t.Parallel()
	f, _, out := newFleet(t)
	d := &askDesk{s: fleetapi.DeskSession{Name: "api", Label: "Shop API", AskedAt: t0}, more: []fleetapi.DeskSession{{Name: "web", AskedAt: t0.Add(time.Second)}, {Name: "late", AskedAt: t0.Add(4 * time.Minute)}}}
	f.alertQuestions(context.Background(), d, t0.Add(6*time.Minute))
	if len(out.alerts) != 1 || !strings.Contains(out.alerts[0], "Shop API") || !strings.Contains(out.alerts[0], "desk:web") || strings.Contains(out.alerts[0], "late") {
		t.Errorf("alerts %q", out.alerts)
	}
	if f.alertQuestions(context.Background(), d, t0.Add(10*time.Minute)); len(out.alerts) != 2 || !strings.Contains(out.alerts[1], "late") || strings.Contains(out.alerts[1], "web") {
		t.Errorf("alerts %q", out.alerts)
	}
}
