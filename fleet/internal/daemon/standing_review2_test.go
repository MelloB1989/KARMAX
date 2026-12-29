package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// closedNotRotated is a fleet whose T1 closed by itself in this very tick.
func closedNotRotated(t *testing.T) (*Fleet, map[string]*box) {
	t.Helper()
	f, boxes := given(t, "operator")
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	if tick(f, 61*time.Minute); taskOpen(t, f, "T1") || !f.State("agent-03").Done {
		t.Fatal("setup")
	}
	return f, boxes
}

// fleetd stops between the two writes of a reopening in place (reopenInPlace):
// the ledger has the task open, the worker's state has it done.
func TestReview2AStopInAReopeningInPlaceLeavesNoTaskWithoutASession(t *testing.T) {
	t.Parallel()
	f, boxes := closedNotRotated(t)
	if ok, err := f.db.ReopenReported("T1", "agent-03"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	g := again(t, f, boxes)
	tick(g, 62*time.Minute)
	tick(g, 63*time.Minute)
	if st := g.State("agent-03"); taskOpen(t, g, "T1") && st.Task != "T1" {
		t.Fatalf("T1 is open on the ledger, and its agent's session was rotated away: %+v", st)
	}
}

// fleetd stops between the two writes of a close (closeReported).
func TestReview2AStopInACloseLeavesNoSlotTaken(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "operator")
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	tick(f, 60*time.Minute)
	line := ledger.Relay{From: fleetdAgent, To: "operator", Task: "T1", Kind: ledger.KindProgress, At: t0.Add(61 * time.Minute), Delivered: true, Text: "closed by itself"}
	if ok, err := f.db.CloseReported("T1", "agent-03", 1<<40, line, t0.Add(61*time.Minute)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	g := again(t, f, boxes)
	for m := 62; m < 70; m++ {
		tick(g, time.Duration(m)*time.Minute)
	}
	if st := g.State("agent-03"); st.Task == "T1" && !st.Done {
		t.Fatalf("T1 is closed, and its slot is held by it: %+v", rowOf(g, "agent-03", t0.Add(70*time.Minute)))
	}
}

// fleetd stops after the reopening is ended and before the follow-up is on the ledger.
func TestReview2AStopAfterTheReopeningSaysTheFollowupIsLost(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(t *testing.T) (*Fleet, map[string]*box){
		"in place":         closedNotRotated,
		"session restored": func(t *testing.T) (*Fleet, map[string]*box) { f, b, _ := closedAndRotated(t); return f, b },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes := setup(t)
			if _, err := f.reopenReported(context.Background(), "T1", "karmax", t0.Add(3*time.Hour)); err != nil {
				t.Fatal(err)
			}
			g := again(t, f, boxes)
			th, _ := g.db.TaskThread("T1")
			if last := th[len(th)-1]; taskOpen(t, g, "T1") && !strings.Contains(last.Text, "did not reach the agent") {
				t.Fatalf("T1 is open again, its follow-up is gone, and nothing says so; last = %q", last.Text)
			}
		})
	}
}

// Who sent the follow-up is told that it was lost, not only who gave the task.
func TestReview2TheSenderOfALostFollowupIsTold(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"karmax", "ram@example.com", "cc-0a1b2c3d"} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			f, boxes, h := closedAndRotated(t)
			var g *Fleet
			h.onRestart = func() error {
				g = again(t, f, boxes)
				return errors.New("fleetd stopped")
			}
			err := f.Followup(context.Background(), "T1", from, "FIRST", t0.Add(3*time.Hour))
			if g == nil {
				t.Skipf("no such sender here: %v", err)
			}
			tick(g, 181*time.Minute)
			said := strings.Join(boxes["karmax"].snapshotCalls(), "\n")
			if from != "karmax" {
				in, _ := g.InboxOf(from, 0)
				said = fmt.Sprint(in)
			}
			if !strings.Contains(said, "did not reach the agent") {
				t.Fatalf("%s sent it and was told nothing: %q", from, said)
			}
		})
	}
}

