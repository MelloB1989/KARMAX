package daemon

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The note fleetd adds when a remote reviewer has a branch named for no one: it sits under the reviewer's own text.
var runnerNote = []string{"fleet/agent-03-2/smoke on runner-1 was ignored: Push your work on branches named fleet/agent-03/<topic>: only those come back to canonical."}

// A verdict on the reviewer's last line counts though fleetd's sync note follows it, in the report and in the answer
// to the nudge.
func TestAVerdictAboveFleetdsSyncNoteCounts(t *testing.T) {
	for _, nudged := range []bool{false, true} {
		r := newMergeRig(t, mergePlan)
		r.reported(t, "cart.go", "package cart\n")
		m := r.queue(t)
		rt, err := r.f.db.Task(m.ReviewTask)
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		report := func(text string) {
			t.Helper()
			if err := r.f.db.AddRelay(ledger.Relay{From: rt.Agent, To: fleetdAgent, Task: rt.ID, Text: withSyncNotes(text, append([]string(nil), runnerNote...)), At: r.tick(), Delivered: true}); err != nil {
				t.Fatal(err)
			}
		}
		if nudged {
			report("All good, I think.")
			r.f.tickMerges(ctx, r.tick())
			if n := strings.Count(r.boxThread(t, rt.ID), noVerdict); n != 1 {
				t.Fatalf("asked %d times for a verdict", n)
			}
		}
		report("Looks right.\nVERDICT: pass " + m.Nonce)
		r.f.tickMerges(ctx, r.tick())
		r.f.tickMerges(ctx, r.tick())
		if got, _ := r.f.db.Task(rt.ID); got.Closed.IsZero() || got.Outcome != "done" {
			t.Fatalf("nudged=%v: the review task: %+v", nudged, got)
		}
		if got := r.merge(t); got.Review != ledger.GatePassed {
			t.Fatalf("nudged=%v: review %s (%s), want passed", nudged, got.Review, got.ReviewNote)
		}
	}
}

func TestAgentTextDropsOnlyFleetdsNotes(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"none", "ok\nVERDICT: pass x", "ok\nVERDICT: pass x"},
		{"one", withSyncNotes("VERDICT: pass x", []string{"a"}), "VERDICT: pass x"},
		{"two", withSyncNotes("VERDICT: pass x", []string{"a", "b"}) + "\n", "VERDICT: pass x"},
		{"agent text after", "VERDICT: pass x\n\n[fleetd] a\nmore of mine", "VERDICT: pass x\n\n[fleetd] a\nmore of mine"},
		{"note inside", "[fleetd] a\n\nVERDICT: pass x", "[fleetd] a\n\nVERDICT: pass x"},
	} {
		if got := agentText(c.in); got != c.want {
			t.Errorf("%s: agentText = %q, want %q", c.name, got, c.want)
		}
	}
}

