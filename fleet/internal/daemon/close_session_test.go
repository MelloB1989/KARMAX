package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A lead that ended before fleetd saw its session: the close names it, and the conversation is kept where every other is.
func TestACloseNamesTheSessionFleetdNeverSaw(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const other = "1c2d3e4f-0000-4000-8000-000000000000"
	setup := func(state string) (*Fleet, *closeDesk) {
		f, d, _ := doneShop(t)
		d.set(func() { d.session, d.transcript, d.resumable = sid, doneTranscript, true })
		d.lose()
		p := projectNow(t, f)
		if p.LeadSession != "" {
			t.Fatalf("%+v", p)
		}
		p.State = state
		if err := f.db.PutProject(*p); err != nil {
			t.Fatal(err)
		}
		return f, d
	}
	in := fleetapi.ProjectClose{Outcome: "shipped", Merged: []string{}, LeadSession: sid}
	for _, state := range []string{ledger.ProjectActive, ledger.ProjectDone, ledger.ProjectCancelled} {
		f, _ := setup(state)
		s, err := f.CloseProject(ctx, "shop", in, t1)
		if err != nil || s.State != ledger.ProjectClosed || s.Note != "" || s.LeadSession != sid {
			t.Fatalf("%s: %+v %v", state, s, err)
		}
		a := archiveNow(t, f)
		if a.Session != sid || a.Ended.IsZero() || readFile(t, filepath.Join(a.Kept, "transcript.jsonl")) != doneTranscript {
			t.Fatalf("%s: %+v", state, a)
		}
		if c, err := f.LeadConversation("shop"); err != nil || len(c.Turns) == 0 {
			t.Fatalf("%s: the apps read %+v %v", state, c, err)
		}
	}

	refused := func(f *Fleet, in fleetapi.ProjectClose, want error, text string) {
		t.Helper()
		was := *projectNow(t, f)
		if _, err := f.CloseProject(ctx, "shop", in, t1); !errors.Is(err, want) || !strings.Contains(err.Error(), text) {
			t.Fatalf("%+v: %v", in, err)
		}
		if now := projectNow(t, f); now.State != was.State || now.LeadSession != was.LeadSession {
			t.Fatalf("a refused close changed %+v to %+v", was, *now)
		}
	}
	f, d := setup(ledger.ProjectActive)
	with := func(session string) fleetapi.ProjectClose {
		return fleetapi.ProjectClose{Outcome: "dropped", LeadSession: session}
	}
	refused(f, fleetapi.ProjectClose{LeadSession: sid}, ErrBadInput, "outcome")
	refused(f, with("../../etc/passwd"), ErrBadInput, "is no session id")
	refused(f, with(other), ErrBadInput, "has no transcript")
	d.set(func() { d.lookErr = errors.New("sudo hangs") })
	refused(f, with(sid), ErrConflict, "not known now")
	d.set(func() { d.lookErr = nil })
	if _, err := f.db.SetLeadSession("shop", other); err != nil {
		t.Fatal(err)
	}
	refused(f, with(sid), ErrConflict, "last seen in session "+other)

	f, _ = setup(ledger.ProjectActive)
	for _, state := range []string{ledger.ProjectActive, ledger.ProjectClosed, ledger.ProjectArchived} {
		if err := f.db.PutProject(ledger.Project{ID: "blog", Repo: "blog", PlanPath: "plan.md", Base: "main", State: state, Created: t0, Updated: t0}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.SetLeadSession("blog", sid); err != nil {
			t.Fatal(err)
		}
		refused(f, with(sid), ErrConflict, "is of project blog's lead")
	}
	f, d = setup(ledger.ProjectActive)
	if _, err := d.fakeDesk.Create(ctx, fleetapi.DeskCreate{Name: "mine", Label: "mine"}); err != nil {
		t.Fatal(err)
	}
	refused(f, with(sid), ErrConflict, "desk session mine runs")

	f, d, _ = doneShop(t) // its lead runs, and fleetd has not noted its session yet
	d.set(func() { d.session, d.transcript, d.resumable = sid, doneTranscript, true })
	refused(f, with(other), ErrConflict, "last seen in session "+sid)
	f.SetLeadDesk(nil)
	refused(f, with(sid), ErrConflict, "")
}
