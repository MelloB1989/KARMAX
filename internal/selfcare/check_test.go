package selfcare

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// rig is a checker on the real record of work, with a clock the test moves and
// outcomes the test makes up.
type rig struct {
	t     *testing.T
	st    *store.Store
	w     *work.Engine
	clock *worktest.Clock
	c     *Checker
	o     Options
	feed  []Outcome
	told  []string
	woken [][]work.Item
	over  []Notice
}

func newRig(t *testing.T, change ...func(*Options)) *rig {
	t.Helper()
	r := &rig{t: t, clock: worktest.NewClock()}
	r.st = worktest.Store(t, filepath.Join(t.TempDir(), "k.db"))
	r.w = worktest.Open(t, r.st, r.clock)
	r.o = Options{
		Store: r.st, Work: r.w, Now: r.clock.Now, Build: "build-1",
		Sources: []Source{func(_ context.Context, from, to time.Time) ([]Outcome, error) {
			var out []Outcome
			for _, o := range r.feed {
				if !o.At.Before(from) && o.At.Before(to) {
					out = append(out, o)
				}
			}
			return out, nil
		}},
		Tell: func(_ context.Context, n Notice) error {
			if n.Over {
				r.over = append(r.over, n)
				return nil
			}
			r.told = append(r.told, n.Title+"\n"+n.Text)
			return nil
		},
		Wake: func(_ context.Context, items []work.Item) error {
			r.woken = append(r.woken, items)
			return nil
		},
	}
	for _, f := range change {
		f(&r.o)
	}
	r.restart()
	return r
}

// restart is a new process on the same database.
func (r *rig) restart() {
	r.t.Helper()
	c, err := New(r.o)
	if err != nil {
		r.t.Fatal(err)
	}
	c.tap = newLogTap("m")
	r.c = c
}

