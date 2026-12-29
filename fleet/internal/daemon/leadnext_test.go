package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// leadHears looks every minute from the one to the other, and is when the lead was told something with words in it.
func leadHears(t *testing.T, f *Fleet, d *idleDesk, p ledger.Project, words string, from, to int) (at []int, texts []string) {
	t.Helper()
	for m := from; m <= to; m++ {
		n := len(d.toldLead())
		f.nudgeLead(t.Context(), p, after(m))
		f.tellOpenRequests(t.Context(), p, after(m))
		for _, s := range d.toldLead()[n:] {
			if strings.Contains(s, words) {
				at, texts = append(at, m), append(texts, s)
			}
		}
	}
	return at, texts
}

// restingFleet is idleFleet whose first task is closed: no agent has anything of the project's.
func restingFleet(t *testing.T, states map[string]string) (*Fleet, *idleDesk, ledger.Project) {
	t.Helper()
	f, d, _, p := idleFleet(t)
	if err := f.db.CloseTask("T1", after(0), "done", "", ""); err != nil {
		t.Fatal(err)
	}
	for id, s := range states {
		if err := f.db.UpdatePlanTask(p.ID, id, ledger.PlanTaskUpdate{State: ptr(s)}, after(0)); err != nil {
			t.Fatal(err)
		}
	}
	return f, d, p
}

func leadRequests(t *testing.T, f *Fleet, p ledger.Project, holds []string, m int) int64 {
	t.Helper()
	id, _, err := f.db.AddRequest(ledger.Request{Asker: p.Lead, Project: p.ID, Kind: fleetapi.RequestQuestion, Title: "Blue?", Authority: "fleet", Created: after(m),
		Deadline: after(100000), State: ledger.RequestOpen, Holds: holds, People: []ledger.RequestPerson{{Login: "ada@example.com", Name: "Ada", At: after(m)}}}, 0, "question", after(m))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

const nextWords, partWords, openWords = "what is the next step?", "these parts do not", "have not answered these requests"

func TestALeadAtRestIsAskedForTheNextStepAndOnceMore(t *testing.T) {
	t.Parallel()
	f, d, p := restingFleet(t, map[string]string{"count-chars": ledger.PlanParked, "stopwords": ledger.PlanMerged})
	at, texts := leadHears(t, f, d, p, nextWords, 0, 300)
	if !slices.Equal(at, []int{1, 16}) {
		t.Fatalf("told at %v: %q", at, texts)
	}
	if !strings.Contains(texts[0], "plan task count-chars is parked") || strings.Contains(texts[0], "wc-flags") {
		t.Errorf("%q", texts[0])
	}
	// Another state of the project is another question.
	if err := f.db.UpdatePlanTask(p.ID, "count-chars", ledger.PlanTaskUpdate{State: ptr(ledger.PlanBlocked)}, after(301)); err != nil {
		t.Fatal(err)
	}
	if at, _ := leadHears(t, f, d, p, nextWords, 301, 400); !slices.Equal(at, []int{301, 316}) {
		t.Errorf("then told at %v", at)
	}
}

func TestALeadThatWaitsOnAPersonIsToldWhatDoesNot(t *testing.T) {
	t.Parallel()
	parked := map[string]string{"count-chars": ledger.PlanParked, "stopwords": ledger.PlanParked}
	f, d, p := restingFleet(t, parked)
	leadRequests(t, f, p, []string{"count-chars"}, 0)
	at, texts := leadHears(t, f, d, p, partWords, 0, 200)
	if !slices.Equal(at, []int{1, 16}) || !strings.Contains(texts[0], "plan task stopwords is parked") || strings.Contains(texts[0], "count-chars") {
		t.Errorf("told at %v: %q", at, texts)
	}
	// With nothing else open it hears nothing but once a day what is not answered.
	f, d, p = restingFleet(t, map[string]string{"count-chars": ledger.PlanParked, "stopwords": ledger.PlanMerged})
	id := leadRequests(t, f, p, []string{"count-chars"}, 0)
	for _, words := range []string{partWords, nextWords} {
		if at, texts := leadHears(t, f, d, p, words, 0, 100); len(at) != 0 {
			t.Errorf("told at %v: %q", at, texts)
		}
	}
	at, texts = leadHears(t, f, d, p, openWords, 101, 3*24*60) // from 12:00: 4 hours later, and then each morning
	if len(at) < 3 || len(at) > 4 || at[0] != 240 || !strings.Contains(texts[0], "Blue?") || !strings.Contains(texts[0], "since 8 Oct") || !strings.Contains(texts[0], "it holds count-chars") || !strings.Contains(texts[0], "--to <role|person>") {
		t.Errorf("told at %v: %q", at, texts)
	}
	for _, m := range at {
		if !f.cfg.Requests.Awake(after(m)) {
			t.Errorf("told at night, at %d", m)
		}
	}
	if _, err := f.db.CloseRequest(id, ledger.RequestAnswered, ledger.RequestAnswer{By: "ada@example.com"}, false, after(3*24*60)); err != nil {
		t.Fatal(err)
	}
	if at, _ := leadHears(t, f, d, p, openWords, 3*24*60, 5*24*60); len(at) != 0 {
		t.Errorf("told at %v after the answer", at)
	}
}

// One open question silences what hangs on it, and nothing else.
func TestAnOpenQuestionDoesNotSilenceReadyTasks(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		holds []string
		want  []string
	}{
		"it names no task": {nil, []string{"count-chars", "stopwords"}},
		"it holds one":     {[]string{"count-chars"}, []string{"stopwords"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, d, p := restingFleet(t, map[string]string{"count-chars": ledger.PlanReady, "stopwords": ledger.PlanReady})
			f.cfg.Projects.AutoDispatch = ptr(false)
			for _, n := range f.cfg.WorkerNames() {
				set(f, n, func(s *reconcile.State) { s.Phase = reconcile.Standby })
			}
			leadRequests(t, f, p, c.holds, 1)
			at, texts := nudges(t, f, d, p, 2, 30)
			if len(at) != 1 {
				t.Fatalf("told at %v: %q", at, texts)
			}
			for _, id := range []string{"count-chars", "stopwords"} {
				if strings.Contains(texts[0], "plan task "+id+" is ready") != slices.Contains(c.want, id) {
					t.Errorf("%s in %q", id, texts[0])
				}
			}
		})
	}
}

