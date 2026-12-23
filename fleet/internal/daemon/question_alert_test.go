package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

type askDesk struct {
	s   fleetapi.DeskSession
	err error
}

func (d *askDesk) List(context.Context, int) (fleetapi.DeskList, error) {
	return fleetapi.DeskList{Sessions: []fleetapi.DeskSession{{Name: "idle"}, d.s}}, d.err
}

type failingNotifier struct{ n int }

func (f *failingNotifier) Notify(context.Context, string) error { f.n++; return errors.New("offline") }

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

func TestAQuestionThatCouldNotBeToldIsTriedAgain(t *testing.T) {
	t.Parallel()
	f, _, out := newFleet(t)
	d := &askDesk{s: fleetapi.DeskSession{Name: "api", AskedAt: t0}}
	good, bad := f.notify, &failingNotifier{}
	f.notify = bad
	f.alertQuestions(context.Background(), d, t0.Add(6*time.Minute))
	f.notify = good
	f.alertQuestions(context.Background(), d, t0.Add(7*time.Minute))
	if bad.n != 1 || len(out.alerts) != 1 {
		t.Errorf("tried %d, alerts %q", bad.n, out.alerts)
	}
}
