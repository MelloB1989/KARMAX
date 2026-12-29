package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// decider answers with the verdict it is given, about the candidate holding of.
type decider struct {
	verdict Verdict
	of      string
	p       float64
	err     error
	shown   []Candidate
	calls   int
}

func (d *decider) Reconcile(_ context.Context, _ MemoryEntry, held []Candidate) (Decision, error) {
	d.calls++
	d.shown = held
	out := Decision{Verdict: d.verdict, Of: "none", P: d.p}
	for _, c := range held {
		if strings.Contains(c.Text, d.of) {
			out.Of = c.ID
		}
	}
	return out, d.err
}

const monday = "The Kestrel release moved to Monday."

// hold puts a document in the store with what is known of where it came from.
func (r *outRig) hold(path, doc string, src Source) {
	r.t.Helper()
	r.st.set(func() { r.st.files[path] = doc })
	if err := r.db.AddMemorySources(sourceRows("test-ns", path, doc, src, r.clock.now())); err != nil {
		r.t.Fatal(err)
	}
}

func TestReconcile(t *testing.T) {
	const stored = "Kestrel is the billing service.\n\n## Kestrel moved\n\n" + kestrel
	for name, c := range map[string]struct {
		d         decider
		state     SaveState
		old, new  bool
		facts     int
		remembers string
	}{
		"new":                  {decider{verdict: VerdictNew, p: 1}, "", true, true, 3, ""},
		"same":                 {decider{verdict: VerdictSame, of: "Friday", p: 1}, SaveSame, true, false, 2, ""},
		"updates":              {decider{verdict: VerdictUpdates, of: "Friday", p: 1}, SaveReplaced, false, true, 2, WhyUpdated},
		"contradicts":          {decider{verdict: VerdictContradicts, of: "Friday", p: 1}, SaveReplaced, false, true, 2, WhyContradicted},
		"not sure":             {decider{verdict: VerdictUpdates, of: "Friday", p: 0.5}, "", true, true, 3, ""},
		"cannot tell":          {decider{err: errors.New("no model")}, "", true, true, 3, ""},
		"about nothing it saw": {decider{verdict: VerdictUpdates, of: "no such text", p: 1}, "", true, true, 3, ""},
	} {
		for _, on := range []bool{true, false} {
			t.Run(name, func(t *testing.T) {
				r := newOutRig(t)
				r.restart(on)
				r.hold(kpath, stored, Internal("test"))
				d := c.d
				r.m.reconcile, r.m.reconcileCfg.Merge = &d, true
				got, err := r.m.Save(context.Background(), fact("kestrel", monday))
				if err != nil {
					t.Fatal(err)
				}
				if c.state != "" && got.State != c.state {
					t.Errorf("outbox %v: state = %q, want %q", on, got.State, c.state)
				}
				if d.calls != 1 {
					t.Errorf("asked %d times", d.calls)
				}
				r.restart(on) // a crash right after the write
				if r.recalls("Kestrel release", "Friday") != c.old || r.recalls("Kestrel release", "Monday") != c.new {
					t.Errorf("outbox %v: recall shows the wrong copies", on)
				}
				r.settle()
				doc := r.st.doc(kpath)
				if strings.Contains(doc, "Friday") != c.old || strings.Contains(doc, "Monday") != c.new || CountFacts(doc) != c.facts {
					t.Errorf("outbox %v: doc = %q", on, doc)
				}
				past, err := r.m.History(kpath)
				if err != nil {
					t.Fatal(err)
				}
				if c.remembers == "" && len(past) != 0 || c.remembers != "" && (len(past) != 1 || past[0].Was != kestrel || past[0].Became != monday || past[0].Why != c.remembers) {
					t.Errorf("outbox %v: history = %+v", on, past)
				}
			})
		}
	}
}

func TestReconcileOnTheLocalStore(t *testing.T) {
	m := localManager(t)
	if err := m.Write(fact("kestrel", kestrel)); err != nil {
		t.Fatal(err)
	}
	m.reconcile, m.reconcileCfg.Merge = &decider{verdict: VerdictUpdates, of: "Friday", p: 1}, true
	got, err := m.Save(context.Background(), fact("kestrel", monday))
	if err != nil || got.State != SaveReplaced || got.Was != kestrel {
		t.Fatalf("%+v, %v", got, err)
	}
	all, _ := m.Recent(10)
	if len(all) != 1 || all[0].Content != monday {
		t.Errorf("%+v", all)
	}
	if past, _ := m.History(got.Of); len(past) != 1 || past[0].Was != kestrel {
		t.Errorf("history = %+v", past)
	}
}

