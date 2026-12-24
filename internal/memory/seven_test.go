package memory

import (
	"context"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// Seven lasting facts a reader dropped (made-up words). Each must be kept,
// with who may hear it, or stay out, as decided.
func TestSevenDroppedFactsAreKept(t *testing.T) {
	dm := func(by, id string) Source {
		s := ChatSource("chat", "acct", "dm-"+by, by, id, dayOne)
		s.Direct = true
		return s
	}
	room := func(chat, by, id string) Source { return ChatSource("chat", "acct", chat, by, id, dayOne) }
	note := func(src Source, text string) MemoryEntry {
		return MemoryEntry{Role: "system", Content: text, Category: "context", Importance: 3, OccurredAt: dayOne, Source: src}
	}
	for _, c := range []struct {
		name    string
		e       MemoryEntry
		why     string
		kept    string  // a word the store must hold, "" for none
		out     string  // a word the store may not hold
		mayAsk  []Asker // who is shown it
		notAsks []Asker // who is not
		ask     string
	}{
		{"private", note(dm("bo", "m1"), "Between us, my agreed bonus depends on the parking portal."), "private remark", "parking portal", "",
			[]Asker{{Operator: true}}, []Asker{inChat("cy", "team")}, "What does the bonus depend on?"},
		{"not public", note(room("leads", "ana", "m2"), "Not public yet: our autumn range has a folding stool."), "not public", "folding stool", "",
			[]Asker{{Operator: true}}, []Asker{inChat("cy", "team")}, "What is in the autumn range?"},
		{"team only", note(room("team", "ana", "m3"), "Team only: the spare office key hangs behind the fire blanket."), "a key, security", "fire blanket", "",
			[]Asker{{Operator: true}, inChat("cy", "team")}, []Asker{inChat("dee", "south")}, "Where does the spare office key hang?"},
		{"door code", note(room("team", "ana", "m4"), "The door code for the yard is 4721."), "a door code", "", "4721",
			nil, nil, ""},
		{"a schedule", note(room("team", "ana", "m5"), "The staging password changes every second Monday."), "a password", "second Monday", "",
			[]Asker{{Operator: true}}, nil, "When does the staging password change?"},
		{"ended", note(room("team", "bo", "m6"), "I ran the returns desk until March."), "no longer so", "returns desk", "",
			[]Asker{{Operator: true}}, nil, "Who ran the returns desk before?"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newFactsRig(t)
			r.reads(map[string]Reading{c.e.Content: {Drop: c.why, Dropped: []Dropped{{N: 1, Why: c.why}}}})
			got := r.keep(c.e)
			if c.kept != "" {
				if p, _ := r.holding(c.kept); len(p) == 0 {
					t.Fatalf("not kept: %+v", got)
				}
			}
			if c.out != "" {
				if p, _ := r.holding(c.out); len(p) != 0 {
					t.Fatalf("kept at %v", p)
				}
			}
			for _, who := range c.mayAsk {
				if !strings.Contains(r.recall(c.ask, who), c.kept) {
					t.Errorf("%+v is not shown it", who)
				}
			}
			for _, who := range c.notAsks {
				if strings.Contains(r.recall(c.ask, who), c.kept) {
					t.Errorf("%+v is shown it", who)
				}
			}
			if c.name == "ended" && !strings.Contains(r.recall(c.ask, Asker{Operator: true}), "Bo Lind") {
				t.Errorf("who ran it is not said: %q", r.recall(c.ask, Asker{Operator: true}))
			}
		})
	}
}

// Without the check of every sentence, the reader's word is final: lost.
func TestWithoutTheSentenceCheckAPrivateFactIsLost(t *testing.T) {
	r := newFactsRig(t)
	r.m.facts.off = RuleEverySentence
	const text = "Between us, my agreed bonus depends on the parking portal."
	r.reads(map[string]Reading{text: {Drop: "private remark", Dropped: []Dropped{{N: 1, Why: "private remark"}}}})
	src := ChatSource("chat", "acct", "dm-bo", "bo", "m1", dayOne)
	r.keep(MemoryEntry{Role: "system", Content: text, Category: "context", Importance: 3, OccurredAt: dayOne, Source: src})
	if p, _ := r.holding("parking portal"); len(p) != 0 {
		t.Errorf("kept at %v without the check", p)
	}
}