func (r *rig) step() {
	r.t.Helper()
	r.clock.Add(10 * time.Minute)
	if err := r.c.Step(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) fail(kind, path, msg string) {
	now := r.clock.Now()
	r.feed = append(r.feed, Outcome{Kind: kind, Path: path, Message: msg, At: now, Began: now})
}

func (r *rig) works(kind, path string, n int) {
	for i := 0; i < n; i++ {
		r.clock.Add(time.Minute)
		now := r.clock.Now()
		r.feed = append(r.feed, Outcome{Kind: kind, Path: path, OK: true, At: now, Began: now})
	}
}

func (r *rig) items() []work.Item {
	r.t.Helper()
	its, err := r.w.List(context.Background(), work.Query{Boundary: Boundary, States: work.AllStates})
	if err != nil {
		r.t.Fatal(err)
	}
	return its
}

func (r *rig) one() work.Item {
	r.t.Helper()
	its := r.items()
	if len(its) != 1 {
		r.t.Fatalf("%d items, want 1: %+v", len(its), its)
	}
	return its[0]
}

func (r *rig) want(s work.State) work.Item {
	r.t.Helper()
	it := r.one()
	if it.Status != s {
		r.t.Fatalf("the item is %s, want %s: %+v", it.Status, s, it)
	}
	return it
}

var day = 24 * time.Hour

func TestOneFaultIsOneItemHoweverOftenItIsSeen(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 5; i++ {
		r.fail(KindLog, "internal/bus/bus.go", fmt.Sprintf("event %d was lost", i))
		r.fail(KindLog, "internal/bus/bus.go", fmt.Sprintf("event %d was lost", 100+i))
		r.step()
		r.step() // a check with nothing new
		r.restart()
	}
	it := r.want(work.Open)
	if it.Kind != work.KindFault || it.Boundary != "self" || it.GoneWhen.Check == "" || it.GoneWhen.Successes != 3 || it.GoneWhen.QuietS < 86400 {
		t.Errorf("item %+v", it)
	}
	if !strings.Contains(it.Title, "internal/bus/bus.go") || strings.Contains(it.Title, "104") {
		t.Errorf("title %q", it.Title)
	}
	if !strings.Contains(it.Summary, "not judged") {
		t.Errorf("without a model the item must say so: %q", it.Summary)
	}
}

func TestDifferentFaultsAreDifferentItems(t *testing.T) {
	r := newRig(t)
	r.fail(KindLog, "internal/bus/bus.go", "disk full")
	r.fail(KindLog, "internal/bus/bus.go", "queue closed")
	r.fail(KindRun, "recipe:brief", "disk full")
	r.step()
	if n := len(r.items()); n != 3 {
		t.Errorf("%d items, want 3", n)
	}
}

// Free text in an error makes a new template each time. That must not make an
// item each time.
func TestAPathWithEndlessWordingsStaysBounded(t *testing.T) {
	r := newRig(t)
	words := strings.Fields("alpha bravo carbon delta echo fox golf hotel india jade kilo lima mango nectar oscar papa quill romeo sugar tango")
	for _, w := range words {
		r.fail(KindRun, "recipe:brief", "the model answered "+w)
		r.step()
	}
	if n := len(r.items()); n > maxTemplates+1 {
		t.Errorf("%d items for one path", n)
	}
}

func TestAFaultClosesOnSilenceAndThreeSuccessesOnly(t *testing.T) {
	r := newRig(t)
	r.fail(KindRun, "recipe:brief", "no route")
	r.step()
	r.works(KindRun, "recipe:brief", 5)
	r.step()
	r.want(work.Open) // works again, but not for long enough
	r.clock.Add(day)
	r.step()
	it := r.want(work.Done)
	if it.Outcome == "" {
		t.Error("closed without saying why")
	}

	r = newRig(t)
	r.fail(KindRun, "recipe:brief", "no route")
	r.step()
	r.works(KindRun, "recipe:brief", 2)
	r.clock.Add(10 * day)
	r.step()
	r.want(work.Open) // silent, but only two successes: it may just not run
}

// A failure that comes every two days is not gone after one.
func TestARareFaultMustStayAwayThreeTimesItsUsualGap(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 4; i++ {
		// A burst is one appearance, not a gap of a second.
		for j := 0; j < 10; j++ {
			r.clock.Add(time.Second)
			r.fail(KindRun, "recipe:brief", "no route")
		}
		r.step()
		r.clock.Add(2 * day)
	}
	r.works(KindRun, "recipe:brief", 5)
	r.step()
	r.want(work.Open)
	r.clock.Add(3 * day)
	r.step()
	r.want(work.Open)
	r.clock.Add(day)
	r.step()
	r.want(work.Done)
}

func TestAReturnReopensTheSameItem(t *testing.T) {
	r := newRig(t)
	r.fail(KindRun, "recipe:brief", "no route")
	r.step()
	id := r.one().ID
	r.works(KindRun, "recipe:brief", 3)
	r.clock.Add(day)
	r.step()
	r.want(work.Done)
	r.clock.Add(2 * day)
	r.fail(KindRun, "recipe:brief", "no route")
	r.step()
	if it := r.want(work.Open); it.ID != id {
		t.Errorf("a new item %s, not %s", it.ID, id)
	}
	// And it has to prove itself again from the start.
	r.clock.Add(2 * day)
	r.step()
	r.want(work.Open)
}

// A run's failure under other words is still a failure of that run.
func TestAnotherFailureOnThePathStartsTheCountAgain(t *testing.T) {
	r := newRig(t)
	r.fail(KindRun, "recipe:brief", "no route")
	r.step()
	r.works(KindRun, "recipe:brief", 5)
	r.clock.Add(23 * time.Hour)
	r.fail(KindRun, "recipe:brief", "the way is shut")
	r.clock.Add(2 * time.Hour)
	r.step()
	for _, it := range r.items() {
		if it.Status != work.Open {
			t.Errorf("%q is %s", it.Title, it.Status)
		}
	}
}

func source(call string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		if path != "internal/bus/bus.go" {
			return nil, errors.New("no such file")
		}
		return []byte("package bus\n\nfunc f() { " + call + " }\n"), nil
	}
}

