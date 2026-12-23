package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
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
				r.st.files[kpath] = stored
				d := c.d
				r.m.reconcile = &d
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
	m.reconcile = &decider{verdict: VerdictUpdates, of: "Friday", p: 1}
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
		r.m.reconcile = d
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
	r.m.reconcile = &decider{verdict: VerdictUpdates, of: "Friday", p: 1}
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
	r.m.reconcile = d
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
	r.st.files["incidents/kestrel.md"] = kestrel
	d := &decider{verdict: VerdictUpdates, of: "Friday", p: 1}
	r.m.reconcile = d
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
	r.m.reconcile = d
	for range 2 {
		if err := r.m.Write(LoopLog("ticker", "tick done")); err != nil {
			t.Fatal(err)
		}
	}
	if d.calls != 0 {
		t.Errorf("asked %d times", d.calls)
	}
}
