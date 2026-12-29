package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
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
	if got := notesText(t, f, "shop"); !strings.Contains(got, "Use two tables (spec) was denied.") || strings.Contains(got, "one is enough") || strings.Contains(got, "by operator") {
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
	if err != nil {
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
		if err := CheckLearned(c.facts); (err == nil) != c.ok || err != nil && (!strings.Contains(err.Error(), "--learned none") ||
			!strings.Contains(err.Error(), "it is too old: have it updated, or ask an operator to close the task. Do not use another --outcome.")) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A plan task that ends as done and is merged outside of fleetd is a step too; fleetd's own merge takes its place, and
// a done that comes after the merge does not take it back.
func TestAPlanTaskThatEndsIsAStep(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	task := planTask(t, r.f, "cart").Task
	if step, err := r.f.EndsStep(task); err != nil || !step {
		t.Fatalf("a step: %v %v", step, err)
	}
	if got := notesText(t, r.f, "shop"); !strings.Contains(got, "step by ") || !strings.Contains(got, "cart (") || !strings.Contains(got, ") is done.") {
		t.Fatalf("no step after done:\n%s", got)
	}
	r.f.LearnedDone(task, "lead-shop", []string{"Prices are in cents."}, r.tick())
	r.f.LearnedDone(task, "operator", []string{"An operator's words."}, r.tick())
	r.f.LearnedDone(task, "lead-bank", []string{"Another lead's words."}, r.tick())
	r.queue(t)
	r.runChecks()
	r.review(t, "VERDICT: pass")
	r.f.tickMerges(context.Background(), r.tick())
	if _, err := r.mergeNow(); err != nil {
		t.Fatal(err)
	}
	r.f.noteDone(task, "done", r.tick())
	got := notesText(t, r.f, "shop")
	if strings.Count(got, "step by ") != 1 || !strings.Contains(got, "is merged into main") || !strings.Contains(got, "fact by lead-shop: Prices are in cents.") ||
		strings.Contains(got, "words.") {
		t.Fatalf("after the merge:\n%s", got)
	}
}

// The base moved, so the merge waits for its checks again: the fact is filed when it has happened, and not before.
func TestAFactIsFiledWhenTheMergeHasHappened(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	r.queue(t)
	r.runChecks()
	r.review(t, "VERDICT: pass")
	r.f.tickMerges(context.Background(), r.tick())
	r.landElsewhere(t, "docs.md", "docs\n")
	m, err := r.f.RequestMerge(context.Background(), fleetapi.MergeRequest{Project: "shop", Task: "cart", From: "lead-shop", Learned: []string{"Prices are in cents."}}, r.tick())
	if err != nil || m.State != ledger.MergeRunning {
		t.Fatalf("%+v %v", m, err)
	}
	if got := notesText(t, r.f, "shop"); strings.Contains(got, "cents") {
		t.Fatalf("before the merge:\n%s", got)
	}
	r.runChecks()
	r.f.tickMerges(context.Background(), r.tick())
	if got := notesText(t, r.f, "shop"); r.merge(t).State != ledger.MergeMerged || !strings.Contains(got, "fact by lead-shop: Prices are in cents.") {
		t.Fatalf("after the merge:\n%s", got)
	}
}

// Between agents: an answer is filed only when it is known on which task it was given, and that is no operator's.
func TestAnAnswerFromAnUnknownTaskIsNoNote(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, shopPlan)
	for id, admin := range map[string]bool{"T-op": true, "T-lead": false} {
		if err := f.db.OpenTask(id, "agent-03", "lead-shop", t0); err != nil {
			t.Fatal(err)
		}
		if err := f.db.SetTaskAdminWork(id, admin); err != nil {
			t.Fatal(err)
		}
	}
	for i, from := range []string{"", "T-op", "T-gone", "T-lead"} {
		f.notePeerAnswer(int64(i+1), ledger.Relay{From: "agent-03", To: "agent-05", Kind: ledger.KindAnswer, Project: "shop", FromTask: from, Text: "from <" + from + ">"}, t0)
	}
	if got := notesText(t, f, "shop"); strings.Count(got, "answer by") != 1 || !strings.Contains(got, "from <T-lead>") {
		t.Fatalf("notes:\n%s", got)
	}
}

func TestAPersonsAnswerIsNoNote(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, shopPlan)
	if err := f.db.OpenTask("T1", "agent-03", "lead-shop", t0); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetTaskPlan("T1", "shop", "", ""); err != nil {
		t.Fatal(err)
	}
	for i, by := range []string{"operator", "karmax", "ada@example.com", "cc-0a1b2c3d", "lead-bank"} {
		f.noteAnswer(&ledger.Question{ID: int64(i + 1), Task: "T1", Text: "Which?"}, by, "Mine.", t0)
	}
	if got := notesText(t, f, "shop"); got != "" {
		t.Fatalf("notes:\n%s", got)
	}
}

