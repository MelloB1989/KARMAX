package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// moody is a decision model that is away now and then.
type moody struct {
	Reconciler
	away  bool
	calls int
}

func (d *moody) Reconcile(ctx context.Context, e MemoryEntry, held []Candidate) (Decision, error) {
	if d.calls++; d.away {
		return Decision{}, errors.New("out of credits")
	}
	return d.Reconciler.Reconcile(ctx, e, held)
}

// moodyBench has a model that may be away, and the notices the operator got.
func moodyBench(t *testing.T, gone bool) (*factsBench, *moody, *[]string) {
	b := newFacts(t, FactsTold, 0)
	d, told := &moody{Reconciler: sameWords{"host"}, away: gone}, &[]string{}
	b.f.UseReconciler(d, ReconcileConfig{})
	b.start(told)
	return b, d, told
}

// start is the daemon starting over the same database.
func (b *factsBench) start(told *[]string) {
	b.f.UseFacts(FactsConfig{Mode: FactsTold, People: b.who, Now: func() time.Time { return b.now },
		Tell: func(_ context.Context, text string) { *told = append(*told, text) }})
}

// minutes lets the minutely job run for a while.
func (b *factsBench) minutes(n int) {
	b.t.Helper()
	for range n {
		b.later(time.Minute)
		if err := b.m.SettleFacts(context.Background()); err != nil {
			b.t.Fatal(err)
		}
	}
}

func (b *factsBench) unsettled() int {
	b.t.Helper()
	n, _, err := b.m.Unsettled()
	if err != nil {
		b.t.Fatal(err)
	}
	return n
}

// server is the host's question in other words, so that only a judgement can
// tell that it is the same one.
func server(value string) Claim {
	return Claim{About: "Kite", What: "test server", Value: value, Text: "Kite's staging host is now " + value + ".", Kind: KindChanged}
}

// both reports that both values are shown, the newer first and marked.
func both(got string) error {
	newer, older := strings.Index(got, "now birch"), strings.Index(got, "is alder")
	if newer < 0 || older < 0 || newer > older || !strings.Contains(got[:newer], unsettled) || strings.Contains(got[newer:], unsettled) {
		return fmt.Errorf("want the newer value first, alone marked as unsettled, in %q", got)
	}
	return nil
}

func settledOn(got string) error {
	line, _, _ := strings.Cut(got, "\n")
	return first(hasAll(line, "birch", "Earlier, no longer so: alder"), lacks(got, unsettled))
}

func TestTheDecisionModelIsAwayFromTheStart(t *testing.T) {
	for _, none := range []bool{false, true} {
		b, d, told := moodyBench(t, true)
		if none {
			b.f.UseReconciler(nil, ReconcileConfig{})
		}
		b.say("ana", "team", host("alder", KindStated))
		b.later(10 * day)
		b.say("bo", "team", server("birch"))
		b.minutes(30)
		if err := both(b.ask(which, direct("cy"))); err != nil {
			t.Error(err)
		}
		if b.unsettled() != 1 || len(*told) != 1 {
			t.Errorf("%d facts wait, the operator was told %q; want one of each", b.unsettled(), *told)
		}
		d.away = false
		b.f.UseReconciler(d, ReconcileConfig{})
		b.minutes(31)
		if err := settledOn(b.ask(which, direct("cy"))); err != nil || b.unsettled() != 0 {
			t.Errorf("back: %v, %d wait", err, b.unsettled())
		}
	}
}

func TestTheDecisionModelGoesAwayInTheMiddle(t *testing.T) {
	b, d, told := moodyBench(t, false)
	b.say("ana", "team", host("alder", KindStated))
	b.later(10 * day)
	d.away = true
	b.say("bo", "team", server("birch"))
	if err := both(b.ask(which, direct("cy"))); err != nil {
		t.Error(err)
	}
	// What a name decides needs no model.
	b.say("bo", "team", Claim{About: "Kite", What: "colour", Value: "red", Text: "Kite is red.", Kind: KindStated})
	b.later(day)
	b.say("bo", "team", Claim{About: "Kite", What: "colour", Value: "blue", Text: "Kite is blue.", Kind: KindChanged})
	if err := hasAll(b.ask("What colour is Kite?", direct("cy")), "blue", "Earlier, no longer so: red"); err != nil {
		t.Error(err)
	}
	d.away = false
	b.minutes(5)
	if err := settledOn(b.ask(which, direct("cy"))); err != nil || b.unsettled() != 0 {
		t.Errorf("back: %v, %d wait", err, b.unsettled())
	}
	if len(*told) != 0 {
		t.Errorf("a short absence was told: %q", *told)
	}
	// The other wording is known from now on, also without the model.
	d.away = true
	b.later(day)
	b.say("bo", "team", server("cedar"))
	if err := first(hasAll(b.ask(which, direct("cy")), "now cedar", "Earlier, no longer so: birch"), lacks(b.ask(which, direct("cy")), unsettled)); err != nil {
		t.Error(err)
	}
}