// After a new build silence proves nothing unless the message is still there
// to be heard.
func TestAMessageThatWasChangedCannotProveItselfGoneBySilence(t *testing.T) {
	const path, msg = "internal/bus/bus.go", "could not deliver"
	for name, tc := range map[string]struct {
		code func(string) ([]byte, error)
		want work.State
	}{
		"unchanged":  {source(`log.Error("could not deliver", zap.Error(err))`), work.Done},
		"checked":    {source(`log.Check(zapcore.ErrorLevel, "could not deliver")`), work.Done},
		"reworded":   {source(`log.Error("delivery did not work")`), work.Open},
		"removed":    {source(``), work.Open},
		"lowered":    {source(`log.Warn("could not deliver")`), work.Open},
		"a comment":  {source("/* log.Error(\"could not deliver\") */"), work.Open},
		"unreadable": {func(string) ([]byte, error) { return nil, errors.New("no source here") }, work.Open},
		"no source":  {nil, work.Open},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.fail(KindLog, path, msg)
			r.step()
			r.o.Build, r.o.Code = "build-2", tc.code
			r.restart()
			r.works(KindLog, path, 5)
			r.clock.Add(2 * day)
			r.step()
			r.want(tc.want)
		})
	}
}

func TestAProbeProvesWhatSilenceCannot(t *testing.T) {
	const path = "internal/bus/bus.go"
	r := newRig(t)
	var probeErr error = errors.New("still broken")
	ran := 0
	r.o.Probes = map[string]Probe{path: func(context.Context) error { ran++; return probeErr }}
	r.restart()
	r.fail(KindLog, path, "could not deliver")
	r.step()
	if ran != 0 {
		t.Error("probed a fault that is still fresh")
	}
	r.o.Build = "build-2" // and no source to look at
	r.restart()
	r.clock.Add(2 * day)
	r.step()
	r.want(work.Open)
	probeErr = nil
	r.step()
	r.step()
	r.want(work.Open) // two passes are not three successes
	r.step()
	r.want(work.Done)
}

// The record lets only the check finish or drop a fault.
func TestOnlyTheCheckClosesAFault(t *testing.T) {
	ctx := context.Background()
	me := work.Actor{Kind: work.Orchestrator, Session: "s1"}
	r := newRig(t)
	r.fail(KindLog, "internal/bus/bus.go", "could not deliver")
	r.step()
	id := r.one().ID
	r.clock.Add(2 * day)
	if _, err := r.w.Finish(ctx, work.Finish{Item: id, By: me, Outcome: "fixed", CheckPassed: true, Successes: 9}); !errors.Is(err, work.ErrChecker) {
		t.Errorf("finished by its owner: %v", err)
	}
	if _, err := r.w.Drop(ctx, id, me, "not worth it"); !errors.Is(err, work.ErrChecker) {
		t.Errorf("dropped by its owner: %v", err)
	}
	r.step()
	r.want(work.Open)
}

// A crash between closing the item and remembering it must not reopen it.
func TestClosingSurvivesACrash(t *testing.T) {
	r := newRig(t)
	r.fail(KindRun, "recipe:brief", "no route")
	r.step()
	r.works(KindRun, "recipe:brief", 3)
	r.clock.Add(day)
	r.c.crash = func(at string) bool { return at == "closed" }
	r.clock.Add(10 * time.Minute)
	if err := r.c.Step(context.Background()); err == nil {
		t.Fatal("no crash")
	}
	r.want(work.Done)
	r.restart()
	r.step()
	r.want(work.Done)
}

// A crash after the items were written and before the check remembered so must
// not count anything twice or make a second item.
func TestRecordingSurvivesACrash(t *testing.T) {
	r := newRig(t)
	r.fail(KindRun, "recipe:brief", "no route")
	r.c.crash = func(at string) bool { return at == "recorded" }
	r.clock.Add(10 * time.Minute)
	if err := r.c.Step(context.Background()); err == nil {
		t.Fatal("no crash")
	}
	r.restart()
	r.step()
	if it := r.want(work.Open); it.Count != 1 {
		t.Errorf("counted %d times", it.Count)
	}
}

func (r *rig) change(files ...string) { r.fix("", files...) }

// fix is a change made for one item.
func (r *rig) fix(item string, files ...string) {
	r.t.Helper()
	r.clock.Add(time.Minute)
	if err := r.c.Changed(Change{Kind: "code", Files: files, Item: item}); err != nil {
		r.t.Fatal(err)
	}
	r.clock.Add(time.Minute)
}