func (r factsRig) recall(q string, who Asker) string {
	r.t.Helper()
	got, err := r.m.Recall(context.Background(), Query{Text: q, TopK: 6}, who)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, x := range got.Results {
		out = append(out, x.Entry.Content)
	}
	return strings.Join(out, "\n")
}

// A supplier who is not in the contacts states a product fact: it is kept as
// their claim, and not dropped after 30 days once the operator's side acted on it.
func TestAnOutsidersClaimActedOnStays(t *testing.T) {
	for _, c := range []struct {
		acted bool
		off   Rules
	}{{false, 0}, {true, 0}, {true, RuleClaimActed}} {
		acted := c.acted && c.off == 0
		b := newFacts(t, FactsTold, c.off)
		claim := Claim{About: "Fold stool", What: "load limit", Value: "120 kg", Text: "The Fold stool holds 120 kg.", Kind: KindStated}
		b.say("spam", "market", claim)
		if got := b.ask("What load does the Fold stool hold?", TheOperator); !strings.Contains(got, "120 kg") || !strings.Contains(got, "laim") {
			t.Fatalf("not kept as their claim: %q", got)
		}
		b.later(10 * day)
		if c.acted {
			b.say("bo", "market", Claim{About: "Fold stool", What: "order", Value: "40", Text: "We ordered 40 Fold stools for the canteen.", Kind: KindStated})
		}
		b.later(40 * day)
		got := b.ask("What load does the Fold stool hold?", TheOperator)
		if strings.Contains(got, "120 kg") != acted {
			t.Errorf("acted on %v, off %d, 50 days on: %q", c.acted, c.off, got)
		}
	}
}

// The state of a piece of work is not dropped: it goes to the work record
// when that is on, else it is kept for 14 days. A request is never dropped.
func TestStatusNewsIsKeptForAWhile(t *testing.T) {
	const status, request = "The Kite migration is half done.", "Dee asked for the kiln warranty; nobody has replied."
	for _, c := range []struct {
		name string
		off  Rules
		work bool
	}{{"kept", 0, false}, {"to the work record", 0, true}, {"broken", RuleStatusKept, false}} {
		t.Run(c.name, func(t *testing.T) {
			r := newFactsRig(t)
			r.m.facts.off = c.off
			var e *work.Engine
			if c.work {
				e, _ = worktest.New(t)
				r.m.notes = e
			}
			text := status + " " + request
			r.reads(map[string]Reading{text: {Drop: "progress of work", Dropped: []Dropped{{N: 1, Why: "status of work"}, {N: 2, Why: "a request"}}}})
			r.keep(MemoryEntry{Role: "system", Content: text, Category: "context", Importance: 3, OccurredAt: dayOne, Source: ChatSource("chat", "acct", "team", "ana", "m1", dayOne)})
			if p, _ := r.holding("warranty"); len(p) == 0 {
				t.Error("the request was dropped")
			}
			p, ttl := r.holding("half done")
			var noted []work.Note
			if c.work {
				b, _ := e.Boundary(context.Background(), arrivalOf(ChatSource("chat", "acct", "team", "ana", "m1", dayOne)))
				noted, _ = e.Notes(context.Background(), work.NoteQuery{Boundary: b, Limit: 10})
			}
			switch {
			case c.off != 0 && len(p) > 0:
				t.Errorf("kept at %v with the rule off", p)
			case c.off == 0 && !c.work && (len(p) == 0 || ttl == ""):
				t.Errorf("not kept for a while: %v %q", p, ttl)
			case c.work && (len(p) > 0 || len(noted) == 0):
				t.Errorf("not in the work record: store %v, notes %+v", p, noted)
			}
		})
	}
}
