package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// closedForReopen is doneShop closed at t1, with resumable as the desk says.
func closedForReopen(t *testing.T, resumable bool) (*Fleet, *closeDesk, string) {
	t.Helper()
	f, d, _ := doneShop(t)
	d.session, d.resumable, d.transcript = sid, resumable, doneTranscript
	old := strings.TrimSpace(readFile(t, filepath.Join(f.leadsDir(), "shop.token")))
	p, _ := f.db.Project("shop")
	if err := f.closeNow(context.Background(), *p, t1); err != nil {
		t.Fatal(err)
	}
	return f, d, old
}

func lastCreated(d *closeDesk) (name, dir, command string) {
	d.fakeDesk.mu.Lock()
	defer d.fakeDesk.mu.Unlock()
	c := d.created[len(d.created)-1]
	return c.Name, c.Dir, c.Command
}

func TestReopenResumesTheKeptConversation(t *testing.T) {
	t.Parallel()
	f, d, old := closedForReopen(t, true)
	t2 := t1.Add(time.Hour)
	s, err := f.ReopenProject(context.Background(), "shop", t2)
	f.Settle()
	if err != nil || s.State != "active" || s.Note != "conversation resumed" {
		t.Fatalf("%+v %v", s, err)
	}
	if name, dir, cmd := lastCreated(d); name != "lead-shop" || dir != "/code/shop" || cmd != "claude --model opus --resume "+sid {
		t.Fatalf("%s %s %s", name, dir, cmd)
	}
	tok := strings.TrimSpace(readFile(t, filepath.Join(f.leadsDir(), "shop.token")))
	if tok == old {
		t.Fatal("the token is not new")
	}
	if p, ok := f.LeadProject(tok); !ok || p != "shop" {
		t.Fatal("the new token is refused")
	}
	if _, ok := f.LeadProject(old); ok {
		t.Fatal("the old token is accepted")
	}
	if a, _ := f.db.LeadArchiveOf("shop"); !a.Reopened.Equal(t2) {
		t.Fatalf("%+v", a)
	}
	if told := d.toldLead(); len(told) == 0 || !strings.Contains(told[len(told)-1], "this is your conversation from before it closed, resumed") {
		t.Fatalf("%q", told)
	}
}

func TestReopenStartsAFreshLeadWhenItCannotResume(t *testing.T) {
	t.Parallel()
	f, d, _ := closedForReopen(t, false)
	s, err := f.ReopenProject(context.Background(), "shop", t1.Add(time.Hour))
	f.Settle()
	if err != nil || s.Note != "fresh lead: the conversation could not be resumed" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, _, cmd := lastCreated(d); cmd != "claude --model opus" {
		t.Fatal(cmd)
	}
	a, _ := f.db.LeadArchiveOf("shop")
	told := d.toldLead()
	if len(told) == 0 || !strings.Contains(told[len(told)-1], a.Kept) || !strings.Contains(told[len(told)-1], `"Done here."`) {
		t.Fatalf("%q", told)
	}
}

// Review Focus 3.
func TestAReopenedProjectGetsAFreshGrace(t *testing.T) {
	t.Parallel()
	f, _, _ := closedForReopen(t, true)
	t2 := t1.Add(time.Hour)
	if _, err := f.ReopenProject(context.Background(), "shop", t2); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	if p, _ := f.db.Project("shop"); !p.CloseAt.IsZero() || !p.ClosedAt.IsZero() {
		t.Fatalf("stale stamps: %+v", p)
	}
	f.closeCheck(context.Background(), "shop", t2)
	if p, _ := f.db.Project("shop"); p.State != "active" || !p.CloseAt.Equal(t2.Add(30*time.Minute)) {
		t.Fatalf("%+v", p)
	}
	f.closeCheck(context.Background(), "shop", t2.Add(29*time.Minute))
	if p, _ := f.db.Project("shop"); p.State != "active" {
		t.Fatalf("closed within its fresh grace: %+v", p)
	}
}

func TestReopenRefusesAProjectThatIsNotClosed(t *testing.T) {
	t.Parallel()
	f, _, _ := doneShop(t)
	if _, err := f.ReopenProject(context.Background(), "shop", t1); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "is not closed") {
		t.Fatal(err)
	}
	if _, err := f.ReopenProject(context.Background(), "nope", t1); !errors.Is(err, ErrNoTask) {
		t.Fatal(err)
	}
}

// Review: a reopen over a half-done close finishes the close first, and refuses while the old lead still runs.
func TestReopenFinishesAHalfDoneCloseFirst(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	d.session, d.resumable, d.transcript = sid, true, doneTranscript
	d.mu.Lock()
	d.endErr = errors.New("tmux: no server")
	d.mu.Unlock()
	if ok, err := f.db.CloseProject("shop", t1); !ok || err != nil {
		t.Fatal(ok, err)
	}
	d.fakeDesk.mu.Lock()
	creates := len(d.created)
	d.fakeDesk.mu.Unlock()
	if _, err := f.ReopenProject(context.Background(), "shop", t1.Add(time.Minute)); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "still closing") {
		t.Fatal(err)
	}
	d.fakeDesk.mu.Lock()
	n := len(d.created)
	d.fakeDesk.mu.Unlock()
	if p, _ := f.db.Project("shop"); n != creates || p.State != "closed" {
		t.Fatalf("a new lead beside the old one: %d creates, %+v", n-creates, p)
	}
	d.mu.Lock()
	d.endErr = nil
	d.mu.Unlock()
	if _, err := f.ReopenProject(context.Background(), "shop", t1.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	calls := d.callList()
	if i := slices.Index(calls, "end lead-shop"); i < 0 {
		t.Fatalf("the old lead was not ended first: %q", calls)
	}
}