func TestThreeFailedAttemptsStopAndTellTheOperatorOnce(t *testing.T) {
	const path = "internal/bus/bus.go"
	r := newRig(t)
	broken := true
	r.o.Tell = func(_ context.Context, n Notice) error {
		if broken {
			return errors.New("no channel")
		}
		r.told = append(r.told, n.Title+n.Text)
		return nil
	}
	r.restart()
	r.fail(KindLog, path, "could not deliver")
	r.step()
	for i := 0; i < 3; i++ {
		if len(r.told) != 0 || r.one().Owner.Kind == work.Operator {
			t.Fatalf("stopped after %d attempts", i)
		}
		r.fix(r.one().ID, path)
		r.fail(KindLog, path, "could not deliver")
		r.fail(KindLog, path, "could not deliver") // one attempt fails once
		r.step()
	}
	if it := r.one(); it.Owner.Kind != work.Operator {
		t.Errorf("after three attempts the item belongs to %q", it.Owner.Kind)
	}
	broken = false
	r.restart()
	r.step() // the send that failed goes out now
	r.restart()
	r.fail(KindLog, path, "could not deliver")
	r.step()
	r.fix(r.one().ID, path)
	r.fail(KindLog, path, "could not deliver")
	r.step()
	if len(r.told) != 1 {
		t.Errorf("told %d times: %q", len(r.told), r.told)
	}
}

// A session that has the item keeps it, since only it can give it away. The
// operator hears of the fault all the same, and gets the item once it is free.
func TestTheOperatorIsToldWhileASessionHoldsTheItem(t *testing.T) {
	const path = "internal/bus/bus.go"
	r := newRig(t)
	r.fail(KindLog, path, "could not deliver")
	r.step()
	me := work.Actor{Kind: work.Orchestrator, Session: "s1"}
	won, err := r.w.Claim(context.Background(), work.Claim{Item: r.one().ID, By: me, Lease: 1000 * time.Hour})
	if err != nil || !won.Won {
		t.Fatalf("claim: %+v, %v", won, err)
	}
	for i := 0; i < 3; i++ {
		r.fix(r.one().ID, path)
		r.fail(KindLog, path, "could not deliver")
		r.step()
	}
	r.step()
	if len(r.told) != 1 {
		t.Errorf("told %q", r.told)
	}
	if it := r.one(); it.Owner.Kind != work.Orchestrator {
		t.Errorf("the item was taken from its session: %+v", it.Owner)
	}
	if _, err := r.w.Release(context.Background(), r.one().ID, me, work.Actor{}); err != nil {
		t.Fatal(err)
	}
	r.step()
	if it := r.one(); it.Owner.Kind != work.Operator || len(r.told) != 1 {
		t.Errorf("owner %+v, told %d times", it.Owner, len(r.told))
	}
	// Given back by the operator, it stays given back.
	if _, err := r.w.Release(context.Background(), r.one().ID, work.Actor{Kind: work.Operator}, work.Actor{}); err != nil {
		t.Fatal(err)
	}
	r.step()
	if it := r.one(); it.Owner.Kind == work.Operator {
		t.Error("the operator gave it back and got it again")
	}
}

func TestAChangeElsewhereIsNotAnAttempt(t *testing.T) {
	r := newRig(t)
	r.fail(KindLog, "internal/bus/bus.go", "could not deliver")
	r.step()
	for i := 0; i < 4; i++ {
		r.change("internal/other/bus.go", "docs/x.md")
		r.fail(KindLog, "internal/bus/bus.go", "could not deliver")
		r.step()
	}
	if it := r.one(); it.Owner.Kind == work.Operator || len(r.told) != 0 {
		t.Error("changes to other files were counted as attempts")
	}
}