// Otherwise anyone who can write to KARMAX could rewrite what it was told
// elsewhere.
func TestAChatCannotReplaceAnothersFact(t *testing.T) {
	for name, setup := range map[string]func(*outRig){
		"the operator's":                    func(r *outRig) { r.save("kestrel", kestrel); r.settle() },
		"one from before sources were kept": func(r *outRig) { r.st.files[kpath] = kestrel },
	} {
		r := newOutRig(t)
		setup(r)
		d := &decider{verdict: VerdictContradicts, of: "Kestrel", p: 1}
		r.m.reconcile, r.m.reconcileCfg.Merge = d, true
		planted := fact("kestrel", "The Kestrel release is cancelled.")
		planted.Source = chatSource("outsider")
		if _, err := r.m.Save(context.Background(), planted); err != nil {
			t.Fatal(err)
		}
		if len(d.shown) != 0 {
			t.Errorf("%s: shown = %+v", name, d.shown)
		}
		r.settle()
		if doc := r.st.doc(kpath); !strings.Contains(doc, kestrel) {
			t.Errorf("%s: doc = %q", name, doc)
		}
	}
}

func TestReplacingAFactThatIsStillQueued(t *testing.T) {
	r := newOutRig(t)
	r.save("kestrel", kestrel)
	r.m.reconcile, r.m.reconcileCfg.Merge = &decider{verdict: VerdictUpdates, of: "Friday", p: 1}, true
	r.save("kestrel", monday)
	r.settle()
	if doc := r.st.doc(kpath); doc != monday {
		t.Errorf("doc = %q", doc)
	}
}

// Most duplicates are twins: two writers put down the same news within the
// hour, each in its own words and under its own subject.
func TestATwinStillQueuedIsShownWhateverItsWords(t *testing.T) {
	r := newOutRig(t)
	var b strings.Builder
	for i := range 12 { // each shares more words with the news than its twin does
		fmt.Fprintf(&b, "## Channel %d\n\nThe team channel says shipping day %d is the last weekday.\n\n", i, i)
	}
	r.st.files["facts/context/channel.md"] = strings.TrimSpace(b.String())
	r.save("kestrel", kestrel)
	r.save("osprey", "Osprey needs a new owner.")
	d := &decider{verdict: VerdictSame, of: "Friday", p: 1}
	r.m.reconcile, r.m.reconcileCfg.Merge = d, true
	got := r.save("shipping", "Shipping day for Kestrel is now the last weekday, says the team channel.")
	if got.State != SaveSame || got.Was != kestrel {
		t.Errorf("%+v; the decider was shown %+v", got, d.shown)
	}
	r.pass() // sent, and not yet seen in the store
	r.st.set(func() { delete(r.st.files, kpath) })
	if got := r.save("shipping", "Shipping day for Kestrel is now the last weekday, says the team channel."); got.State != SaveSame {
		t.Errorf("once sent: %+v", got)
	}
}

// A document under incidents/ ends as a whole.
func TestALastingFactDoesNotReplaceOneThatEnds(t *testing.T) {
	r := newOutRig(t)
	r.hold("incidents/kestrel.md", kestrel, Internal("test"))
	d := &decider{verdict: VerdictUpdates, of: "Friday", p: 1}
	r.m.reconcile, r.m.reconcileCfg.Merge = d, true
	if got := r.save("kestrel", monday); got.State != SaveQueued {
		t.Errorf("%+v", got)
	}
	r.settle()
	if r.st.doc("incidents/kestrel.md") != kestrel || r.st.doc(kpath) != monday {
		t.Errorf("%q and %q", r.st.doc("incidents/kestrel.md"), r.st.doc(kpath))
	}
}

func TestLoopLogsAreNotReconciled(t *testing.T) {
	r := newOutRig(t)
	d := &decider{verdict: VerdictSame, p: 1}
	r.m.reconcile, r.m.reconcileCfg.Merge = d, true
	for range 2 {
		if err := r.m.Write(LoopLog("ticker", "tick done")); err != nil {
			t.Fatal(err)
		}
	}
	if d.calls != 0 {
		t.Errorf("asked %d times", d.calls)
	}
}

