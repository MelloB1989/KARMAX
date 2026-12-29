package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// askedBy runs task T1 of agent-01 from somebody, and has it ask them (or to) a question at t0.
func askedBy(t *testing.T, f *Fleet, from, to string) ledger.Question {
	t.Helper()
	runT1(t, f, from)
	if to == "" {
		to = from
	}
	if err := f.TellKind(t.Context(), "agent-01", to, "is the schema frozen?", ledger.KindQuestion, t0); err != nil {
		t.Fatal(err)
	}
	return open1(t, f)
}

func open1(t *testing.T, f *Fleet) ledger.Question {
	t.Helper()
	qs, err := f.db.Unanswered()
	if err != nil || len(qs) != 1 {
		t.Fatalf("open questions: %+v %v", qs, err)
	}
	return qs[0]
}

func about(calls []string) (n int) {
	for _, c := range calls {
		if strings.Contains(c, "is the schema frozen?") {
			n++
		}
	}
	return n
}

func inboxHas(t *testing.T, f *Fleet, name string) int {
	t.Helper()
	ms, err := f.db.InboxOf(name, 0)
	if err != nil {
		t.Fatal(err)
	}
	texts := []string{}
	for _, m := range ms {
		texts = append(texts, m.Text)
	}
	return about(texts)
}

func TestAQuestionIsToldToItsSessionAgainThenToTheOrchestratorAndToNoPerson(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	o := &outbox{}
	f.notify = o
	window := f.cfg.Thresholds.QuestionEscalate
	askedBy(t, f, "cc-1", "")
	look := func(at time.Duration, inbox, orch int) {
		t.Helper()
		f.escalate(t.Context(), t0.Add(at))
		if i, k := inboxHas(t, f, "cc-1"), about(boxes["karmax"].snapshotCalls()); i != inbox || k != orch {
			t.Fatalf("after %s: the session has it %d times and the orchestrator %d, want %d and %d", at, i, k, inbox, orch)
		}
	}
	look(window/2-time.Second, 1, 0)
	look(window/2, 2, 0)
	look(window-time.Second, 2, 0)
	look(window, 2, 1)
	for i := range 20 {
		look(window*time.Duration(i+2), 2, 1)
	}
	c := boxes["karmax"].snapshotCalls()
	for _, want := range []string{"asked cc-1", "fleetctl answer T1", "fleetctl request"} {
		if !strings.Contains(c[len(c)-1], want) {
			t.Errorf("the orchestrator's lacks %q: %s", want, c[len(c)-1])
		}
	}
	if len(o.alerts) != 0 {
		t.Fatalf("a person was told: %q", o.alerts)
	}
	if l, err := f.QuestionsAdrift(t0.Add(24 * time.Hour)); err != nil || len(l) != 0 {
		t.Fatalf("adrift though the orchestrator has it: %+v %v", l, err)
	}
}

func TestAPersonsOwnTaskAsksTheOrchestratorAtOnce(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"operator", ram} {
		f, boxes := newPool(t)
		askedBy(t, f, from, "")
		for range 3 {
			f.escalate(t.Context(), t0.Add(time.Second))
		}
		if n := about(boxes["karmax"].snapshotCalls()); n != 1 {
			t.Errorf("%s: the orchestrator has it %d times", from, n)
		}
		if n := inboxHas(t, f, from); n != 1 {
			t.Errorf("%s sees it at their task %d times", from, n)
		}
	}
}

func TestAnAgentThatAsksAPersonPastItsSessionAsksTheSession(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	runT1(t, f, "cc-1")
	if err := f.TellKind(t.Context(), "agent-01", "operator", "is the schema frozen?", ledger.KindQuestion, t0); err != nil {
		t.Fatal(err)
	}
	f.escalate(t.Context(), t0.Add(time.Second))
	if n := inboxHas(t, f, "cc-1"); n != 1 {
		t.Fatalf("the session has it %d times", n)
	}
}