// The orchestrator gave the task: a line on the ledger reaches it in no session.
func TestReview2TheOrchestratorIsToldOfALostFollowup(t *testing.T) {
	t.Parallel()
	f, boxes, _ := closedAndRotated(t)
	if _, err := f.db.Task("T1"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.OpenTask("T1", "agent-03", "karmax", t0); err != nil {
		t.Fatal(err)
	}
	if err := f.db.BeginReopening(ledger.Reopening{Task: "T1", Worker: "agent-03", Session: "s-agent-03"}, t0.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	g := again(t, f, boxes)
	tick(g, 181*time.Minute)
	tick(g, 190*time.Minute)
	if said := strings.Join(boxes["karmax"].snapshotCalls(), "\n"); !strings.Contains(said, "did not reach the agent") {
		t.Fatalf("karmax was told nothing: %q", said)
	}
}

// The session was resumed and fleetd stopped before it wrote that down. The
// slot's next task must not run in T1's session, nor take its archive.
func TestReview2AnUndoneReopeningLeavesNoOldSessionForTheNextTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, boxes, h := closedAndRotated(t)
	var g *Fleet
	h.onRestart = func() error {
		g = again(t, f, boxes)
		return errors.New("fleetd stopped")
	}
	_ = f.Followup(ctx, "T1", "operator", "FIRST", t0.Add(3*time.Hour))
	b := boxes["agent-03"]
	b.mu.Lock()
	b.obs.Sessions[0].SessionID = "s-agent-03"
	b.onStop = func(b *box) { // a rotation starts another session
		b.mu.Lock()
		defer b.mu.Unlock()
		b.obs.Sessions[0].SessionID, b.transcript["s-fresh-2"] = "s-fresh-2", "{}\n"
	}
	b.mu.Unlock()
	tick(g, 181*time.Minute)
	tick(g, 182*time.Minute)
	t.Logf("after the stop: %+v", g.State("agent-03"))
	if err := g.Assign(ctx, "agent-03", "T2", "operator", "something else", t0.Add(183*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if st := g.State("agent-03"); st.SessionID == "s-agent-03" {
		t.Errorf("T2 runs in the session of T1")
	}
	if err := g.Done("agent-03", "T2", "done", "", "", t0.Add(184*time.Minute)); err != nil {
		t.Fatal(err)
	}
	tick(g, 185*time.Minute)
	if id, err := g.db.TaskArchive("T1"); err != nil || id == "" {
		t.Errorf("T1 has no archive any more (%v): it can never be opened again", err)
	}
}

// A slot that gets a message a minute never lets the task be opened, though
// its sibling is free.
func TestReview2ABusyInboxDoesNotRefuseForever(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, boxes, _ := newSlots(t)
	for n, b := range boxes {
		b.transcript["s-"+n] = "{}\n"
	}
	f.Tick(ctx, t0)
	if err := f.Assign(ctx, "agent-01", "T1", "operator", "build the cart", t0); err != nil {
		t.Fatal(err)
	}
	if err := f.Tell(ctx, "agent-01", "operator", strings.ReplaceAll(finalReport, "agent-03", "agent-01"), t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	tick(f, 61*time.Minute)
	tick(f, 62*time.Minute)
	b := boxes["agent-01"]
	b.mu.Lock()
	b.obs.Sessions[0].SessionID = "s-fresh"
	b.transcript["s-fresh"] = "{}\n"
	b.mu.Unlock()
	tick(f, 63*time.Minute)
	if taskOpen(t, f, "T1") {
		t.Fatal("setup")
	}
	var err error
	for m := 64; m < 94; m++ {
		at := t0.Add(time.Duration(m) * time.Minute)
		tick(f, time.Duration(m)*time.Minute)
		if e := f.Tell(ctx, "agent-02", "agent-01", "fyi", at.Add(5*time.Second)); e != nil {
			t.Fatal(e)
		}
		if err = f.Followup(ctx, "T1", "operator", "one more", at.Add(20*time.Second)); err == nil {
			return
		}
	}
	for _, c := range f.pickWith("", "operator", "", []string{"agent-01"}, nil, t0.Add(94*time.Minute)).Candidates {
		t.Logf("%s eligible=%v %s", c.Agent, c.Eligible, c.Why)
	}
	t.Fatalf("refused 30 times in half an hour: %v", err)
}

// A person who watched the pane for hours leaves it: the quiet hour is from then.
func TestReview2ATaskSomebodyWatchedDoesNotCloseAsTheyLeave(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "operator")
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	b := boxes["agent-03"]
	set := func(on bool) { b.mu.Lock(); b.obs.Attached = on; b.mu.Unlock() }
	set(true)
	for m := 2; m <= 90; m++ {
		tick(f, time.Duration(m)*time.Minute)
	}
	if !taskOpen(t, f, "T1") {
		t.Fatal("closed under the person")
	}
	set(false)
	if tick(f, 91*time.Minute); !taskOpen(t, f, "T1") {
		t.Fatal("closed a minute after the person left the pane")
	}
}

// A follow-up that can never arrive: the row says so, or the task closes.
func TestReview2ALostFollowupDoesNotKeepTheTaskOpenInSilence(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "operator")
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	b := boxes["agent-03"]
	b.mu.Lock()
	b.relayErr = agent.ErrOtherWords
	b.mu.Unlock()
	if err := f.Followup(context.Background(), "T1", "operator", "one more", t0.Add(2*time.Minute)); err == nil {
		t.Fatal("setup")
	}
	b.mu.Lock()
	b.relayErr = nil
	b.mu.Unlock()
	tick(f, 90*time.Minute)
	now := tick(f, 10*time.Hour)
	if r := rowOf(f, "agent-03", now); taskOpen(t, f, "T1") && r.Waits == nil {
		t.Fatalf("open for ten hours, and nothing says what it waits for: %+v", r)
	}
}

// A follow-up held before the report that arrives in the second of the report.
func TestReview2AFollowupDeliveredInTheSecondOfTheReport(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "operator")
	b := boxes["agent-03"]
	b.mu.Lock()
	b.relayErr = agent.ErrUnsent
	b.mu.Unlock()
	_ = f.Followup(context.Background(), "T1", "operator", "also b.go", t0.Add(30*time.Second))
	says(t, f, "operator", finalReport, "", t0.Add(20*time.Minute))
	b.mu.Lock()
	b.relayErr = nil
	b.mu.Unlock()
	tick(f, 20*time.Minute)
	th, _ := f.db.TaskThread("T1")
	for _, m := range th {
		t.Logf("%d %s>%s delivered=%v %v %q", m.ID, m.From, m.To, m.Delivered, m.DeliveredAt, clip(m.Text, 40))
	}
	if tick(f, 90*time.Minute); !taskOpen(t, f, "T1") {
		t.Fatal("closed over a follow-up the report does not speak of")
	}
}

// An older fleetd ran in between and the task went on: a reopening it never
// ended says nothing of the task any more.
func TestReview2AStaleReopeningDoesNotCloseATaskAtWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, boxes, h := closedAndRotated(t)
	h.onRestart = func() error { return errors.New("no") }
	// The new fleetd stops at its first steps...
	k, err := f.db.Task("T1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.reserveReopened(ctx, k, "s-agent-03", t0.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// ...the older one, which knows no reopenings, sends the follow-up and its agent works...
	f.setReopening("agent-03", "")
	if err := f.send(ctx, "operator", "agent-03", "Task T1 follow-up from operator. go on", "T1", t0.Add(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	says(t, f, "operator", "halfway", ledger.KindProgress, t0.Add(5*time.Hour))
	// ...and the new one is back.
	g := again(t, f, boxes)
	if st := g.State("agent-03"); !taskOpen(t, g, "T1") || st.Task != "T1" || st.Phase == reconcile.Standby {
		t.Fatalf("closed at work: %+v", st)
	}
}

// A guest is told of no grant to their task as it is made (addGrant), and so
// of none as it ends.
func TestReview2AGuestIsNotToldTheNameOfASecret(t *testing.T) {
	t.Parallel()
	const ram = "ram@example.com"
	f, _ := given(t, ram)
	putSecret(t, f, "deploykey", "made-up-value-123456")
	if err := f.SecretGrant("deploykey", "T1", "", "operator", 0, t0); err != nil {
		t.Skip("cannot be granted: ", err)
	}
	says(t, f, ram, finalReport, "", t0.Add(time.Minute))
	if tick(f, 61*time.Minute); taskOpen(t, f, "T1") {
		t.Fatal("setup")
	}
	var r FollowReply
	if err := f.Followup(WithFollowReply(context.Background(), &r), "T1", ram, "one more", t0.Add(62*time.Minute)); err != nil {
		t.Fatal(err)
	}
	in, _ := f.InboxOf(ram, 0)
	if said := fmt.Sprint(in, r.Warning); strings.Contains(said, "deploykey") {
		t.Fatalf("the guest reads the name of the operator's secret: %s", said)
	}
}

// The first start finds many finished tasks: one notice, five closes a look,
// and what a person still needs stays open.
func TestReview2TheFirstStartWithManyFinishedTasks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, boxes, _ := newSlots(t)
	for n, b := range boxes {
		b.transcript["s-"+n] = "{}\n"
	}
	f.Tick(ctx, t0)
	ids := map[string]string{}
	for i, n := range f.cfg.WorkerNames() {
		id := fmt.Sprintf("T%d", i)
		ids[n] = id
		if err := f.Assign(ctx, n, id, "operator", "work", t0); err != nil {
			t.Fatal(err)
		}
		text := "needs: none\ndone"
		if i == 0 {
			text = "needs: your word on the port\ndone"
		}
		if err := f.Tell(ctx, n, "operator", text, t0.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	out := &outbox{}
	g, err := New(f.cfg, f.db, func(n string) Box { return boxes[n] }, out, out)
	if err != nil {
		t.Fatal(err)
	}
	g.relayBackoff, g.soonEvery = f.relayBackoff, 0
	t.Cleanup(g.Shutdown)
	open := func() (n int) {
		for _, id := range ids {
			if taskOpen(t, g, id) {
				n++
			}
		}
		return n
	}
	tick(g, 6*time.Hour)
	was := open()
	for m := 60; m < 70; m++ {
		tick(g, 6*time.Hour+time.Duration(m)*time.Minute)
		if now := open(); was-now > closesPerTick {
			t.Fatalf("%d closed in one look", was-now)
		} else {
			was = now
		}
	}
	out.mu.Lock()
	defer out.mu.Unlock()
	n := 0
	for _, a := range out.alerts {
		if strings.Contains(fmt.Sprint(a), "fleetctl followup <task>") {
			n++
		}
	}
	if n != 1 || was != 1 || !taskOpen(t, g, ids[g.cfg.WorkerNames()[0]]) {
		t.Fatalf("%d notices, %d left open of %d", n, was, len(ids))
	}
}
