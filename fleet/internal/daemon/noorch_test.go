package daemon

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// lone makes f a fleet without an orchestrator, as config has it.
func lone(f *Fleet) { f.cfg.Orchestrator = config.Orchestrator{None: true, Native: true} }

// loneAgain is f after a restart of fleetd.
func loneAgain(t *testing.T, f *Fleet) *Fleet {
	t.Helper()
	n, err := New(f.cfg, f.db, f.box, f.push, f.notify)
	if err != nil {
		t.Fatal(err)
	}
	n.waitEvery, n.relayBackoff, n.soonEvery = f.waitEvery, f.relayBackoff, 0
	if d := f.leadDesk(); d != nil {
		n.SetLeadDesk(d)
	}
	for _, name := range f.cfg.WorkerNames() {
		n.setState(f.State(name))
	}
	return n
}

func saw(t *testing.T, f *Fleet, name string, at time.Time) {
	t.Helper()
	if err := f.db.SawSession(name, at); err != nil {
		t.Fatal(err)
	}
}

func texts(t *testing.T, f *Fleet, name string) (out []string) {
	t.Helper()
	ms, err := f.db.InboxOf(name, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		out = append(out, m.Text)
	}
	return out
}

func saying(l []string, words string) (n int) {
	for _, s := range l {
		if strings.Contains(s, words) {
			n++
		}
	}
	return n
}

func forPeople(t *testing.T, f *Fleet, at time.Time) int {
	t.Helper()
	l, _, err := f.QuestionsForPeople(t.Context(), at)
	if err != nil {
		t.Fatal(err)
	}
	return len(l)
}

func noHeld(t *testing.T, f *Fleet) {
	t.Helper()
	for _, to := range []string{"", "karmax"} {
		if l, err := f.db.Pending(to, time.Time{}); err != nil || len(l) != 0 {
			t.Fatalf("held for %q: %+v %v", to, l, err)
		}
	}
}

func TestWithoutAnOrchestratorTheGiverIsToldUntilItDecides(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	lone(f)
	o := &outbox{}
	f.notify = o
	window := f.cfg.Thresholds.QuestionEscalate
	askedBy(t, f, "cc-1", "")
	for _, s := range []struct {
		at          time.Duration
		has, urgent int
	}{
		{window/2 - time.Second, 1, 0}, {window / 2, 2, 0}, {window - time.Second, 2, 0}, {window, 3, 1}, {window + 59*time.Minute, 3, 1},
		{window + time.Hour, 4, 2}, {window + 2*time.Hour, 5, 3}, {window + 3*time.Hour, 6, 4}, {window + 4*time.Hour, 7, 5},
		{window + 5*time.Hour, 8, 6}, {window + 6*time.Hour, 9, 7}, {window + 7*time.Hour, 9, 7}, {window + 48*time.Hour, 9, 7},
	} {
		at := t0.Add(s.at)
		saw(t, f, "cc-1", at)
		for range 2 {
			f = loneAgain(t, f)
			f.escalate(t.Context(), at)
		}
		l := texts(t, f, "cc-1")
		if n, u := about(l), saying(l, nobodyElse); n != s.has || u != s.urgent {
			t.Fatalf("after %s: told %d times, %d of them that nobody else will, want %d and %d", s.at, n, u, s.has, s.urgent)
		}
		if n := forPeople(t, f, at); n != 0 {
			t.Fatalf("after %s: %d questions for people", s.at, n)
		}
	}
	if n := saying(boxes["agent-01"].snapshotCalls(), "best judgement"); n != 1 {
		t.Fatalf("the agent was told %d times to go on", n)
	}
	if l, err := f.QuestionsAdrift(t0.Add(48 * time.Hour)); err != nil || len(l) != 0 || len(o.alerts) != 0 {
		t.Fatalf("adrift %+v %v, alerts %q", l, err, o.alerts)
	}
	noHeld(t, f)
}