func TestAProjectWhoseWorkGoesOnIsNotAskedForTheNextStep(t *testing.T) {
	t.Parallel()
	f, d, _, p := idleFleet(t) // T1 is with an agent
	if at, texts := leadHears(t, f, d, p, nextWords, 0, 120); len(at) != 0 {
		t.Errorf("an agent works: told at %v: %q", at, texts)
	}
	f, d, p = restingFleet(t, map[string]string{"count-chars": ledger.PlanReady})
	if at, texts := leadHears(t, f, d, p, nextWords, 0, 120); len(at) != 0 {
		t.Errorf("fleetd gives it: told at %v: %q", at, texts)
	}
}

func TestACancelledMilestoneIsNoOpenWork(t *testing.T) {
	t.Parallel()
	f, d, p := restingFleet(t, nil)
	plan, err := f.db.PlanTasks(p.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, pt := range plan {
		if err := f.db.UpdatePlanTask(p.ID, pt.ID, ledger.PlanTaskUpdate{State: ptr(ledger.PlanCancelled)}, after(0)); err != nil {
			t.Fatal(err)
		}
	}
	ms, err := f.db.Milestones(p.ID)
	if err != nil || len(ms) == 0 {
		t.Fatal(len(ms), err)
	}
	for _, m := range ms {
		if err := f.db.SetMilestoneState(p.ID, m.ID, ledger.MilestoneCancelled, after(0)); err != nil {
			t.Fatal(err)
		}
	}
	if parts, _, err := f.openParts(p, nil); err != nil || len(parts) != 0 {
		t.Errorf("open: %q %v", parts, err)
	}
	if at, texts := leadHears(t, f, d, p, nextWords, 0, 60); len(at) != 0 {
		t.Errorf("told at %v: %q", at, texts)
	}
}