func TestASandboxsQuestionStaysWithItsGuest(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	w := f.cfg.Agents["agent-01"]
	w.Sandbox = true
	f.cfg.Agents["agent-01"] = w
	if err := f.db.OpenTask("T1", "agent-01", ram, t0); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddRelay(ledger.Relay{From: "agent-01", To: ram, Task: "T1", Kind: ledger.KindQuestion, Text: "is the schema frozen?", At: t0, Delivered: true}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		f.escalate(t.Context(), t0.Add(time.Duration(i)*f.cfg.Thresholds.QuestionEscalate))
	}
	if n := about(boxes["karmax"].snapshotCalls()); n != 0 {
		t.Fatalf("the orchestrator was told %d times", n)
	}
	if n := inboxHas(t, f, ram); n != 2 {
		t.Fatalf("the guest has it %d times, want 2", n)
	}
	if l, err := f.QuestionsAdrift(t0.Add(24 * time.Hour)); err != nil || len(l) != 0 {
		t.Fatalf("adrift: %+v %v", l, err)
	}
}

// Its giver, an agent, is away and never got the question: the orchestrator gets it all the same.
func TestAQuestionHeldForAnAgentThatIsAwayGoesUp(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	runT1(t, f, "agent-02")
	set(f, "agent-02", func(s *reconcile.State) { s.UnreachableSince = t0 })
	_ = f.TellKind(t.Context(), "agent-01", "agent-02", "is the schema frozen?", ledger.KindQuestion, t0)
	window := f.cfg.Thresholds.QuestionEscalate
	f.escalate(t.Context(), t0.Add(window-time.Second))
	if n := about(boxes["karmax"].snapshotCalls()); n != 0 {
		t.Fatalf("too early: %d", n)
	}
	for i := range 3 {
		f.escalate(t.Context(), t0.Add(window+time.Duration(i)*time.Minute))
	}
	if n := about(boxes["karmax"].snapshotCalls()); n != 1 {
		t.Fatalf("the orchestrator has it %d times", n)
	}
}

// The orchestrator is off: the question is kept, over a restart of fleetd too, the app is told of it, and no phone.
func TestAQuestionWaitsForAnOrchestratorThatIsOff(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	o := &outbox{}
	f.notify = o
	m, at := escalatedTo(t, f)
	adrift := func(f *Fleet, at time.Time) int {
		t.Helper()
		l, err := f.QuestionsAdrift(at)
		if err != nil {
			t.Fatal(err)
		}
		return len(l)
	}
	late := at.Add(f.cfg.Thresholds.QuestionEscalate)
	if a, b := adrift(f, at), adrift(f, late); a != 0 || b != 1 {
		t.Fatalf("adrift %d at once and %d later, want 0 and 1", a, b)
	}
	f.alertHeld(t.Context(), at.Add(3*f.cfg.Thresholds.HeldAlertAfter))
	if len(o.alerts) != 0 {
		t.Fatalf("a phone was told: %q", o.alerts)
	}
	again, err := New(f.cfg, f.db, f.box, o, o)
	if err != nil {
		t.Fatal(err)
	}
	if n := adrift(again, late); n != 1 {
		t.Fatalf("after a restart %d are adrift", n)
	}
	again.escalate(t.Context(), late)
	if got := arrives(again, m, at); len(got) != 1 {
		t.Fatalf("it reached the orchestrator %d times", len(got))
	}
	if n := adrift(again, late.Add(time.Hour)); n != 0 {
		t.Fatalf("%d are adrift though the orchestrator has it", n)
	}
}

