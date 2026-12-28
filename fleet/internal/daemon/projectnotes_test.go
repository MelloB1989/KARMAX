package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func notesText(t *testing.T, f *Fleet, project string) string {
	t.Helper()
	ns, err := f.db.ProjectNotes(project, 100)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, n := range ns {
		b.WriteString(n.Kind + " by " + n.By + ": " + n.Text + "\n")
	}
	return b.String()
}

// A merged step and what its lead learned are the project's notes, and they are there after the project is closed.
func TestAMergedStepAndWhatWasLearnedAreNotes(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	r.queue(t)
	if _, err := r.f.RequestMerge(context.Background(), fleetapi.MergeRequest{Project: "shop", Task: "cart", From: "lead-shop", Learned: []string{"Too early."}}, r.tick()); err == nil {
		t.Fatal("merged with its gates pending")
	}
	r.runChecks()
	r.review(t, "Clean and tested.\nVERDICT: pass")
	r.f.tickMerges(context.Background(), r.tick())
	if !r.told("--learned") {
		t.Fatalf("the lead was not asked: %v", r.desk.toldLead())
	}
	if _, err := r.f.RequestMerge(context.Background(), fleetapi.MergeRequest{Project: "shop", Task: "cart", From: "lead-shop",
		Learned: []string{"Prices are kept in cents.", "None"}}, r.tick()); err != nil {
		t.Fatal(err)
	}
	got := notesText(t, r.f, "shop")
	if !strings.Contains(got, "fact by lead-shop: Prices are kept in cents.") || !strings.Contains(got, "is merged into main") ||
		strings.Contains(got, "Too early") || strings.Contains(got, ": None") {
		t.Fatalf("notes:\n%s", got)
	}
	if _, err := r.f.db.CloseProject("shop", r.tick()); err != nil {
		t.Fatal(err)
	}
	if ns, err := r.f.ProjectNotes("shop", "prices cents", 1, 5); err != nil || len(ns) != 1 {
		t.Fatalf("after the close: %+v %v", ns, err)
	}
}

// What an agent says on a task of the operator's side may come from the operator's own memory.
func TestTheWordsOnAnOperatorsTaskAreNoNotes(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, shopPlan)
	for id, admin := range map[string]bool{"T-op": true, "T-lead": false} {
		if err := f.db.OpenTask(id, "agent-03", "lead-shop", t0); err != nil {
			t.Fatal(err)
		}
		if err := f.db.SetTaskPlan(id, "shop", "", ""); err != nil {
			t.Fatal(err)
		}
		if err := f.db.SetTaskAdminWork(id, admin); err != nil {
			t.Fatal(err)
		}
		if err := f.db.AddRelay(ledger.Relay{From: "agent-03", To: "lead-shop", Task: id, Text: "Planted in " + id + ".", At: t0}); err != nil {
			t.Fatal(err)
		}
		f.noteAnswer(&ledger.Question{ID: int64(len(id)), Task: id, Text: "Which unit, " + id + "?"}, "lead-shop", "Answer to "+id+".", t0)
		f.noteDone(id, "done", t0)
	}
	got := notesText(t, f, "shop")
	if strings.Contains(got, "Planted in T-op") || strings.Contains(got, "Answer to T-op") {
		t.Fatalf("the operator's:\n%s", got)
	}
	if !strings.Contains(got, "step by agent-03: Task T-lead is done.\nPlanted in T-lead.") || !strings.Contains(got, "answer by lead-shop: Asked on task T-lead: Which unit, T-lead?\nAnswer: Answer to T-lead.") {
		t.Fatalf("the project's:\n%s", got)
	}
}

func TestADecisionIsANote(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, shopPlan)
	now := time.Now()
	id := addApproval(t, f, ledger.Approval{Agent: "lead-shop", Tool: "merge", Reason: "Use two tables", Kind: ledger.ApprovalSpec, Project: "shop", Ref: "r", State: ledger.Pending, At: now, Expires: now.Add(time.Hour)})
	if _, err := f.Decide(id, "operator", true, false, "one is enough", now); err != nil {
		t.Fatal(err)
	}
	if got := notesText(t, f, "shop"); !strings.Contains(got, "Use two tables (spec) was denied. one is enough") {
		t.Fatalf("notes:\n%s", got)
	}
}

// A fact for everybody waits in the list: nobody is written to, the lead and the orchestrator cannot decide it, and
// only a yes reaches the orchestrator.
func TestAFactForAllWaitsForAnOperator(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, shopPlan)
	ctx, now := context.Background(), time.Now()
	relays := func() int {
		rs, err := f.db.PeerMessages(ledger.ThreadQuery{})
		if err != nil {
			t.Fatal(err)
		}
		return len(rs)
	}
	before := relays()
	id, err := f.ProposeMemory(ctx, "shop", "The build host is slow at night.", now)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := f.ProposeMemory(ctx, "shop", " The build host is slow at night. ", now); err != nil || again != id {
		t.Fatalf("asked twice: %d and %d, %v", id, again, err)
	}
	if relays() != before {
		t.Fatal("somebody was written to")
	}
	for _, by := range []string{"", "lead-shop", "karmax", "agent-03"} {
		if _, err := f.Decide(id, by, false, true, "", now); !errors.Is(err, ErrRefused) {
			t.Errorf("%q decided: %v", by, err)
		}
	}
	a, err := f.Decide(id, "operator", true, true, "", now)
	if err != nil || a.State != ledger.Approved {
		t.Fatalf("%+v %v", a, err)
	}
	if got := notesText(t, f, "shop"); got != "" {
		t.Fatalf("a proposal is no decision of the project's:\n%s", got)
	}
	w, err := f.db.ProjectOpenWork("shop", []string{"lead-shop"})
	if err != nil || w.Approvals != 0 {
		t.Fatalf("it holds the project open: %+v %v", w, err)
	}
}

func TestWhatALeadLearnedIsAskedFor(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		facts []string
		ok    bool
	}{
		"nothing": {nil, false}, "none": {[]string{"none"}, true}, "two": {[]string{"a", "b"}, true},
		"empty": {[]string{" "}, false}, "four": {[]string{"a", "b", "c", "d"}, false}, "long": {[]string{strings.Repeat("a", 501)}, false},
	} {
		if err := CheckLearned(c.facts); (err == nil) != c.ok || err != nil && !strings.Contains(err.Error(), "--learned none") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