// Work that began before the change cannot say whether the change helped.
func TestARunThatStartedBeforeTheChangeIsNotItsFailure(t *testing.T) {
	r := newRig(t)
	r.fail(KindRun, "recipe:brief", "no route")
	r.step()
	began := r.clock.Now()
	for i := 0; i < 4; i++ {
		r.fix(r.one().ID, "recipe:brief")
		now := r.clock.Now()
		r.feed = append(r.feed, Outcome{Kind: KindRun, Path: "recipe:brief", Message: "no route", At: now, Began: began})
		r.step()
	}
	if r.one().Owner.Kind == work.Operator {
		t.Error("counted runs that were already going")
	}
}

func TestANewFaultInAFixedFileIsLinkedAndInheritsTheAttempts(t *testing.T) {
	const path = "internal/bus/bus.go"
	r := newRig(t)
	r.fail(KindLog, path, "could not deliver")
	r.step()
	first := r.one().ID
	for i := 0; i < 2; i++ {
		r.fix(first, path)
		r.fail(KindLog, path, "could not deliver")
		r.step()
	}
	r.fix(first, path, "internal/bus/log.go")
	r.fail(KindLog, "internal/bus/log.go", "nil offset")
	r.step()
	var second work.Item
	for _, it := range r.items() {
		if it.ID != first {
			second = it
		}
	}
	if len(second.Related) != 1 || second.Related[0].Item != first {
		t.Fatalf("not linked: %+v", second)
	}
	r.fix(second.ID, "internal/bus/log.go")
	r.fail(KindLog, "internal/bus/log.go", "nil offset")
	r.step()
	if len(r.told) != 1 {
		t.Errorf("two inherited attempts and one of its own make three; told %d times", len(r.told))
	}
}

func decision(real float64, whose string, urgency float64) *loopkit.Decision {
	return &loopkit.Decision{Model: "test", Answers: map[string]loopkit.Answer{
		"real":    {Type: loopkit.QuestionNoul, Noul: real},
		"whose":   {Type: loopkit.QuestionChoice, Choice: whose, Confidence: 0.95, Probabilities: map[string]float64{whose: 0.95}},
		"urgency": {Type: loopkit.QuestionScore, Score: urgency, Confidence: 0.9},
	}}
}

func TestTheModelJudgesOnceAndSeesNoValues(t *testing.T) {
	r := newRig(t)
	calls := 0
	var saw string
	r.o.Decide = func(_ context.Context, state any, _ loopkit.Questions) (*loopkit.Decision, error) {
		calls++
		saw = fmt.Sprint(state)
		if calls == 1 {
			return nil, errors.New("down")
		}
		return decision(0.9, whoseKarmax, 3), nil
	}
	r.restart()
	r.fail(KindLog, "internal/bus/bus.go", `chat "a private name" was lost`)
	r.step()
	if it := r.one(); !strings.Contains(it.Summary, "not judged") {
		t.Errorf("summary %q", it.Summary)
	}
	for i := 0; i < 3; i++ {
		r.fail(KindLog, "internal/bus/bus.go", `chat "another" was lost`)
		r.step()
	}
	if it := r.one(); it.Severity != "high" || strings.Contains(it.Summary, "not judged") {
		t.Errorf("item %+v", it)
	}
	if calls != 2 {
		t.Errorf("asked %d times, want once more after the failure", calls)
	}
	if strings.Contains(saw, "private") {
		t.Errorf("the model was shown %q", saw)
	}
}

// A model may not make a fault go away.
func TestNoiseStaysAsAnItem(t *testing.T) {
	r := newRig(t)
	r.o.Decide = func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
		return decision(0.05, whoseOutside, 0), nil
	}
	r.restart()
	r.fail(KindLog, "internal/bus/bus.go", "could not deliver")
	r.step()
	if it := r.want(work.Open); it.Severity != "low" {
		t.Errorf("severity %q", it.Severity)
	}
	if len(r.woken) != 0 {
		t.Error("woke a session for noise")
	}
}

func TestWhatOnlyTheOperatorCanFixGoesToThem(t *testing.T) {
	r := newRig(t)
	r.o.Decide = func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
		return decision(0.95, whoseOperator, 2), nil
	}
	r.restart()
	r.fail(KindLog, "internal/bus/bus.go", "the sign-in was revoked")
	r.step()
	r.fail(KindLog, "internal/bus/bus.go", "the sign-in was revoked")
	r.step()
	if it := r.one(); it.Owner.Kind != work.Operator || len(r.told) != 1 {
		t.Errorf("owner %q, told %d times", it.Owner.Kind, len(r.told))
	}
}

