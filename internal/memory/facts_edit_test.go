package memory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func contents(es []MemoryEntry) string {
	var out []string
	for _, e := range es {
		out = append(out, e.Content)
	}
	return strings.Join(out, "\n")
}

// moved has alder become birch, known in the team, and the handle an answer gives.
func movedHandle(t *testing.T) (*factsBench, string) {
	b := newFacts(t, FactsTold, 0)
	b.say("ana", "team", host("alder", KindStated))
	b.later(10 * day)
	b.say("bo", "team", host("birch", KindChanged))
	got, err := b.m.Recall(context.Background(), Query{Text: which, TopK: 3}, TheOperator)
	if err != nil || len(got.Results) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	return b, got.Results[0].Entry.ID
}

func TestAFactIsReadByItsHandle(t *testing.T) {
	b, h := movedHandle(t)
	ctx := context.Background()
	if !b.m.Shown(ctx, h) || b.m.Shown(ctx, factHandle("nothing")) {
		t.Error("Shown is wrong")
	}
	for who, want := range map[string]bool{"cy": true, "dee": false} {
		e, err := b.m.As(direct(who)).Load(ctx, h)
		if err != nil || (e != nil) != want {
			t.Fatalf("%s loads %+v, %v", who, e, err)
		}
		if e != nil && (e.ID != h || !strings.HasPrefix(e.Content, "The staging host of Kite is birch") || !strings.Contains(e.Content, "Earlier, no longer so: alder")) {
			t.Errorf("%s loads %+v", who, e)
		}
	}
	if e, err := b.m.As(TheOperator).Load(ctx, factHandle("nothing")); e != nil || err != nil {
		t.Errorf("no such fact: %+v, %v", e, err)
	}
}