func TestAnOpenFactIsShownOnlyToWhoWasTold(t *testing.T) {
	b, d, _ := moodyBench(t, true)
	b.say("ana", "team", host("alder", KindStated))
	b.later(10 * day)
	b.say("bo", "leads", server("birch"))
	for range 2 {
		if err := first(hasAll(b.ask(which, direct("cy")), "alder"), lacks(b.ask(which, direct("cy")), "birch"), lacks(b.ask(which, direct("cy")), unsettled), lacks(b.ask(which, direct("dee")), "host")); err != nil {
			t.Error(err)
		}
		d.away = false
		b.minutes(5)
	}
	if err := hasAll(b.ask(which, direct("ana")), "birch"); err != nil {
		t.Error(err)
	}
}

func TestTheDecisionModelIsBackAfter500Facts(t *testing.T) {
	b, d, told := moodyBench(t, true)
	d.Reconciler = sameNumber{}
	fact := func(i int, what, value string) Claim {
		return Claim{About: fmt.Sprintf("Box%d", i), What: what, Value: value, Text: fmt.Sprintf("Box%d has its %s at %s.", i, what, value), Kind: KindStated}
	}
	const n = 250
	for i := range n {
		b.say("ana", "team", fact(i, "home", "alder"))
		b.later(time.Minute)
	}
	for i := range n {
		b.say("bo", "team", fact(i, "place", "birch"))
		b.later(time.Minute)
	}
	waiting := b.unsettled()
	if waiting < n || d.calls > 3 {
		t.Fatalf("%d facts wait after %d questions to a model that is away", waiting, d.calls)
	}
	b.start(told) // a restart loses none of them
	if got := b.unsettled(); got != waiting {
		t.Fatalf("%d facts wait after a restart, want %d", got, waiting)
	}
	d.away, d.calls = false, 0
	if b.minutes(1); d.calls > settleMost {
		t.Errorf("%d questions in one minute", d.calls)
	}
	b.minutes(12)
	if got := b.unsettled(); got != 0 {
		t.Fatalf("%d facts still wait", got)
	}
	for _, i := range []int{0, 7, n - 1} {
		if err := lines(b.ask(fmt.Sprintf("Where is Box%d?", i), direct("cy")), 1, "birch", "alder"); err != nil {
			t.Error(err)
		}
	}
}

// sameNumber takes what is said of one box for one question.
type sameNumber struct{}

func (sameNumber) Reconcile(_ context.Context, e MemoryEntry, held []Candidate) (Decision, error) {
	box := func(s string) string {
		for _, w := range strings.Fields(s) {
			if strings.HasPrefix(w, "Box") {
				return w
			}
		}
		return ""
	}
	for _, h := range held {
		if box(h.Text) == box(e.Content) {
			return Decision{Verdict: VerdictUpdates, Of: h.ID, P: 0.9}, nil
		}
	}
	return Decision{Verdict: VerdictNew}, nil
}

func TestTheDecisionModelIsAwayForGood(t *testing.T) {
	b, d, told := moodyBench(t, true)
	b.say("ana", "team", host("alder", KindStated))
	b.say("bo", "team", server("birch"))
	b.minutes(3 * 24 * 60)
	if d.calls > 3*48+10 {
		t.Errorf("a model that is away was asked %d times in three days", d.calls)
	}
	b.start(told)
	b.minutes(24 * 60)
	if len(*told) != 1 {
		t.Errorf("the operator was told %d times, also after a restart: %q", len(*told), *told)
	}
	if err := both(b.ask(which, direct("cy"))); err != nil {
		t.Error(err)
	}
	// Back and away again is a new absence, also when a restart hid the first.
	b.start(told)
	d.away = false
	b.minutes(5)
	d.away = true
	b.say("bo", "team", Claim{About: "Kite", What: "third host", Value: "cedar", Text: "A third host is cedar.", Kind: KindStated})
	b.minutes(60)
	if len(*told) != 2 {
		t.Errorf("told %d times, want a second notice for a second absence", len(*told))
	}
}

func TestAPlainFactWaitsForItsDecision(t *testing.T) {
	const old = "Kite uses alder as its staging host for every release."
	r := newFactsRig(t)
	r.hold("facts/projects/kite.md", old, Source{Operator: true, Channel: "note"})
	d := &moody{Reconciler: kites{"birch"}, away: true}
	r.m.reconcile = d
	e := MemoryEntry{Content: "Kite uses birch as its staging host now.", Category: "project", Tags: []string{"kite-hosts"}, Source: Source{Operator: true, Channel: "note"}}
	if _, err := r.m.Save(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	r.settle()
	shown := func() string {
		got, err := r.m.Recall(context.Background(), Query{Text: which, TopK: 5}, TheOperator)
		if err != nil {
			t.Fatal(err)
		}
		return texts(got)
	}
	if all := shown(); !strings.Contains(all, unsettled+e.Content) || !strings.Contains(all, old) || strings.Contains(all, noLonger) {
		t.Errorf("while the model is away: %q", all)
	}
	if n, _, err := r.m.Unsettled(); n != 1 || err != nil {
		t.Errorf("%d wait, %v", n, err)
	}
	d.away = false
	r.clock.advance(time.Hour)
	if err := r.m.SettleFacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if all := shown(); strings.Contains(all, unsettled) || !strings.Contains(all, noLonger) || strings.Index(all, "birch") > strings.Index(all, old) {
		t.Errorf("when it is back: %q", all)
	}
	if doc := r.st.doc("facts/projects/kite.md"); doc != old {
		t.Errorf("the old memory was rewritten: %q", doc)
	}
}