func TestEachTellingNamesItsFault(t *testing.T) {
	r := newRig(t)
	r.fail(KindCall, "one service", "402 payment required")
	r.fail(KindCall, "another service", "402 payment required")
	r.step()
	if len(r.told) != 2 {
		t.Fatalf("told %q", r.told)
	}
	a, _, _ := strings.Cut(r.told[0], "\n")
	b, _, _ := strings.Cut(r.told[1], "\n")
	if a == b {
		t.Errorf("two alerts share the title %q", a)
	}
}

func TestAnUnownedFaultWakesASessionOnce(t *testing.T) {
	r := newRig(t)
	r.fail(KindLog, "internal/bus/bus.go", "could not deliver")
	r.step()
	r.fail(KindLog, "internal/bus/bus.go", "could not deliver")
	r.step()
	if len(r.woken) != 1 || len(r.woken[0]) != 1 {
		t.Fatalf("woken %+v", r.woken)
	}
}

func TestAFaultSomeoneHasWakesNobody(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Wake = nil })
	r.fail(KindLog, "internal/bus/bus.go", "could not deliver")
	r.step()
	if _, err := r.w.Claim(context.Background(), work.Claim{Item: r.one().ID, By: work.Actor{Kind: work.Task, Session: "t1"}}); err != nil {
		t.Fatal(err)
	}
	r.o.Wake = func(context.Context, []work.Item) error { t.Error("woken"); return nil }
	r.restart()
	r.fail(KindLog, "internal/bus/bus.go", "could not deliver")
	r.step()
}

// ── a service every event needs ─────────────────────────────────────────────

// As it happened: the decision service answered every call with "402, no
// credits". KARMAX carried on without it and wrote a warning per event. The
// model that judges faults is the one that was down.
func TestAServiceThatNeedsPayingIsFoundWithoutTheModelThatIsDown(t *testing.T) {
	down := errors.New("jev: 402 insufficient_credits: no credits left")
	r := newRig(t)
	asked := 0
	r.o.Decide = func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) { asked++; return nil, down }
	r.restart()
	r.works(KindCall, "decision model", 3)
	r.step()
	if n := len(r.items()); n != 0 {
		t.Fatalf("%d items while it works", n)
	}

	for i := 0; i < 4; i++ {
		r.fail(KindCall, "decision model", down.Error())
	}
	r.step() // one check
	it := r.one()
	if it.Severity != "high" || it.Owner.Kind != work.Operator || !strings.Contains(it.Summary, "not judged") {
		t.Errorf("severity %q, owner %q, summary %q", it.Severity, it.Owner.Kind, it.Summary)
	}
	if len(r.told) != 1 || !strings.Contains(r.told[0], "decision model") || !strings.Contains(r.told[0], "pay") {
		t.Fatalf("told %q", r.told)
	}
	if len(r.woken) != 0 {
		t.Error("woke a session for something only a person can do")
	}

	// It stays one item and one message, whatever else the outage says.
	for i := 0; i < 3; i++ {
		r.restart()
		r.fail(KindCall, "decision model", down.Error())
		r.fail(KindCall, "decision model", "context deadline exceeded")
		r.step()
	}
	r.one()
	if len(r.told) != 1 {
		t.Errorf("told %d times", len(r.told))
	}

	r.works(KindCall, "decision model", 5)
	r.step()
	r.clock.Add(day)
	r.works(KindCall, "decision model", 1)
	r.step()
	r.want(work.Done)
}

func TestAServiceIsOnlyAFaultWhenEveryCallFails(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 6; i++ {
		r.fail(KindCall, "decision model", "context deadline exceeded")
		r.works(KindCall, "decision model", 1)
		r.fail(KindCall, "decision model", "context deadline exceeded")
		r.step()
		r.works(KindCall, "decision model", 1)
		r.step()
	}
	if n := len(r.items()); n != 0 {
		t.Fatalf("%d items for single failures", n)
	}
	// Few calls: the failures add up over several checks.
	for i := 0; i < 3; i++ {
		r.fail(KindCall, "decision model", "context deadline exceeded")
		r.step()
	}
	it := r.want(work.Open)
	if it.Severity != "high" || it.Owner.Kind != "" || len(r.woken) != 1 {
		t.Errorf("item %+v, woken %d", it, len(r.woken))
	}
}