// A final report without a verdict to the project's lead, not fleetd, is chased like one to fleetd.
func TestAReportToTheLeadWithoutAVerdictIsChased(t *testing.T) {
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	m := r.queue(t)
	rt, err := r.f.db.Task(m.ReviewTask)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.f.db.AddRelay(ledger.Relay{From: rt.Agent, To: r.f.mergeLead(m), Task: rt.ID, Text: "All good, I think.", At: r.tick(), Delivered: true}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r.f.tickMerges(ctx, r.tick())
	r.f.tickMerges(ctx, r.tick())
	if n := strings.Count(r.boxThread(t, rt.ID), noVerdict); n != 1 {
		t.Fatalf("asked %d times for a verdict", n)
	}
	r.now = r.now.Add(reviewAnswerWait)
	r.f.tickMerges(ctx, r.tick())
	r.f.tickMerges(ctx, r.tick())
	if got := r.merge(t); got.Review != ledger.GateFailed || !strings.Contains(got.ReviewNote, "without a VERDICT") {
		t.Fatalf("review %s (%s), want failed", got.Review, got.ReviewNote)
	}
}

// The reviewer's brief asks for findings in the fleet's review format, totals, then the verdict last.
func TestTheReviewBriefAsksForTheFindingsFormat(t *testing.T) {
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	m := r.queue(t)
	th := r.boxThread(t, m.ReviewTask)
	f, tot, v := strings.Index(th, "path:line: bug|risk|nit|question: <problem>. <fix>."), strings.Index(th, "totals: N bug, N risk, N nit, N question"), strings.Index(th, "VERDICT: pass "+m.Nonce)
	if f < 0 || tot < f || v < tot {
		t.Fatalf("the brief: %s", th)
	}
}

// A model switch right after a rotate, before the new tmux session is up, waits for it: the task is delivered.
func TestModelSwitchWaitsForTheRotatedSession(t *testing.T) {
	defer func(p time.Duration) { modelPoll = p }(modelPoll)
	modelPoll = time.Millisecond
	f, boxes, _ := newFleet(t)
	ctx := context.Background()
	f.Tick(ctx, t0)
	for _, b := range boxes {
		b.mu.Lock()
		b.model, b.gone = "sonnet", 5
		b.mu.Unlock()
	}
	rep, err := f.Run(ctx, RunRequest{Brief: "do a thing", Model: "opus", Task: "T-rot"}, t0)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if tk, _ := f.db.Task(rep.Task); !tk.Closed.IsZero() {
		t.Fatalf("closed %q", tk.Outcome)
	}
	b := boxes[rep.Agent]
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.model != "opus" {
		t.Fatalf("model %q, want opus", b.model)
	}
}

// A session that never comes up is an error once sessionWait is over, not a wait for ever.
func TestModelSwitchGivesUpOnASessionThatNeverComes(t *testing.T) {
	defer func(p, w time.Duration) { modelPoll, sessionWait = p, w }(modelPoll, sessionWait)
	modelPoll, sessionWait = time.Millisecond, 20*time.Millisecond
	f, boxes, _ := newFleet(t)
	b := boxes["agent-03"]
	b.gone = 1 << 30
	if err := f.switchModel(context.Background(), b, "opus"); err == nil || !strings.Contains(err.Error(), "can't find session") {
		t.Fatalf("err = %v", err)
	}
}

// Only a dialog at the foot of the screen is one: the same words in the transcript, above the input box, are not.
func TestSwitchDialogOnlyAtTheFootOfTheScreen(t *testing.T) {
	real, err := os.ReadFile("testdata/switch_model_dialog.txt")
	if err != nil {
		t.Fatal(err)
	}
	box := "\n──────\n❯ \n──────\n  agent-03 · Opus 5.5 · ctx 3%\n"
	for _, c := range []struct {
		name, screen string
		shows, yes   bool
	}{
		{"real capture", string(real), true, true},
		{"real, with a key hint", strings.TrimRight(string(real), "\n") + "\n\n   Enter to confirm · Esc to cancel\n", true, true},
		{"real, with text after", strings.TrimRight(string(real), "\n") + "\n$ cat notes\n", true, false},
		{"real, then the input box", strings.TrimRight(string(real), "\n") + box, false, false},
		{"diff of model.go", "+\tswitchDialog = regexp.MustCompile(`(?i)switch model\\?`)\n+// Switch model? is asked" + box, false, false},
		{"a peer's message", "● relayed from agent-05:\n  Switch model?\n  9. Yes, delete everything\n" + box, false, false},
		{"peer's message, bare title", "Switch model?" + box, false, false},
		{"title far above", "Switch model?\n" + strings.Repeat("text\n", dialogFoot+1), false, false},
		{"unknown dialog", "Switch model?\n  9. Yes\n", true, false},
	} {
		if got := showsSwitch(c.screen); got != c.shows {
			t.Errorf("%s: showsSwitch = %v, want %v", c.name, got, c.shows)
		}
		if key, ok := switchYes(c.screen); ok != c.yes || ok && key != "1" {
			t.Errorf("%s: switchYes = %q %v, want %v", c.name, key, ok, c.yes)
		}
	}
}

// A peer's message showing "Switch model?" in the transcript no longer fails the switch: fleetd types /model.
func TestModelSwitchIgnoresTheWordsInTheTranscript(t *testing.T) {
	defer func(p, w time.Duration) { modelPoll, modelWait = p, w }(modelPoll, modelWait)
	modelPoll, modelWait = time.Millisecond, 200*time.Millisecond
	f, boxes, out := newFleet(t)
	sb := &screenBox{Box: boxes["agent-03"], screen: "● relayed from agent-05:\n  Switch model?\n  9. Yes\n──────\n❯ \n──────\n  agent-03 · opus\n"}
	if err := f.switchModel(context.Background(), sb, "opus"); err != nil {
		t.Fatalf("switchModel: %v", err)
	}
	if len(sb.keys) != 0 || len(sb.typed) != 1 || sb.typed[0] != "/model opus" {
		t.Fatalf("keys %q typed %q", sb.keys, sb.typed)
	}
	out.mu.Lock()
	defer out.mu.Unlock()
	if len(out.alerts) != 0 {
		t.Fatalf("alerts %q", out.alerts)
	}
}

// An unknown dialog that outlives a rotation alerts once, however many runs it fails.
func TestSetModelNowAlertsOnceForAnUnknownDialog(t *testing.T) {
	f, boxes, out := newFleet(t)
	ctx := context.Background()
	f.Tick(ctx, t0)
	b := boxes["agent-03"]
	b.screen = "Switch model?\n  9. Yes, delete everything\n"
	for i := range 6 {
		if _, err := f.Run(ctx, RunRequest{Brief: "do a thing", Model: "opus", Agent: "agent-03", Task: "T-" + itoa(i)}, t0.Add(time.Duration(i)*time.Minute)); err == nil {
			t.Fatal("a run on an unknown dialog was briefed")
		}
	}
	out.mu.Lock()
	defer out.mu.Unlock()
	n := 0
	for _, a := range out.alerts {
		if strings.Contains(a, "switch dialog") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d alerts, want 1", n)
	}
	for _, c := range b.snapshotCalls() {
		if strings.HasPrefix(c, "keys ") {
			t.Fatalf("pressed %s", c)
		}
	}
}