// An approved fact that did not get through, held or lost, stays approved until a tick has delivered it, once.
func TestAnApprovedFactIsNeverLost(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]error{"held": errors.New("exit status 1"), "lost": agent.ErrOtherWords, "it got through": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes, _, _ := projectFleet(t, shopPlan)
			now, b := time.Now(), boxes["karmax"]
			id, err := f.ProposeMemory(context.Background(), "shop", "The build host is slow at night.", now)
			if err != nil {
				t.Fatal(err)
			}
			setErr := func(e error) { b.mu.Lock(); b.relayErr = e; b.mu.Unlock() }
			sent := func() (n int) {
				b.mu.Lock()
				defer b.mu.Unlock()
				for _, c := range b.calls {
					if strings.HasPrefix(c, "relay ") && strings.Contains(c, "The build host is slow at night.") {
						n++
					}
				}
				return n
			}
			state := func() string {
				a, err := f.db.GetApproval(id)
				if err != nil || a.DecidedBy != "operator" {
					t.Fatalf("%+v %v", a, err)
				}
				return a.State
			}
			setErr(broken)
			if _, err := f.Decide(id, "operator", true, true, "", now); err != nil {
				t.Fatal(err)
			}
			if got := state(); (got == ledger.Approved) != (broken != nil) {
				t.Fatalf("after the yes: %s", got)
			}
			setErr(nil)
			before, want := sent(), 1
			if broken == nil {
				before = 0
			}
			for i := 1; i < 40 && state() != ledger.Ran; i++ {
				f.Tick(context.Background(), now.Add(time.Duration(i)*6*time.Minute))
				time.Sleep(50 * time.Millisecond) // the pass runs beside the tick
			}
			for i := range 3 {
				f.shareApproved(context.Background(), now.Add(time.Duration(10+i)*time.Hour))
			}
			if got := sent() - before; state() != ledger.Ran || got != want {
				t.Fatalf("%s, delivered %d times", state(), got)
			}
		})
	}
}

func TestAProjectsProposalsHaveALimit(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, shopPlan)
	ctx, now := context.Background(), time.Now()
	var first int64
	for i := range proposedMost {
		id, err := f.ProposeMemory(ctx, "shop", fmt.Sprintf("Fact %d.", i), now)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = id
		}
	}
	if _, err := f.ProposeMemory(ctx, "shop", "One more.", now); proposedMost != 50 || !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "50 proposals") {
		t.Fatalf("the 51st: %v", err)
	}
	if id, err := f.ProposeMemory(ctx, "shop", "Fact 0.", now); err != nil || id != first {
		t.Fatalf("one that waits: %d %v", id, err)
	}
	if _, err := f.ProposeMemory(ctx, "bank", "One more.", now); err != nil {
		t.Fatalf("another project's: %v", err)
	}
	if _, err := f.Decide(first, "operator", true, false, "", now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ProposeMemory(ctx, "shop", "One more.", now); err != nil {
		t.Fatalf("after a no: %v", err)
	}
}

// gateFake runs whatever it is asked to.
type gateFake struct{ ran []string }

func (g *gateFake) Tools(context.Context) ([]outbound.KarmaxTool, error) { return nil, nil }
func (g *gateFake) Call(_ context.Context, name string, _ map[string]any) (outbound.KarmaxResult, error) {
	g.ran = append(g.ran, name)
	return outbound.KarmaxResult{OK: true}, nil
}