func TestWhatNeedsPaying(t *testing.T) {
	for msg, want := range map[string]bool{
		"jev: 402 insufficient_credits: no credits":     true,
		"HTTP 402 Payment Required":                     true,
		"your credit balance is too low":                true,
		"monthly billing limit reached":                 true,
		"line 402: unexpected token":                    false,
		"429 too many requests":                         false,
		"took 402ms":                                    false,
		"credits could not be shown in the film's roll": false,
	} {
		if got := needsPaying(msg); got != want {
			t.Errorf("needsPaying(%q) = %v", msg, got)
		}
	}
}

func TestAFailedReadLosesNothing(t *testing.T) {
	r := newRig(t)
	ok := r.o.Sources[0]
	broken := true
	r.o.Sources = []Source{func(ctx context.Context, from, to time.Time) ([]Outcome, error) {
		if broken {
			return nil, errors.New("disk")
		}
		return ok(ctx, from, to)
	}}
	r.restart()
	r.fail(KindRun, "recipe:brief", "no route")
	r.clock.Add(10 * time.Minute)
	if err := r.c.Step(context.Background()); err == nil {
		t.Error("a source that cannot be read was taken for good news")
	}
	broken = false
	r.step()
	r.want(work.Open)
}

func TestNewNeedsTheRecordOfWork(t *testing.T) {
	st := worktest.Store(t, ":memory:")
	if _, err := New(Options{Store: st}); err == nil {
		t.Error("no record of work")
	}
	if _, err := New(Options{Store: st, Work: work.New(st, work.Options{})}); err == nil {
		t.Error("a record that is off was accepted")
	}
}

func TestShipsAreReadFromTheirFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ships.jsonl")
	if got, err := ReadChanges(path); err != nil || got != nil {
		t.Errorf("no file: %v, %v", got, err)
	}
	if err := os.WriteFile(path, []byte(`{"id":"s1","at":5,"kind":"code","files":["internal/bus/bus.go"]}`+"\n"+`{"id":"s2","at":6,"ki`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadChanges(path); err != nil || len(got) != 1 || got[0].Files[0] != "internal/bus/bus.go" {
		t.Errorf("read %+v, %v", got, err)
	}
}

// A fault the operator dismissed is left alone while the check goes on seeing
// it, and is back when it is seen a week later.
func TestTheOperatorDismissesAFault(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	seen := func() {
		r.fail(KindLog, "internal/bus/bus.go", "could not deliver")
		r.step()
	}
	seen()
	id := r.one().ID
	if _, err := r.w.Dismiss(ctx, id, r.one().Severity, "known, harmless"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		r.clock.Add(day)
		seen()
		if it := r.want(work.Dropped); it.ID != id || it.Dismissed == nil || it.Dismissed.Reason != "known, harmless" {
			t.Fatalf("%+v", it)
		}
	}
	r.clock.Add(5 * day)
	seen()
	if it := r.want(work.Open); it.ID != id || it.Dismissed != nil {
		t.Fatalf("%+v", it)
	}

	// Worse than it was, it does not wait for the week: the same message with
	// a refused payment in it.
	r = newRig(t)
	answers := func(status string) {
		r.clock.Add(time.Hour)
		r.fail(KindRun, "recipe:brief", "the source answered status "+status)
		r.step()
	}
	answers("503")
	if _, err := r.w.Dismiss(ctx, r.one().ID, r.one().Severity, "known"); err != nil {
		t.Fatal(err)
	}
	answers("503")
	r.want(work.Dropped)
	answers("402")
	if it := r.want(work.Active); it.Dismissed != nil || it.Owner.Kind != work.Operator {
		t.Fatalf("not back, or not with who can pay: %+v", it)
	}
}