func TestAnAnswerEndsWhatTheGiverIsTold(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	lone(f)
	askedBy(t, f, "cc-1", "")
	if _, err := f.Answer(t.Context(), "T1", "cc-1", "Yes.", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.escalate(t.Context(), t0.Add(24*time.Hour))
	if n := inboxHas(t, f, "cc-1"); n != 1 || forPeople(t, f, t0.Add(24*time.Hour)) != 0 {
		t.Fatalf("told %d times", n)
	}
}

func TestABlockedAskEndsWithTheWordToGoOn(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	lone(f)
	runT1(t, f, "cc-1")
	got := make(chan AskReply, 1)
	go func() {
		r, err := f.Ask(t.Context(), "agent-01", "is the schema frozen?", time.Minute, t0)
		if err != nil {
			t.Error(err)
		}
		got <- r
	}()
	waitFor(t, func() bool { q, _ := f.OpenQuestion("T1"); return q != nil })
	before := len(boxes["agent-01"].snapshotCalls())
	f.escalate(t.Context(), t0.Add(f.cfg.Thresholds.QuestionEscalate/2)) // it is told again, which is no other question
	f.escalate(t.Context(), t0.Add(f.cfg.Thresholds.QuestionEscalate))
	r := <-got
	if r.TimedOut || !strings.Contains(r.Answer, "best judgement") {
		t.Fatalf("%+v", r)
	}
	if n := len(boxes["agent-01"].snapshotCalls()); n != before {
		t.Fatal("it was told by a message too")
	}
	if len(mustLone(t, f)) != 1 {
		t.Fatal("the question is over")
	}
}

func mustLone(t *testing.T, f *Fleet) []ledger.LoneQuestion {
	t.Helper()
	l, err := f.db.LoneQuestions()
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestAGiverThatIsGoneLeavesTheQuestionToPeopleWhereThereIsNoProject(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		from string
		gone func(*testing.T, *Fleet, time.Time)
	}{
		"a session away": {"cc-1", func(*testing.T, *Fleet, time.Time) {}},
		"a person":       {"operator", func(*testing.T, *Fleet, time.Time) {}},
		"an agent out of reach": {"agent-02", func(t *testing.T, f *Fleet, _ time.Time) {
			set(f, "agent-02", func(s *reconcile.State) { s.UnreachableSince = t0 })
		}},
		"an agent's old session": {"agent-02", func(t *testing.T, f *Fleet, at time.Time) {
			if err := f.db.EndSession(ledger.Session{ID: "s-old", Agent: "agent-02", Started: t0.Add(-time.Hour), Ended: at}); err != nil {
				t.Fatal(err)
			}
		}},
		"a session the desk has stopped": {"desk-1", func(_ *testing.T, f *Fleet, _ time.Time) {
			f.SetLeadDesk(listDesk{fakeDesk: &fakeDesk{}, l: []fleetapi.DeskSession{{Name: "desk-1"}}})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := newPool(t)
			lone(f)
			o := &outbox{}
			f.notify = o
			askedBy(t, f, c.from, "")
			c.gone(t, f, t0.Add(time.Minute))
			window := f.cfg.Thresholds.QuestionEscalate
			if n := forPeople(t, f, t0.Add(window-time.Second)); n != 0 {
				t.Fatalf("%d before the window is over", n)
			}
			f = loneAgain(t, f)
			f.escalate(t.Context(), t0.Add(window))
			if n := forPeople(t, f, t0.Add(window)); n != 1 {
				t.Fatalf("%d questions for people, want 1", n)
			}
			if len(o.alerts) != 0 {
				t.Fatalf("alerts: %q", o.alerts)
			}
			noHeld(t, f)
		})
	}
}

// listDesk is a desk with these sessions.
type listDesk struct {
	*fakeDesk
	l []fleetapi.DeskSession
}

func (d listDesk) List(_ context.Context, n int) (fleetapi.DeskList, error) {
	return fleetapi.DeskList{Sessions: d.l}, nil
}

func TestASessionThatRunsOnTheDeskIsThere(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	lone(f)
	f.SetLeadDesk(listDesk{fakeDesk: &fakeDesk{}, l: []fleetapi.DeskSession{{Name: "x", Claude: "CE458EAB-1111-2222", Running: true}}})
	askedBy(t, f, "cc-ce458eab", "")
	if n := forPeople(t, f, t0.Add(5*time.Hour)); n != 0 {
		t.Fatalf("%d questions for people", n)
	}
}

// awayGiver is wakeFleet without an orchestrator, its task T1 given by somebody who is not the lead.
func awayGiver(t *testing.T, from string) (*Fleet, *homeDesk, *outbox, ledger.Project) {
	t.Helper()
	f, d, out, p := wakeFleet(t)
	lone(f)
	raw, err := sql.Open("sqlite", filepath.Join(f.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE tasks SET assigner=? WHERE id='T1'`, from); err != nil {
		t.Fatal(err)
	}
	writes(t, f, from, ledger.KindQuestion, "is the schema frozen?", t0)
	return f, d, out, p
}

func TestTheProjectsLeadHasTheQuestionOfAGiverThatIsGone(t *testing.T) {
	t.Parallel()
	f, d, out, p := awayGiver(t, "cc-1")
	window := f.cfg.Thresholds.QuestionEscalate
	saw(t, f, "cc-1", t0.Add(time.Minute))
	f.escalate(t.Context(), t0.Add(window))
	if n := saying(texts(t, f, p.Lead), "is the schema frozen?"); n != 0 {
		t.Fatalf("the lead has it %d times while the giver is there", n)
	}
	for i := range 3 {
		f = loneAgain(t, f)
		at := t0.Add(2*window + time.Duration(i)*time.Minute)
		f.escalate(t.Context(), at)
		wakes(f, at.Add(time.Minute))
	}
	if n := saying(texts(t, f, p.Lead), nobodyElse); n != 1 {
		t.Fatalf("the lead has it %d times, want 1", n)
	}
	if n := saying(d.toldLead(), nobodyElse); n != 1 {
		t.Fatalf("the lead was woken %d times: %q", n, d.toldLead())
	}
	if n := inboxHas(t, f, "cc-1"); n < 2 {
		t.Fatalf("its giver has it %d times", n)
	}
	at := t0.Add(window + time.Hour)
	f.escalate(t.Context(), at)
	wakes(f, at.Add(time.Minute))
	if n := saying(d.toldLead(), nobodyElse); n != 2 {
		t.Fatalf("an hour later the lead was woken %d times", n)
	}
	if n := forPeople(t, f, at); n != 0 || len(out.alerts) != 0 {
		t.Fatalf("%d for people, alerts %q", n, out.alerts)
	}
}

func TestTheLeadIsNotWokenForAQuestionWhoseGiverIsThere(t *testing.T) {
	t.Parallel()
	f, d, _, _ := awayGiver(t, "cc-1")
	wakes(f, t0.Add(time.Minute))
	first := len(d.toldLead())
	for h := range 8 {
		at := t0.Add(time.Duration(h)*time.Hour + f.cfg.Thresholds.QuestionEscalate)
		saw(t, f, "cc-1", at)
		f.escalate(t.Context(), at)
		wakes(f, at.Add(time.Minute))
	}
	if n := len(d.toldLead()); n != first {
		t.Fatalf("the lead was woken %d times more: %q", n-first, d.toldLead())
	}
}

func TestAPersonsTaskOfAProjectAsksItsLeadAtOnce(t *testing.T) {
	t.Parallel()
	f, _, _, p := awayGiver(t, "operator")
	f.escalate(t.Context(), t0.Add(time.Second))
	f.escalate(t.Context(), t0.Add(2*time.Second))
	if n := saying(texts(t, f, p.Lead), "is the schema frozen?"); n != 1 {
		t.Fatalf("the lead has it %d times", n)
	}
}

func TestALeadAtRestIsWokenEachTimeAndNoPersonIs(t *testing.T) {
	t.Parallel()
	f, d, out, p := wakeFleet(t)
	lone(f)
	window := f.cfg.Thresholds.QuestionEscalate
	writes(t, f, p.Lead, ledger.KindQuestion, "is the schema frozen?", t0)
	wakes(f, t0.Add(time.Minute))
	q := open1(t, f)
	for _, after := range []time.Duration{window / 2, window, window + time.Hour, window + 2*time.Hour, window + 3*time.Hour, window + 4*time.Hour, window + 5*time.Hour, window + 6*time.Hour, window + 9*time.Hour, window + 30*time.Hour} {
		at := q.At.Add(after)
		f = loneAgain(t, f)
		f.escalate(t.Context(), at)
		f.escalate(t.Context(), at)
		wakes(f, at.Add(time.Minute))
		pr, err := f.db.Project(p.ID)
		if err != nil {
			t.Fatal(err)
		}
		f.nudgeLead(t.Context(), *pr, at.Add(20*time.Minute))
	}
	if n := saying(d.toldLead(), nobodyElse); n != 7 {
		t.Fatalf("the lead was told %d times that nobody else will, want 7: %q", n, d.toldLead())
	}
	if len(out.alerts) != 0 {
		t.Fatalf("a person was told: %q", out.alerts)
	}
}

func TestALeadWhoseProjectIsClosedIsGone(t *testing.T) {
	t.Parallel()
	f, _, _, p := wakeFleet(t)
	lone(f)
	writes(t, f, p.Lead, ledger.KindQuestion, "is the schema frozen?", t0)
	p.State = ledger.ProjectClosed
	if err := f.db.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if n := forPeople(t, f, t0.Add(f.cfg.Thresholds.QuestionEscalate)); n != 1 {
		t.Fatalf("%d questions for people", n)
	}
}

// While its project has no lead, a question is a quiet request to people. A lead that is there again hears of it at once.
func TestALeadThatIsThereAgainHearsOfTheQuestionThatPeopleHave(t *testing.T) {
	t.Parallel()
	f, _, _, p := awayGiver(t, "cc-1")
	at := t0.Add(2 * f.cfg.Thresholds.QuestionEscalate)
	led := p.Lead
	p.Lead = ""
	if err := f.db.PutProject(p); err != nil {
		t.Fatal(err)
	}
	f.escalate(t.Context(), at)
	if n := forPeople(t, f, at); n != 1 {
		t.Fatalf("%d questions for people", n)
	}
	p.Lead = led
	if err := f.db.PutProject(p); err != nil {
		t.Fatal(err)
	}
	f = loneAgain(t, f)
	at = at.Add(10 * time.Minute)
	f.escalate(t.Context(), at)
	f.escalate(t.Context(), at)
	if n := saying(texts(t, f, p.Lead), "is the schema frozen?"); n != 1 || forPeople(t, f, at) != 0 {
		t.Fatalf("the lead has it %d times", n)
	}
}

func TestWhatWasOpenBeforeIsToldToTheLeadOnceAnewAndWhatIsHeldStays(t *testing.T) {
	t.Parallel()
	f, _, d, p := func() (*Fleet, *outbox, *homeDesk, ledger.Project) { f, d, o, p := wakeFleet(t); return f, o, d, p }()
	writes(t, f, p.Lead, ledger.KindQuestion, "is the schema frozen?", t0)
	wakes(f, t0.Add(time.Minute))
	q := open1(t, f)
	id, err := f.db.BeginRelay(ledger.Relay{From: "agent-03", To: "karmax", Text: "for the orchestrator", At: t0})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.db.HoldRelay(id), f.db.MarkRetold(q.ID, t0), f.db.MarkEscalated(q.ID, t0)); err != nil {
		t.Fatal(err)
	}
	lone(f)
	f = loneAgain(t, f)
	for i := range 4 {
		at := t0.Add(48*time.Hour + time.Duration(i)*2*time.Hour)
		f.escalate(t.Context(), at)
		f.alertHeld(t.Context(), at)
		wakes(f, at.Add(time.Minute))
	}
	if n := saying(d.toldLead(), nobodyElse); n != 1 {
		t.Fatalf("the lead was told %d times, want 1", n)
	}
	if l, err := f.db.Pending("karmax", time.Time{}); err != nil || len(l) != 1 {
		t.Fatalf("held: %+v %v", l, err)
	}
	if o := f.notify.(*outbox); len(o.alerts) != 0 {
		t.Fatalf("alerts: %q", o.alerts)
	}
}

func TestAPersonsAnswerToTheRequestReachesTheAgentOnce(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	lone(f)
	q := askedBy(t, f, "cc-1", "")
	for range 2 {
		if err := f.AnswerFor(t.Context(), q.ID, ram, "Yes, it is.", t0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if n := saying(boxes["agent-01"].snapshotCalls(), "Yes, it is."); n != 1 {
		t.Fatalf("it has the answer %d times", n)
	}
	if len(mustLone(t, f)) != 0 {
		t.Fatal("the question is still open")
	}
}

func TestNothingIsKeptForAnOrchestratorThatDoesNotExist(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	lone(f)
	runT1(t, f, "cc-1")
	for _, to := range []string{"karmax", ""} {
		if err := f.TellKind(t.Context(), "agent-01", to, "hello", ledger.KindQuestion, t0); err == nil {
			t.Errorf("a message to %q was taken", to)
		}
	}
	_, e1 := f.AskOfFleet(t.Context(), "cc-1", "", "one more host", t0)
	_, e2 := f.AskOrchestrator(t.Context(), "cc-1", "x", time.Second, t0)
	_, e3 := f.SuggestShared(t.Context(), "cc-1", "x", "", t0)
	for i, err := range []error{e1, e2, e3} {
		if !errors.Is(err, ErrBadInput) {
			t.Errorf("%d: %v", i, err)
		}
	}
	noHeld(t, f)
	if slices.Contains([]bool{f.CanAnswer("")}, true) {
		t.Error("nobody can be answered")
	}
}

func TestALeadThatWasAwayIsToldOnceOfAQuestionAndNotOfOneThatIsOver(t *testing.T) {
	t.Parallel()
	for name, over := range map[string]func(*testing.T, *Fleet){
		"open": func(*testing.T, *Fleet) {},
		"closed": func(t *testing.T, f *Fleet) {
			if err := f.db.CloseTask("T1", t0.Add(6*time.Hour), "cancelled", "", ""); err != nil {
				t.Fatal(err)
			}
		},
		"answered": func(t *testing.T, f *Fleet) {
			if err := f.db.AddRelay(ledger.Relay{From: ram, To: "agent-03", Task: "T1", Kind: ledger.KindAnswer, Text: "Yes.", At: t0.Add(6 * time.Hour), Delivered: true}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, d, _, _ := awayGiver(t, "operator")
			for h := range 6 { // its session takes no words
				f.escalate(t.Context(), t0.Add(time.Duration(h)*time.Hour+f.cfg.Thresholds.QuestionEscalate))
			}
			over(t, f)
			wakes(f, t0.Add(7*time.Hour))
			want := 0
			if name == "open" {
				want = 1
			}
			if n := strings.Count(strings.Join(d.toldLead(), "\n"), nobodyElse); n != want {
				t.Fatalf("told %d times, want %d: %q", n, want, d.toldLead())
			}
		})
	}
}

func TestTheOldOrchestratorsNameTakesNothingButWhatItsTasksOwe(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	lone(f)
	if err := f.db.OpenTask("old", "agent-02", "karmax", t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := f.TellKind(t.Context(), "agent-01", "karmax", "hello", ledger.KindQuestion, t0); !errors.Is(err, errNoOrchestrator) {
		t.Fatalf("taken: %v", err)
	}
	askedBy(t, f, "karmax", "karmax")
	if n := forPeople(t, f, t0.Add(f.cfg.Thresholds.QuestionEscalate)); n != 1 {
		t.Fatalf("%d questions for people", n)
	}
}

func TestTheQuestionOfAnAgentThatIsNoLongerThereReachesItsGiver(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	lone(f)
	askedBy(t, f, "cc-1", "")
	delete(f.cfg.Agents, "agent-01")
	at := t0.Add(f.cfg.Thresholds.QuestionEscalate)
	saw(t, f, "cc-1", at)
	f.escalate(t.Context(), at)
	f.escalate(t.Context(), at)
	if n := saying(texts(t, f, "cc-1"), nobodyElse); n != 1 {
		t.Fatalf("its giver was told %d times", n)
	}
	if l := mustLone(t, f); len(l) != 1 || l[0].Carried.IsZero() {
		t.Fatalf("the word to go on is still tried: %+v", l)
	}
}