// On a watched task a read and a write alike are refused, one that was approved before anybody watched too.
func TestAWatchedTaskCallsOnlyNamedTools(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, shopPlan)
	g := &gateFake{}
	f.Karmax, f.cfg.Karmax.Gateway = g, ptr(true)
	ctx, now := context.Background(), time.Now()
	watched, alone := Requester{Name: "agent-03", Task: "T1", Watched: func() (bool, error) { return true, nil }}, Requester{Name: "agent-03", Task: "T1"}
	for _, tool := range []string{"google.mail.read", "mem_search", "whatsapp.read", "slack.history", "comms.send", "shell.exec", "github.merge"} {
		if _, err := f.KarmaxCall(ctx, watched, tool, nil, "why", time.Minute, now); !errors.Is(err, ErrRefused) ||
			!strings.Contains(err.Error(), "people who are not operators can watch this task; ask the operator's own session for this") {
			t.Errorf("%s: %v", tool, err)
		}
	}
	if as, err := f.db.Approvals("", 0); err != nil || len(as) != 0 || len(g.ran) != 0 {
		t.Fatalf("ran %v, filed %+v %v", g.ran, as, err)
	}
	if _, err := f.KarmaxCall(ctx, watched, "github.read", nil, "", 0, now); !errors.Is(err, ErrRefused) {
		t.Errorf("nothing is named: %v", err)
	}
	f.cfg.Karmax.WatchedTools = []string{"github.read"}
	if _, err := f.KarmaxCall(ctx, watched, "github.read", nil, "", 0, now); err != nil {
		t.Errorf("a named one: %v", err)
	}
	if _, err := f.KarmaxCall(ctx, alone, "google.mail.read", nil, "", 0, now); err != nil {
		t.Errorf("nobody watches: %v", err)
	}
	id := addApproval(t, f, ledger.Approval{Agent: "agent-03", Task: "T1", Tool: "comms.send", Kind: ledger.ApprovalKarmax, At: now, Expires: now.Add(time.Hour)})
	if _, err := f.Decide(id, "operator", true, true, "", now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.AwaitApproval(ctx, watched, id); !errors.Is(err, ErrRefused) || len(g.ran) != 2 {
		t.Errorf("approved before: %v, ran %v", err, g.ran)
	}
}

// Somebody begins to watch while a call waits for its yes: it does not run, and neither does one of which it is not known.
func TestWatchedIsAskedAgainAfterTheWait(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		watched bool
		err     error
		ran     int
	}{"nobody came": {false, nil, 1}, "somebody watches": {true, nil, 0}, "it is not known": {false, errors.New("tmux is gone"), 0}} {
		f, _, _, _ := projectFleet(t, shopPlan)
		g := &gateFake{}
		f.Karmax, f.cfg.Karmax.Gateway, f.waitEvery = g, ptr(true), time.Millisecond
		now := time.Now()
		id := addApproval(t, f, ledger.Approval{Agent: "agent-03", Task: "T1", Tool: "comms.send", Kind: ledger.ApprovalKarmax, At: now, Expires: now.Add(time.Hour)})
		asked := 0
		who := Requester{Name: "agent-03", Task: "T1", Watched: func() (bool, error) {
			if asked++; asked > 1 {
				return c.watched, c.err
			}
			if _, err := f.Decide(id, "operator", true, true, "", now); err != nil { // the yes comes after the first look
				t.Error(err)
			}
			return false, nil
		}}
		_, err := f.AwaitApproval(context.Background(), who, id)
		if len(g.ran) != c.ran || (err == nil) != (c.ran == 1) || asked != 2 {
			t.Errorf("%s: ran %v, %v, asked %d times", name, g.ran, err, asked)
		}
		if a, err := f.db.GetApproval(id); err != nil || (a.State == ledger.Ran) != (c.ran == 1) {
			t.Errorf("%s: %+v %v", name, a, err)
		}
	}
}

// Merged outside of fleetd, and closed as that: a step as well.
func TestATaskClosedAsMergedIsAStep(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, shopPlan)
	for _, outcome := range []string{"cancelled", "merged"} {
		if err := f.db.OpenTask("T-"+outcome, "agent-03", "lead-shop", t0); err != nil {
			t.Fatal(err)
		}
		if err := f.db.SetTaskPlan("T-"+outcome, "shop", "", ""); err != nil {
			t.Fatal(err)
		}
		f.noteDone("T-"+outcome, outcome, t0)
	}
	if got := notesText(t, f, "shop"); strings.Count(got, "step by") != 1 || !strings.Contains(got, "T-merged is done") {
		t.Fatalf("notes:\n%s", got)
	}
}