// A caller that corrects writes first and forgets the old handle after. When
// the write already took the old one's place, there is nothing left to forget.
func TestForgettingTheHandleOfAFactThatWasReplacedKeepsItsReplacement(t *testing.T) {
	for _, on := range []bool{true, false} {
		r := newOutRig(t)
		r.restart(on)
		r.save("kestrel", kestrel)
		r.settle()
		r.m.reconcile, r.m.reconcileCfg.Merge = &decider{verdict: VerdictUpdates, of: "Friday", p: 1}, true
		if got := r.save("kestrel", monday); got.State != SaveReplaced {
			t.Fatalf("outbox %v: %+v", on, got)
		}
		removed, err := r.m.ForgetFact(WithEveryMemory(context.Background()), kpath)
		r.clock.advance(2 * time.Hour)
		r.settle()
		if doc := r.st.doc(kpath); !strings.Contains(doc, "Monday") {
			t.Errorf("outbox %v: forgot %v, %v; doc = %q", on, removed, err, doc)
		}
	}
	m := localManager(t)
	if err := m.Write(fact("kestrel", kestrel)); err != nil {
		t.Fatal(err)
	}
	all, _ := m.Recent(1)
	m.reconcile, m.reconcileCfg.Merge = &decider{verdict: VerdictUpdates, of: "Friday", p: 1}, true
	if _, err := m.Save(context.Background(), fact("kestrel", monday)); err != nil {
		t.Fatal(err)
	}
	_, _ = m.ForgetFact(WithEveryMemory(context.Background()), all[0].ID)
	if left, _ := m.Recent(5); len(left) != 1 || left[0].Content != monday {
		t.Errorf("local: %+v", left)
	}
}

// What says nothing of where it came from is kept as the operator's, and is
// still not the operator speaking.
func TestOnlyTheOperatorReplacesTheOperatorsFact(t *testing.T) {
	operator := Source{Channel: "chat", Chat: "me", Operator: true, Audience: AudienceOperator}
	nowhere := SourceOf(bus.Event{Kind: "webhook.received", Payload: map[string]any{"route": "a-form"}})
	for name, c := range map[string]struct {
		held, said Source
		replaced   bool
	}{
		"nobody known":           {operator, nowhere, false},
		"no source at all":       {operator, Source{}, false},
		"KARMAX's own work":      {operator, Internal("a-loop"), true},
		"the operator":           {operator, operator, true},
		"the same chat":          {chatSource("A"), chatSource("A"), true},
		"another chat":           {chatSource("A"), chatSource("B"), false},
		"the operator, a chat's": {chatSource("A"), operator, false},
	} {
		r := newOutRig(t)
		e := fact("kestrel", kestrel)
		e.Source = c.held
		if _, err := r.m.Save(context.Background(), e); err != nil {
			t.Fatal(err)
		}
		r.settle()
		r.m.reconcile, r.m.reconcileCfg.Merge = &decider{verdict: VerdictContradicts, of: "Friday", p: 1}, true
		e = fact("kestrel", "The Kestrel release is cancelled.")
		e.Source = c.said
		got, err := r.m.Save(context.Background(), e)
		if err != nil {
			t.Fatal(err)
		}
		r.settle()
		if gone := !strings.Contains(r.st.doc(kpath), kestrel); gone != c.replaced || (got.Was != "") != c.replaced {
			t.Errorf("%s: replaced = %v, told of %q", name, gone, got.Was)
		}
	}
}

// Forget by hand says so too, whichever way the handle names the fact.
func TestForgetTellsOfAFactThatWasReplaced(t *testing.T) {
	for _, several := range []bool{false, true} {
		r := newOutRig(t)
		if several {
			r.save("kestrel", "Kestrel is on call this week.")
		}
		r.save("kestrel", kestrel)
		r.settle()
		r.m.reconcile, r.m.reconcileCfg.Merge = &decider{verdict: VerdictUpdates, of: "Friday", p: 1}, true
		if got := r.save("kestrel", monday); got.State != SaveReplaced {
			t.Fatalf("%+v", got)
		}
		r.settle()
		if err := r.m.Forget(WithEveryMemory(context.Background()), kpath); !errors.Is(err, ErrReplaced) {
			t.Fatalf("several %v: %v", several, err)
		}
		if doc := r.st.doc(kpath); !strings.Contains(doc, "Monday") {
			t.Errorf("doc = %q", doc)
		}
		// Asked again, it is meant.
		if err := r.m.Forget(WithEveryMemory(context.Background()), kpath); err != nil {
			t.Error(err)
		}
	}
}