func TestAFactIsCorrectedByItsHandle(t *testing.T) {
	for name, edit := range map[string]func(*factsBench, context.Context, string) error{
		"correct": func(b *factsBench, ctx context.Context, h string) error {
			whole, err := b.m.Correct(WithEveryMemory(ctx), h, "The staging host of Kite is cedar.")
			if err == nil && !whole {
				err = errors.New("not replaced")
			}
			return err
		},
		"update": func(b *factsBench, ctx context.Context, h string) error {
			return b.m.Update(WithEveryMemory(ctx), h, "The staging host of Kite is cedar.")
		},
	} {
		b, h := movedHandle(t)
		b.later(day)
		if err := edit(b, WithSource(context.Background(), Internal("app")), h); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := lines(b.ask(which, TheOperator), 1, "The staging host of Kite is cedar.", "Earlier, no longer so: birch"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		// Whoever was only told the old value hears it as what was said there.
		if err := first(lines(b.ask(which, direct("cy")), 1, "As last said here: The staging host of Kite is birch"), lacks(b.ask(which, direct("cy")), "cedar")); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAStrangerCorrectsNothing(t *testing.T) {
	b, h := movedHandle(t)
	b.later(day)
	ctx := WithSource(context.Background(), ChatSource("chat", "acct", "market", "spam", "m99", b.now))
	if _, err := b.m.Correct(WithEveryMemory(ctx), h, "The staging host of Kite is evil."); err != nil {
		t.Fatal(err)
	}
	got := b.ask(which, TheOperator)
	if err := first(lines(got, 1, "The staging host of Kite is birch"), lacks(b.ask(which, direct("cy")), "evil")); err != nil {
		t.Error(err)
	}
	if i := strings.Index(got, "evil"); i >= 0 && !strings.Contains(got[:i], "Not confirmed") {
		t.Errorf("unmarked: %q", got)
	}
}

func TestAFactIsForgottenByItsHandle(t *testing.T) {
	ctx := context.Background()
	for name, forget := range map[string]func(*Manager, string) error{
		"forget": func(m *Manager, h string) error { return m.Forget(WithEveryMemory(context.Background()), h) },
		"one":    func(m *Manager, h string) error { _, err := m.ForgetFact(WithEveryMemory(ctx), h); return err },
	} {
		b, h := movedHandle(t)
		if err := forget(b.m, h); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := b.ask(which, TheOperator); strings.Contains(got, "birch") || strings.Contains(got, "alder") {
			t.Errorf("%s: %q", name, got)
		}
		if rows, err := b.db.Tellings("ns"); err != nil || len(rows) != 0 {
			t.Errorf("%s: %d documents stay, %v", name, len(rows), err)
		}
		if err := forget(b.m, h); !errors.Is(err, ErrNotStored) {
			t.Errorf("%s, again: %v", name, err)
		}
	}
}

// A list names a question once, as an answer would, and only to who was told.
func TestListsShowFactsAsAnswersDo(t *testing.T) {
	r := newFactsRig(t)
	r.alderInStore()
	r.learn(r.message("bo", host("birch", KindChanged)))
	r.save("kestrel", kestrel)
	r.settle()
	for who, want := range map[string]int{"cy": 1, "dee": 0} {
		got, err := r.m.As(direct(who)).Recent(context.Background(), 10)
		if err != nil || len(got) != want || want == 1 && !strings.HasPrefix(got[0].Content, "The staging host of Kite is birch. [since") {
			t.Errorf("%s: %q, %v", who, contents(got), err)
		}
	}
	got, err := r.m.As(TheOperator).Survey(context.Background(), 10)
	if err != nil || len(got) != 2 || !strings.Contains(contents(got), kestrel) || strings.Count(contents(got), "birch") != 1 {
		t.Errorf("the operator: %q, %v", contents(got), err)
	}
}

func TestALoopsLogIsNotWritten(t *testing.T) {
	r := newFactsRig(t)
	got, err := r.m.Save(context.Background(), LoopLog("watch", "INFORM: nothing new"))
	if err != nil || got.State != SaveLogged {
		t.Fatalf("%+v, %v", got, err)
	}
	r.settle()
	if r.st.sent() != 0 {
		t.Errorf("%d documents were written", r.st.sent())
	}
}

// Plain memories: a changed one keeps what it said, a wrong one does not, and
// a stranger's word takes nobody's place.
func TestAPlainFactThatChangedKeepsWhatWas(t *testing.T) {
	const was, now = "The Kestrel deadline is 10 October.", "The Kestrel deadline is 14 October."
	save := func(m *Manager, by, text string) Saved {
		t.Helper()
		e := fact("kestrel", text)
		e.Source = ChatSource("chat", "acct", "market", by, by+text, dayOne)
		got, err := m.Save(context.Background(), e)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, c := range []struct {
		by      string
		verdict Verdict
		state   SaveState
		want    []string
		not     string
	}{
		{"bo", VerdictUpdates, SaveReplaced, []string{now, "Earlier, no longer so since 2026-", ": " + was}, "Not confirmed"},
		{"bo", VerdictContradicts, SaveReplaced, []string{now, "Earlier, no longer so since 2026-", ": " + was}, "Not confirmed"},
		{"spam", VerdictUpdates, SaveStored, []string{was, "Not confirmed, from somebody who is not known here: " + now}, "Earlier"},
	} {
		r := newFactsRig(t)
		save(r.m, "ana", was)
		r.m.reconcile = always(c.verdict)
		if got := save(r.m, c.by, now); got.State != c.state {
			t.Errorf("%s, %s: %+v", c.by, c.verdict, got)
		}
		got, err := r.m.Recall(context.Background(), Query{Text: "Kestrel deadline", TopK: 5}, TheOperator)
		var es []MemoryEntry
		for _, x := range got.Results {
			es = append(es, x.Entry)
		}
		if e := first(err, hasAll(contents(es), c.want...), lacks(contents(es), c.not)); e != nil {
			t.Errorf("%s, %s: %v", c.by, c.verdict, e)
		}
		got, err = r.m.Recall(context.Background(), Query{Text: "Kestrel deadline", TopK: 5}, inChat("ana", "market"))
		if err != nil || c.by == "spam" && len(got.Results) != 1 {
			t.Errorf("in the chat: %+v, %v", got.Results, err)
		}
		for _, x := range got.Results {
			if c.by == "spam" && strings.Contains(x.Entry.Content, "14 October") {
				t.Errorf("the stranger's word went to the chat: %q", x.Entry.Content)
			}
		}
	}
}

type always Verdict

func (v always) Reconcile(_ context.Context, _ MemoryEntry, held []Candidate) (Decision, error) {
	return Decision{Verdict: Verdict(v), Of: held[0].ID, P: 1}, nil
}

// One switch turns on who may see and the cut around the match, never one
// without the other, whatever KARMAX_MEMORY_SCOPES says.
func TestTheCutAndTheAudienceAreOneSwitch(t *testing.T) {
	long := strings.Repeat("The office plants were watered again by the front desk. ", 12) + "The pay of Dee Marsh is 71 lakh."
	for _, scopes := range []string{"", "shadow", "on"} {
		for _, on := range []bool{false, true} {
			t.Setenv("KARMAX_MEMORY_SCOPES", scopes)
			b := newFacts(t, FactsHere, 0)
			if !on {
				b.f.UseFacts(FactsConfig{})
			}
			e := fact("office", long)
			e.Source = ChatSource("chat", "acct", "leads", "ana", "m1", b.now)
			if err := b.m.Write(e); err != nil {
				t.Fatal(err)
			}
			head := func(who Asker) string {
				got, err := b.m.Recall(context.Background(), Query{Text: "pay of Dee Marsh", TopK: 3}, who)
				if err != nil {
					t.Fatal(err)
				}
				if len(got.Results) == 0 {
					return ""
				}
				return clipText(got.Results[0].Entry.Content, 200)
			}
			if got := head(TheOperator); strings.Contains(got, "71 lakh") != on {
				t.Errorf("scopes %q, facts %v: the operator is shown %q", scopes, on, got)
			}
			if got := head(inChat("bo", "team")); on && got != "" || strings.Contains(got, "71 lakh") {
				t.Errorf("scopes %q, facts %v: another chat is shown %q", scopes, on, got)
			}
		}
	}
}

// What a tool saves goes the same way, when a reader takes it apart.
func TestANoteIsKeptAsItsFacts(t *testing.T) {
	r := newFactsRig(t)
	reads := map[string][]Claim{}
	broken := false
	r.m.facts.Read = func(_ context.Context, e MemoryEntry) (Reading, error) {
		if broken {
			return Reading{}, errors.New("no answer")
		}
		return Reading{Claims: reads[e.Content]}, nil
	}
	save := func(text string, want SaveState) Saved {
		t.Helper()
		got, err := r.m.Save(context.Background(), fact("kite", text))
		if err != nil || got.State != want {
			t.Fatalf("%q: %+v, %v", text, got, err)
		}
		r.clock.advance(day)
		return got
	}
	for v, k := range map[string]Kind{"alder": KindStated, "birch": KindChanged} {
		c := host(v, k)
		c.Asked = []string{"Where does Kite run before release?"}
		reads["note "+v] = []Claim{c}
	}
	reads["again"] = []Claim{host("birch", KindRecalled)}
	reads["joke"] = []Claim{host("the moon", KindJoke)}
	first := save("note alder", SaveQueued)
	if got := save("note birch", SaveQueued); got.ID != first.ID || !r.m.Shown(context.Background(), got.ID) {
		t.Errorf("ids %q and %q", first.ID, got.ID)
	}
	save("again", SaveSame)
	save("joke", SaveDropped)
	r.settle()
	r.st.set(func() {
		for p, d := range r.st.last {
			was := strings.HasPrefix(d.Content, "Earlier")
			if !IsFactPath(p) || !strings.Contains(strings.Join(d.Cues, "|"), "Where does Kite run before release?") || was != strings.Contains(strings.Join(d.Cues, "|"), "used to be") {
				t.Errorf("%s: %q, cues %q", p, d.Content, d.Cues)
			}
		}
		if len(r.st.last) != 2 {
			t.Errorf("%d documents", len(r.st.last))
		}
	})
	r.st.set(func() { r.st.last = nil })
	save("a long story", SaveStored)       // the reader found more than facts in it
	unsigned := fact("kite", "note birch") // nobody said it: it settles nothing
	unsigned.Source = Source{}
	if got, err := r.m.Save(context.Background(), unsigned); err != nil || got.State != SaveStored {
		t.Errorf("nobody's note: %+v, %v", got, err)
	}
	broken = true
	save("note cedar", SaveStored)
	r.st.set(func() {
		for p := range r.st.last {
			if IsFactPath(p) {
				t.Errorf("%s was written for a note that is kept as it is", p)
			}
		}
	})
}

// kites is a decider for plain memories about Kite's host: one that names the
// new value says the same, any other is out of date.
type kites struct{ value string }

func (k kites) Reconcile(_ context.Context, fact MemoryEntry, held []Candidate) (Decision, error) {
	for _, h := range held {
		if strings.Contains(h.Text, "Kite") && strings.Contains(h.Text, "host") {
			if strings.Contains(h.Text, k.value) {
				return Decision{Verdict: VerdictSame, Of: h.ID, P: 1}, nil
			}
			return Decision{Verdict: VerdictUpdates, Of: h.ID, P: 1}, nil
		}
	}
	return Decision{Verdict: VerdictNew}, nil
}

// The memories from before the rules are never rewritten, and what a new
// statement makes out of date in them is shown as that.
func TestANewValueEndsWhatPlainMemoriesSay(t *testing.T) {
	const old = "Kite uses alder as its staging host for every release."
	r := newFactsRig(t)
	r.st.set(func() {
		r.st.files["facts/projects/kite.md"] = old
		r.st.files["facts/projects/logo.md"] = "The logo of Kite is a red bird."
	})
	r.m.reconcile = kites{"birch"}
	s := r.message("bo", host("birch", KindChanged))
	r.learn(s)
	r.settle()
	shown := func() (now, was int, all string) {
		got, err := r.m.Recall(context.Background(), Query{Text: which, TopK: 5}, TheOperator)
		if err != nil {
			t.Fatal(err)
		}
		all = texts(got)
		return strings.Index(all, "host of Kite is birch"), strings.Index(all, noLonger), all
	}
	// What was is shown in the line of what is now, not in a place of its own.
	if now, was, all := shown(); now < 0 || was < now || strings.Contains(all[now:was], "\n") || !strings.Contains(all, ": "+old) || !strings.Contains(all, "red bird") || strings.Count(all, old) != 1 {
		t.Errorf("shown: %q", all)
	}
	if doc := r.st.doc("facts/projects/kite.md"); strings.Contains(doc, noLonger) || !strings.Contains(doc, old) {
		t.Errorf("the old memory was rewritten: %q", doc)
	}
	r.learn(s) // read again, it still does
	if _, was, all := shown(); was < 0 {
		t.Errorf("read again: %q", all)
	}
	if err := r.m.Unsay(context.Background(), s.Source); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.back()
	if now, was, all := shown(); now >= 0 || was >= 0 || !strings.Contains(all, old) {
		t.Errorf("taken back: %q", all)
	}
}

func TestWhatAPlainMemorySaysIsNotWrittenAgain(t *testing.T) {
	for name, c := range map[string]struct {
		from  Source // of the plain memory
		by    Source
		wrote bool
		old   bool // written before sources were kept
	}{
		"both the operator's":               {Source{}, Internal("tool"), false, false},
		"in the same chat":                  {ChatSource("chat", "acct", "team", "ana", "m1", dayOne), ChatSource("chat", "acct", "team", "bo", "m2", dayOne), false, false},
		"told to more than the old one":     {Source{}, ChatSource("chat", "acct", "team", "bo", "m2", dayOne), true, false},
		"told in another chat than it was":  {ChatSource("chat", "acct", "leads", "ana", "m1", dayOne), ChatSource("chat", "acct", "team", "bo", "m2", dayOne), true, false},
		"from before, the operator says it": {Source{}, Internal("tool"), false, true},
		"from before, a chat says it":       {Source{}, ChatSource("chat", "acct", "team", "bo", "m2", dayOne), true, true},
	} {
		r := newFactsRig(t)
		e := fact("kite", "The staging host of Kite is birch, as agreed.")
		e.Source = c.from
		if c.old {
			r.st.files["facts/projects/kite.md"] = e.Content
		} else if _, err := r.m.Save(context.Background(), e); err != nil {
			t.Fatal(err)
		}
		r.m.reconcile = kites{"birch"}
		r.st.set(func() { r.st.posts = nil })
		r.learn(Said{Source: c.by, Claims: []Claim{host("birch", KindStated)}})
		r.settle()
		if wrote := r.st.sent() > 0; wrote != c.wrote {
			t.Errorf("%s: wrote %v", name, wrote)
		}
	}
}

func TestInterleave(t *testing.T) {
	list := func(ids ...string) (out []SearchResult) {
		for _, id := range ids {
			out = append(out, SearchResult{Entry: MemoryEntry{ID: id}})
		}
		return out
	}
	q := func(n string) string { return factHandle(n) }
	var got []string
	for _, x := range interleave(list(q("a"), q("b"), q("c")), list("1", q("a"), "2", q("b"), "3")) {
		got = append(got, x.Entry.ID)
	}
	if want := []string{"1", q("a"), "2", q("b"), q("c"), "3"}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestANoteOfNobodySettlesNothing(t *testing.T) {
	r := newFactsRig(t)
	r.learn(r.message("ana", host("alder", KindStated)))
	r.m.facts.Read = func(context.Context, MemoryEntry) (Reading, error) {
		return Reading{Claims: []Claim{host("evil", KindCorrected)}}, nil
	}
	e := fact("kite", "The staging host of Kite is evil.")
	e.Source = Source{}
	if _, err := r.m.Save(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if err := hasAll(r.ask(), "The staging host of Kite is alder. [since"); err != nil {
		t.Error(err)
	}
}

// A correction says again some of what it corrects, and what its turn was shown.
func TestACorrectionIsNoBetterKnownThanWhatItCorrects(t *testing.T) {
	team := func(b *factsBench) Source { return ChatSource("chat", "acct", "team", "ana", "c1", b.now) }
	for name, x := range map[string]struct {
		said          string // where the old value was said
		read          bool   // the turn read a direct chat
		apart, unsure bool
	}{
		"said in the same chat":            {"team", false, false, false},
		"said in another chat":             {"dm-ana", false, true, false},
		"after a direct chat was read too": {"team", true, true, false},
	} {
		b := newFacts(t, FactsTold, 0)
		b.say("ana", x.said, host("alder", KindStated))
		got, err := b.m.Recall(context.Background(), Query{Text: which, TopK: 3}, TheOperator)
		if err != nil || len(got.Results) != 1 {
			t.Fatalf("%+v, %v", got, err)
		}
		b.later(day)
		from := team(b)
		from.Group = true
		ctx := InTurn(WithSource(context.Background(), from), new(Turn))
		if x.read {
			SawChat(ctx, "slack", "w", "D1")
		}
		if _, err := b.m.Correct(WithEveryMemory(ctx), got.Results[0].Entry.ID, "The staging host of Kite is cedar."); err != nil {
			t.Fatal(err)
		}
		rows, err := b.db.Tellings("ns")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range rows {
			var v telling
			if json.Unmarshal([]byte(r.Telling), &v) != nil || !strings.Contains(v.Text, "cedar") {
				continue
			}
			found = true
			if v.Source.Apart != x.apart || v.Source.Unsure != x.unsure {
				t.Errorf("%s: %+v", name, v.Source)
			}
		}
		if !found {
			t.Errorf("%s: the correction is not kept", name)
		}
	}
}