func TestWithNoOrchestratorAQuestionIsAdriftAtOnceWhenItIsDue(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	askedBy(t, f, "cc-1", "")
	f.cfg.Orchestrator.Name = ""
	f.escalate(t.Context(), t0)
	if l, err := f.QuestionsAdrift(t0); err != nil || len(l) != 0 {
		t.Fatalf("%+v %v", l, err)
	}
	late := t0.Add(f.cfg.Thresholds.QuestionEscalate)
	f.escalate(t.Context(), late)
	if l, err := f.QuestionsAdrift(late); err != nil || len(l) != 1 {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestALeadIsWokenAgainWithAQuestionAndAClosedProjectsGoesUp(t *testing.T) {
	t.Parallel()
	f, d, out, p := wakeFleet(t)
	window := f.cfg.Thresholds.QuestionEscalate
	writes(t, f, p.Lead, ledger.KindQuestion, "is the schema frozen?", t0)
	wakes(f, t0.Add(time.Minute))
	q := open1(t, f)
	f.escalate(t.Context(), q.At.Add(window/2))
	wakes(f, q.At.Add(window/2+time.Minute))
	f.escalate(t.Context(), q.At.Add(window/2+time.Minute))
	wakes(f, q.At.Add(window/2+2*time.Minute))
	if n := about(d.toldLead()); n != 2 {
		t.Fatalf("the lead's session has it %d times, want 2: %q", n, d.toldLead())
	}
	if q2 := open1(t, f); q2.ID != q.ID || !q2.Escalated.IsZero() {
		t.Fatalf("the question is another now: %+v", q2)
	}
	d.setBusy(true) // it answers nothing
	f.escalate(t.Context(), q.At.Add(window))
	if open1(t, f).Escalated.IsZero() {
		t.Fatal("it did not go to the orchestrator")
	}
	if len(out.alerts) != 0 {
		t.Fatalf("a person was told: %q", out.alerts)
	}
}

func TestWhatALeadNeedsOfTheFleetGoesToTheOrchestrator(t *testing.T) {
	t.Parallel()
	f, _, out, p := wakeFleet(t)
	to, err := f.AskOfFleet(context.Background(), p.Lead, p.ID, "One more build host, please.", t0)
	if err != nil || to != f.cfg.Orchestrator.Name {
		t.Fatalf("%q %v", to, err)
	}
	if err := f.Tell(t.Context(), to, p.Lead, "It is there.", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(out.alerts) != 0 {
		t.Fatalf("a person was told: %q", out.alerts)
	}
	for _, from := range []string{p.Lead, "operator", "cc-1", "agent-01"} {
		if _, err := f.AskOfFleet(t.Context(), from, "no-such-project", "x", t0); err == nil {
			t.Errorf("%s: a project that does not exist is taken", from)
		}
	}
	f.cfg.Orchestrator.Name = ""
	if _, err := f.AskOfFleet(t.Context(), p.Lead, p.ID, "x", t0); err == nil {
		t.Fatal("it was taken with nobody to take it")
	}
}

func TestAHeldReportOfAnAgentTellsTheOrchestratorAndNoPhone(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	o := &outbox{}
	f.notify = o
	runT1(t, f, "agent-02")
	set(f, "agent-02", func(s *reconcile.State) { s.UnreachableSince = t0 })
	_ = f.TellKind(t.Context(), "agent-01", "agent-02", "it is done", ledger.KindReport, t0)
	for i := range 3 {
		f.alertHeld(t.Context(), t0.Add(f.cfg.Thresholds.HeldAlertAfter+time.Duration(i+1)*time.Minute))
	}
	n := 0
	for _, c := range boxes["karmax"].snapshotCalls() {
		if strings.Contains(c, "to agent-02 has been held") {
			n++
		}
	}
	if n != 1 || len(o.alerts) != 0 {
		t.Fatalf("the orchestrator has it %d times, and phones %q", n, o.alerts)
	}
}

// Only an answer ends a question: whatever else is filed on the task after it leaves it waiting.
func TestAQuestionIsPassedOnThoughAnotherWordCameAfterIt(t *testing.T) {
	t.Parallel()
	word := func(from, to, task, kind string) func(*testing.T, *Fleet) {
		return func(t *testing.T, f *Fleet) {
			if err := f.db.AddRelay(ledger.Relay{From: from, To: to, Task: task, Kind: kind, Text: "a word", At: t0.Add(time.Second), Delivered: true}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, by := range []string{"cc-1", "operator", "agent-02"} {
		for _, c := range []struct {
			name string
			file func(*testing.T, *Fleet)
			want int
		}{
			{"progress", word("agent-01", by, "T1", ledger.KindProgress), 1},
			{"a second question", word("agent-01", by, "T1", ledger.KindQuestion), 1},
			{"a report", word("agent-01", by, "T1", ledger.KindReport), 1},
			{"a note of the giver", word(by, "agent-01", "T1", ledger.KindProgress), 1},
			{"a nudge of fleetd", word(fleetdAgent, "agent-01", "T1", ""), 1},
			{"an answer", word(by, "agent-01", "T1", ledger.KindAnswer), 0},
			{"a follow-up", word(by, "agent-01", "T1", ""), 0},
		} {
			t.Run(by+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				f, boxes := newPool(t)
				askedBy(t, f, by, "")
				c.file(t, f)
				for i := range 30 { // 15 windows
					f.escalate(t.Context(), t0.Add(time.Duration(i+1)*f.cfg.Thresholds.QuestionEscalate/2))
				}
				if n := about(boxes["karmax"].snapshotCalls()); n != c.want {
					t.Fatalf("the orchestrator has it %d times, want %d", n, c.want)
				}
			})
		}
	}
}

// Its escalation is held for an orchestrator that is off, and the agent goes on writing.
func TestAHeldEscalationOutlivesTheAgentsNextWord(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	m, at := escalatedTo(t, f)
	if err := f.db.AddRelay(ledger.Relay{From: "agent-01", To: "operator", Task: "T1", Kind: ledger.KindProgress, Text: "halfway", At: at, Delivered: true}); err != nil {
		t.Fatal(err)
	}
	if l, err := f.QuestionsAdrift(at.Add(f.cfg.Thresholds.QuestionEscalate)); err != nil || len(l) != 1 {
		t.Fatalf("adrift: %+v %v", l, err)
	}
	if got := arrives(f, m, at); len(got) != 1 {
		t.Fatalf("it reached the orchestrator %d times", len(got))
	}
}

func TestAQuestionWithoutATaskToAnAgentThatIsAwayReachesTheOrchestrator(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	o := &outbox{}
	f.notify = o
	set(f, "agent-02", func(s *reconcile.State) { s.UnreachableSince = t0 })
	_ = f.TellKind(t.Context(), "agent-01", "agent-02", "which port?", ledger.KindQuestion, t0)
	for i := range 3 {
		f.alertHeld(t.Context(), t0.Add(f.cfg.Thresholds.HeldAlertAfter+time.Duration(i+1)*time.Minute))
	}
	if n := toldOf(boxes["karmax"], "to agent-02 has been held"); n != 1 || len(o.alerts) != 0 {
		t.Fatalf("the orchestrator has it %d times, and phones %q", n, o.alerts)
	}
}

func toldOf(b *box, words string) (n int) {
	for _, c := range b.snapshotCalls() {
		if strings.Contains(c, words) {
			n++
		}
	}
	return n
}

// The note about a held message is held itself, for an orchestrator that is off: no phone rings for it later.
func TestANoteHeldForTheOrchestratorRingsNoPhone(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	o := &outbox{}
	f.notify = o
	set(f, "agent-02", func(s *reconcile.State) { s.UnreachableSince = t0 })
	boxes["karmax"].relayErr = errors.New("relay to karmax: not delivered: no session")
	_ = f.TellKind(t.Context(), "agent-01", "agent-02", "it is done", ledger.KindReport, t0)
	for i := range 5 {
		f.alertHeld(t.Context(), t0.Add(time.Duration(i+1)*(f.cfg.Thresholds.HeldAlertAfter+time.Minute)))
	}
	if len(o.alerts) != 0 {
		t.Fatalf("phones: %q", o.alerts)
	}
	if l, err := f.QuestionsAdrift(t0.Add(24 * time.Hour)); err != nil || len(l) != 1 {
		t.Fatalf("adrift %+v %v, want the one note", l, err)
	}
}

func TestAnAgentsMessageThatWentAstrayIsToldToTheOrchestrator(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	o := &outbox{}
	f.notify = o
	now := time.Now()
	waiting := func() int {
		t.Helper()
		l, err := f.db.Pending("karmax", time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		return len(l)
	}
	boxes["agent-02"].relayErr = agent.ErrWrongSession
	_ = f.TellKind(t.Context(), "agent-01", "agent-02", "it is done", ledger.KindReport, now)
	if n := waiting(); n != 1 {
		t.Fatalf("%d notes wait for the orchestrator", n)
	}
	f.resend(t.Context(), "karmax", f.box("karmax"), now.Add(time.Minute))
	if n := toldOf(boxes["karmax"], "went to another session"); n != 1 || len(o.alerts) != 0 {
		t.Fatalf("the orchestrator has it %d times, and phones %q", n, o.alerts)
	}
	// One held for the orchestrator itself goes astray: its sender is told, and no note goes the same way.
	boxes["karmax"].relayErr = errors.New("relay to karmax: not delivered: no session")
	_ = f.TellKind(t.Context(), "agent-01", "karmax", "it is done", ledger.KindReport, now)
	boxes["karmax"].relayErr = agent.ErrWrongSession
	f.resend(t.Context(), "karmax", f.box("karmax"), now.Add(24*time.Hour))
	if n := waiting(); n != 0 || len(o.alerts) != 0 {
		t.Fatalf("%d wait, phones %q", n, o.alerts)
	}
	l, err := f.db.Pending("agent-01", time.Time{})
	if err != nil || len(l) != 1 || !strings.Contains(l[0].Text, "Your message to karmax could not be delivered") {
		t.Fatalf("its sender is told %+v %v", l, err)
	}
}
