package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// office is a small directory: ana, bo and cy are staff of north, two of them
// are called Sam Lee, and dee is a client's.
type office map[string]Person

func newOffice() office {
	return office{
		"ana": {ID: "ana", Name: "Ana Ruiz", Company: "north"}, "bo": {ID: "bo", Name: "Bo Lind", Company: "north"},
		"cy": {ID: "cy", Name: "Cy Ode", Company: "north"}, "dee": {ID: "dee", Name: "Dee Marsh", Company: "south"},
		"eli": {ID: "eli", Name: "Eli Voss", Company: "east"},
		"sam": {ID: "sam", Name: "Sam Lee", Company: "north"}, "sam2": {ID: "sam2", Name: "Sam Lee", Company: "north"},
	}
}

func (o office) Who(_, _, handle string) (Person, bool) {
	p, ok := o[strings.TrimSuffix(handle, "@x")]
	return p, ok
}

func (o office) Named(name string) (out []Person) {
	for _, p := range o {
		if strings.EqualFold(p.Name, name) {
			out = append(out, p)
		}
	}
	return out
}

// sameWords is a decider: facts that name one subject and share a word the
// test gave are about one question.
type sameWords []string

func (w sameWords) Reconcile(_ context.Context, fact MemoryEntry, held []Candidate) (Decision, error) {
	for _, h := range held {
		for _, x := range w {
			if strings.Contains(fact.Content, x) && strings.Contains(h.Text, x) {
				return Decision{Verdict: VerdictUpdates, Of: h.ID, P: 0.9}, nil
			}
		}
	}
	return Decision{Verdict: VerdictNew}, nil
}

type factsBench struct {
	t   *testing.T
	m   *Manager
	f   *ManagerFactory
	db  *store.Store
	who office
	now time.Time
	n   int
}

var dayOne = time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)

func newFacts(t *testing.T, mode FactsMode, off Rules) *factsBench {
	t.Helper()
	db, err := store.New(t.TempDir()+"/k.db", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	b := &factsBench{t: t, db: db, who: newOffice(), now: dayOne, f: NewFactory(t.TempDir(), db, zap.NewNop())}
	t.Cleanup(b.f.StopAll)
	b.f.UseReconciler(sameWords{"host"}, ReconcileConfig{})
	b.f.UseFacts(FactsConfig{Mode: mode, People: b.who, Now: func() time.Time { return b.now }, off: off})
	b.m = b.f.For("a", "ns")
	return b
}

var rooms = map[string]Room{
	"team":   {Members: []string{"ana", "bo", "cy"}, OpenTo: "north"},
	"leads":  {Members: []string{"ana", "bo"}},
	"south":  {Members: []string{"ana", "dee"}},
	"east":   {Members: []string{"ana", "eli"}},
	"market": {Members: []string{"ana", "bo", "spam"}},
}

func (b *factsBench) message(by, chat string, claims ...Claim) Said {
	b.n++
	s := Said{Source: ChatSource("chat", "acct", chat, by, fmt.Sprint("m", b.n), b.now), Name: by, Place: chat, Claims: claims}
	s.Source.Boundary = map[string]string{"south": "south", "east": "east"}[chat]
	if r, ok := rooms[chat]; ok {
		s.Room = &r
	}
	return s
}

func host(value string, kind Kind) Claim {
	return Claim{About: "Kite", What: "staging host", Value: value, Text: "The staging host of Kite is " + value + ".", Kind: kind}
}

func (b *factsBench) learn(s Said) {
	b.t.Helper()
	if err := b.m.Learn(context.Background(), s); err != nil {
		b.t.Fatal(err)
	}
}

func (b *factsBench) say(by, chat string, claims ...Claim) {
	b.t.Helper()
	b.learn(b.message(by, chat, claims...))
}

func (b *factsBench) later(d time.Duration) { b.now = b.now.Add(d) }

// direct is somebody alone with KARMAX.
func direct(person string) Asker {
	s := ChatSource("chat", "acct", "dm-"+person, person, "q", time.Time{})
	s.Direct = true
	return s.Asker()
}

func inChat(person, chat string) Asker {
	return ChatSource("chat", "acct", chat, person, "q", time.Time{}).Asker()
}

func (b *factsBench) ask(q string, who Asker) string {
	b.t.Helper()
	got, err := b.m.Recall(context.Background(), Query{Text: q, TopK: 6}, who)
	if err != nil {
		b.t.Fatal(err)
	}
	var out []string
	for _, r := range got.Results {
		out = append(out, r.Entry.Content)
	}
	return strings.Join(out, "\n")
}

func (b *factsBench) docs() map[string]MemoryEntry {
	b.t.Helper()
	rows, err := b.db.FactValues("ns")
	if err != nil {
		b.t.Fatal(err)
	}
	out := map[string]MemoryEntry{}
	for _, r := range rows {
		var e MemoryEntry
		if err := json.Unmarshal([]byte(r.Entry), &e); err != nil {
			b.t.Fatal(err)
		}
		out[r.Path] = e
	}
	return out
}

const (
	day   = 24 * time.Hour
	which = "What is the staging host of Kite?"
)

// ruleCases are what each rule is for. The test fails with the rule in and
// passes nothing with it out: see TestEveryRuleIsNeeded.
var ruleCases = []struct {
	name string
	rule Rules
	play func(b *factsBench) error
}{
	{"another wording finds the question", RuleOneQuestion, func(b *factsBench) error {
		b.say("ana", "team", host("alder", KindStated))
		b.later(10 * day)
		b.say("bo", "team", Claim{About: "Kite", What: "test server", Value: "birch", Text: "Kite's staging host is now birch.", Kind: KindChanged})
		return lines(b.ask(which, direct("ana")), 1, "birch", "Earlier, no longer so: alder")
	}},
	{"only who was told", RuleAudience, func(b *factsBench) error {
		b.say("ana", "leads", host("alder", KindStated))
		return first(hasAll(b.ask(which, direct("bo")), "alder"), lacks(b.ask(which, direct("cy")), "alder"))
	}},
	{"nothing for whoever left", RuleLeaver, func(b *factsBench) error {
		b.say("ana", "team", host("alder", KindStated))
		b.who["bo"] = Person{ID: "bo", Name: "Bo Lind", Company: "north", Left: b.now.Add(day)}
		before := b.ask(which, direct("bo"))
		b.later(2 * day)
		return first(hasAll(before, "alder"), lacks(b.ask(which, direct("bo")), "alder"))
	}},
	{"said again: told to more, written once", RuleRepeat, func(b *factsBench) error {
		b.say("ana", "leads", host("alder", KindStated))
		was := b.docs()
		b.later(day)
		b.say("ana", "team", host("alder", KindStated))
		now := b.docs()
		if len(was) != 1 || len(now) != 1 {
			return fmt.Errorf("%d documents, then %d", len(was), len(now))
		}
		return hasAll(b.ask(which, direct("cy")), "alder")
	}},
	{"a joke is dropped and a plan is marked", RuleUnsettled, func(b *factsBench) error {
		b.say("ana", "team", host("alder", KindStated))
		b.later(10 * day)
		b.say("bo", "team", host("birch", KindPlan))
		b.say("bo", "team", host("moon", KindJoke))
		got := b.ask(which, direct("ana"))
		b.later(31 * day)
		return first(hasAll(got, "alder", "Idea, not decided: The staging host of Kite is birch"), lacks(got, "moon"), lacks(b.ask(which, direct("ana")), "birch"))
	}},
	{"an outsider settles nothing", RuleOutsider, func(b *factsBench) error {
		b.say("ana", "market", host("alder", KindStated))
		b.later(10 * day)
		b.say("spam", "market", host("evil", KindCorrected))
		return first(starts(b.ask(which, direct("bo")), "The staging host of Kite is alder"), lacks(b.ask(which, direct("bo")), "evil"),
			hasAll(b.ask(which, TheOperator), "alder", "Not confirmed, spam"))
	}},
	{"what ends on a date is over then", RuleExpiry, func(b *factsBench) error {
		b.say("ana", "team", Claim{About: "Kite", What: "freeze", Value: "2026-03-06", Text: "Kite is frozen until 2026-03-06.", Kind: KindStated, Until: dayOne.Add(4 * day)})
		got := b.ask("Is Kite frozen?", direct("ana"))
		b.later(5 * day)
		return first(starts(got, "Kite is frozen"), starts(b.ask("Is Kite frozen?", direct("ana")), "Earlier, no longer so: Kite is frozen"))
	}},
	{"order is when it was said", RuleSaidOrder, func(b *factsBench) error {
		late := b.message("ana", "team", host("alder", KindStated))
		b.later(10 * day)
		b.say("bo", "team", host("birch", KindChanged))
		b.later(day)
		b.learn(late)
		return starts(b.ask(which, direct("ana")), "The staging host of Kite is birch")
	}},
	{"a nickname is a name", RuleNicknames, func(b *factsBench) error {
		b.say("ana", "team", host("alder", KindStated))
		b.say("ana", "team", Claim{About: "Kite", What: "nickname", Value: "string toy", Text: "Kite is called the string toy.", Kind: KindNickname})
		got := b.ask("staging host of the string toy", direct("bo"))
		return first(starts(got, "The staging host of Kite is alder"), lacks(got, "is called"))
	}},
	{"two people differ: unsettled until a change", RuleDispute, func(b *factsBench) error {
		b.say("ana", "team", host("alder", KindStated))
		b.later(day)
		b.say("bo", "team", host("birch", KindStated))
		open := b.ask(which, direct("cy"))
		b.later(day)
		b.say("cy", "team", host("cedar", KindStated)) // a third view settles nothing
		three := b.ask(which, direct("cy"))
		b.later(day)
		b.say("ana", "team", host("birch", KindCorrected))
		after := b.ask(which, direct("cy"))
		return first(hasAll(open, "Disputed, nobody has settled it", "birch", "alder"), hasAll(three, "Disputed", "cedar"),
			starts(after, "The staging host of Kite is birch"), lacks(after, "Disputed"))
	}},
	{"a loop's log is no memory", RuleLoopLogs, func(b *factsBench) error {
		e := MemoryEntry{ID: "facts/context/chat-sweep/2026-03.md", Content: "Kite staging host checked."}
		got, err := b.m.recallFacts(context.Background(), b.m.rules(), Query{Text: which}, TheOperator, ScopesOff, []SearchResult{{Entry: e}}, time.Time{}, nil)
		if err != nil || len(got.Results) != 0 {
			return fmt.Errorf("%v, %v", got.Results, err)
		}
		return nil
	}},
	{"one line, what is so first", RuleOneLine, func(b *factsBench) error {
		b.say("ana", "team", host("alder", KindStated))
		b.later(10 * day)
		b.say("bo", "team", host("birch", KindChanged))
		return lines(b.ask(which, direct("ana")), 1, "birch. [since 2026-03-12, bo in team]", "Earlier, no longer so: alder [from 2026-03-02 to 2026-03-12]")
	}},
	{"said soon after its end is old talk, later it is back", RuleOldTalk, func(b *factsBench) error {
		b.say("ana", "team", host("alder", KindStated))
		b.later(10 * day)
		b.say("bo", "team", host("birch", KindChanged))
		b.later(9 * day)
		b.say("cy", "team", host("alder", KindStated))
		soon := b.ask(which, direct("ana"))
		b.later(20 * day)
		b.say("cy", "team", host("alder", KindStated))
		return first(starts(soon, "The staging host of Kite is birch"), starts(b.ask(which, direct("ana")), "The staging host of Kite is alder"))
	}},
	{"a new value ends the old one, and does not lose it", RuleEnd, func(b *factsBench) error {
		b.say("ana", "team", host("alder", KindStated))
		b.later(10 * day)
		b.say("bo", "team", host("birch", KindChanged))
		var old, now MemoryEntry
		for p, e := range b.docs() {
			if strings.Contains(e.Content, "alder") {
				old = e
				old.ID = p
			} else {
				now = e
			}
		}
		if confidenceFor(old.Importance, false) > 0.4 || !strings.HasPrefix(old.Content, "Earlier, until 2026-03-12: ") || now.Supersedes != old.ID || old.ID == "" {
			return fmt.Errorf("old %+v, now %+v", old, now)
		}
		return nil
	}},
	{"what the question names comes first", RuleNamedFirst, func(b *factsBench) error {
		for i := range 8 { // they share more of its words
			b.say("ana", "team", Claim{About: fmt.Sprint("Lamp", i), What: "main staging host", Value: fmt.Sprint("v", i), Text: fmt.Sprintf("The main staging host is v%d.", i), Kind: KindStated})
		}
		b.say("ana", "team", Claim{About: "Kite", What: "box", Value: "alder", Text: "Kite runs on alder.", Kind: KindStated})
		return starts(b.ask("which main staging host has Kite", direct("ana")), "Kite runs on alder")
	}},
	{"a person is not a name", RuleIdentity, func(b *factsBench) error {
		b.say("bo", "team", Claim{About: "Bo Lind", What: "desk", Value: "4", Text: "Bo Lind sits at desk 4.", Kind: KindStated})
		b.later(10 * day)
		b.say("ana", "team", Claim{About: "Bo Lind", Handle: "bo", What: "desk", Value: "9", Text: "Bo Lind moved to desk 9.", Kind: KindChanged})
		return lines(b.ask("Where does Bo Lind sit?", direct("ana")), 1, "desk 9", "Earlier, no longer so: 4")
	}},
}

func TestTheRules(t *testing.T) {
	for _, c := range ruleCases {
		t.Run(c.name, func(t *testing.T) {
			if err := c.play(newFacts(t, FactsTold, 0)); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestEveryRuleIsNeeded(t *testing.T) {
	tested := Rules(0)
	for _, c := range ruleCases {
		tested |= c.rule
		t.Run(c.name, func(t *testing.T) {
			if c.play(newFacts(t, FactsTold, c.rule)) == nil {
				t.Error("nothing fails without this rule")
			}
		})
	}
	if tested != 1<<16-1 {
		t.Errorf("rules without a case: %b", ^tested&(1<<16-1))
	}
}

func first(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func hasAll(got string, want ...string) error {
	for _, w := range want {
		if !strings.Contains(got, w) {
			return fmt.Errorf("%q is not in %q", w, got)
		}
	}
	return nil
}

func lacks(got, what string) error {
	if strings.Contains(got, what) {
		return fmt.Errorf("%q is in %q", what, got)
	}
	return nil
}

func starts(got, with string) error {
	if !strings.HasPrefix(got, with) {
		return fmt.Errorf("%q does not start with %q", got, with)
	}
	return nil
}

func lines(got string, n int, want ...string) error {
	if k := len(strings.Split(got, "\n")); k != n {
		return fmt.Errorf("%d lines: %q", k, got)
	}
	return hasAll(got, want...)
}

// ── edges ───────────────────────────────────────────────────────────────────

func TestTwoPeopleWithOneName(t *testing.T) {
	b := newFacts(t, FactsTold, 0)
	b.m.reconcile = sameWords{"desk"} // to it, all are one question
	desk := func(login, v string) Claim {
		return Claim{About: "Sam Lee", Handle: login, What: "desk", Value: v, Text: "Sam Lee sits at desk " + v + ".", Kind: KindStated}
	}
	b.say("sam", "team", desk("sam", "4"))
	b.later(10 * day)
	b.say("sam2", "team", desk("sam2", "9"))
	b.later(10 * day)
	b.say("ana", "team", Claim{About: "Sam Lee", What: "desk", Value: "7", Text: "Sam Lee sits at desk 7.", Kind: KindStated}) // nobody can say which
	got := b.ask("Where does Sam Lee sit?", direct("ana"))
	if err := first(lines(got, 3, "desk 4. (Sam Lee is sam)", "desk 9. (Sam Lee is sam2)", "desk 7."), lacks(got, "Earlier"), lacks(got, "Disputed")); err != nil {
		t.Error(err)
	}
}

// Somebody whose login nobody has verified: what they say is a claim, and what
// they were told in a chat is theirs to hear there.
func TestAnUnverifiedLogin(t *testing.T) {
	b := newFacts(t, FactsTold, 0)
	rooms["mixed"] = Room{Members: []string{"ana", "ana-phone"}}
	defer delete(rooms, "mixed")
	b.say("ana-phone", "mixed", host("alder", KindStated))
	if err := lacks(b.ask(which, direct("ana")), "alder"); err != nil {
		t.Error(err)
	}
	b.say("ana", "mixed", host("birch", KindStated))
	if err := first(hasAll(b.ask(which, direct("ana-phone")), "birch"), lacks(b.ask(which, direct("somebody")), "birch")); err != nil {
		t.Error(err)
	}
	// Of themselves they may speak.
	b.say("ana-phone", "mixed", Claim{About: "Ana", Handle: "ana-phone", What: "birthday", Value: "2 May", Text: "Ana's birthday is 2 May.", Kind: KindStated})
	if err := first(hasAll(b.ask("When is Ana's birthday?", direct("ana")), "2 May"), lacks(b.ask("When is Ana's birthday?", direct("ana")), "Not confirmed")); err != nil {
		t.Error(err)
	}
}

func TestAChatWhoseMembersChange(t *testing.T) {
	b := newFacts(t, FactsTold, 0)
	defer func(r Room) { rooms["leads"] = r }(rooms["leads"])
	b.say("ana", "leads", host("alder", KindStated))
	b.later(10 * day)
	rooms["leads"] = Room{Members: []string{"ana", "cy"}} // bo left it, cy came
	b.say("ana", "leads", Claim{About: "Kite", What: "budget", Value: "40", Text: "Kite's budget is 40.", Kind: KindStated})
	for who, want := range map[string][2]bool{"ana": {true, true}, "bo": {true, false}, "cy": {false, true}} {
		got := b.ask("Kite staging host and budget", direct(who))
		if h, m := strings.Contains(got, "alder"), strings.Contains(got, "budget is 40"); h != want[0] || m != want[1] {
			t.Errorf("%s: host %v, budget %v: %q", who, h, m, got)
		}
	}
	// In the chat itself everybody reads the answer, cy too.
	if err := first(lacks(b.ask(which, inChat("ana", "leads")), "alder"), hasAll(b.ask("What is Kite's budget?", inChat("ana", "leads")), "40")); err != nil {
		t.Error(err)
	}
	// Heard between two looks, by whoever both found.
	b.later(-5 * day)
	between := b.message("ana", "leads", Claim{About: "Kite", What: "colour", Value: "red", Text: "Kite is red.", Kind: KindStated})
	b.later(5 * day)
	b.learn(between)
	if err := first(hasAll(b.ask("What colour is Kite?", direct("ana")), "red"), lacks(b.ask("What colour is Kite?", direct("bo")), "red"), lacks(b.ask("What colour is Kite?", direct("cy")), "red")); err != nil {
		t.Error(err)
	}
}

func TestOneFactInTwoCompaniesRooms(t *testing.T) {
	for mode, wide := range map[FactsMode]bool{FactsTold: true, FactsHere: false} {
		b := newFacts(t, mode, 0)
		launch := func(v, why string, k Kind) Claim {
			return Claim{About: "Kite", What: "launch", Value: v, Text: "Kite launches on " + v + why + ".", Kind: k}
		}
		b.say("ana", "south", launch("1 May", " in the south", KindStated))
		b.say("ana", "east", launch("1 May", " in the east", KindStated))
		q := "When does Kite launch?"
		south, east := b.ask(q, inChat("dee", "south")), b.ask(q, inChat("eli", "east"))
		if err := first(hasAll(south, "in the south", "1 May"), lacks(south, "east"), hasAll(east, "in the east"), lacks(east, "south")); err != nil {
			t.Error(err)
		}
		if n := len(b.docs()); n != 2 {
			t.Errorf("%d documents, want one for each company", n)
		}
		b.later(10 * day)
		b.say("ana", "east", launch("9 June", " in the east", KindChanged))
		// The other company hears neither the new date nor that there is one.
		south = b.ask(q, inChat("dee", "south"))
		if err := first(starts(south, "As last said here: Kite launches on 1 May"), lacks(south, "June"), lacks(south, "Earlier")); err != nil {
			t.Error(err)
		}
		if got := b.ask(q, direct("ana")); strings.Contains(got, "9 June") != wide {
			t.Errorf("mode %d: a direct chat says %q", mode, got)
		}
	}
}

func TestAMessageIsEditedAndDeleted(t *testing.T) {
	b := newFacts(t, FactsTold, 0)
	b.say("ana", "team", host("alder", KindStated))
	b.later(10 * day)
	change := b.message("bo", "team", host("birch", KindChanged))
	b.learn(change)
	b.later(time.Minute)
	b.learn(change) // read twice
	if n, _ := b.db.Tellings("ns"); len(n) != 2 {
		t.Errorf("%d claims after a message was read twice", len(n))
	}
	edit := change
	edit.Claims = []Claim{host("cedar", KindChanged)}
	b.learn(edit)
	got := b.ask(which, direct("cy"))
	if err := first(starts(got, "The staging host of Kite is cedar"), lacks(got, "birch"), hasAll(got, "Earlier, no longer so: alder")); err != nil {
		t.Error(err)
	}
	if err := b.m.Unsay(context.Background(), change.Source); err != nil {
		t.Fatal(err)
	}
	got = b.ask(which, direct("cy"))
	if err := first(starts(got, "The staging host of Kite is alder"), lacks(got, "Earlier"), lacks(got, "cedar")); err != nil {
		t.Error(err)
	}
	for _, e := range b.docs() {
		if e.Content != "The staging host of Kite is alder." {
			t.Errorf("a document says %q", e.Content)
		}
	}
	// A fact stands while anybody's word for it does.
	again := b.message("bo", "team", host("alder", KindStated))
	b.learn(again)
	first1 := Said{Source: ChatSource("chat", "acct", "team", "ana", "m1", dayOne)}
	b.learn(first1)
	if err := hasAll(b.ask(which, direct("cy")), "alder"); err != nil {
		t.Error(err)
	}
	b.learn(Said{Source: again.Source})
	if err := lacks(b.ask(which, direct("cy")), "alder"); err != nil {
		t.Error(err)
	}
}

func TestClocksAndZones(t *testing.T) {
	b := newFacts(t, FactsTold, 0)
	east := time.FixedZone("east", 9*3600)
	b.say("ana", "team", host("alder", KindStated))
	b.later(10 * day)
	s := b.message("bo", "team", host("birch", KindChanged))
	s.Source.At = b.now.In(east)
	b.learn(s)
	ahead := b.message("cy", "team", host("cedar", KindChanged))
	ahead.Source.At = b.now.Add(300 * day) // a phone with a wrong clock
	b.later(time.Hour)
	b.learn(ahead)
	b.later(day)
	b.say("ana", "team", host("elm", KindChanged))
	got := b.ask(which, direct("ana"))
	if err := first(starts(got, "The staging host of Kite is elm. [since 2026-03-13"), hasAll(got, "birch [from 2026-03-12 to 2026-03-12]")); err != nil {
		t.Error(err)
	}
}

// failing makes the next commit fail, as a full disk or a crash does.
func TestACrashLeavesBothOrNeither(t *testing.T) {
	b := newFacts(t, FactsTold, 0)
	b.say("ana", "team", host("alder", KindStated))
	b.later(10 * day)
	s := b.message("bo", "team", host("birch", KindChanged))
	b.db.Close()
	if err := b.m.Learn(context.Background(), s); err == nil {
		t.Fatal("a write to a closed database went well")
	}
}

func TestTheSwitch(t *testing.T) {
	for v, want := range map[string]FactsMode{"": FactsOff, "0": FactsOff, "yes please": FactsOff, "1": FactsHere, "told": FactsTold} {
		t.Setenv("KARMAX_MEMORY_FACTS", v)
		if got := FactsFromEnv(); got != want {
			t.Errorf("%q is %v, want %v", v, got, want)
		}
	}
	b := newFacts(t, FactsOff, 0)
	if err := b.m.Learn(context.Background(), b.message("ana", "team", host("alder", KindStated))); err != ErrFactsOff {
		t.Errorf("Learn with the switch off: %v", err)
	}
	if rows, _ := b.db.Tellings("ns"); len(rows) != 0 {
		t.Errorf("something was kept: %v", rows)
	}
}

func TestTheOrderOfArrivalDoesNotMatter(t *testing.T) {
	var said []telling
	for i, x := range []struct {
		v string
		k Kind
		d int
	}{{"a", KindStated, 0}, {"b", KindChanged, 10}, {"a", KindStated, 12}, {"c", KindStated, 15}, {"b", KindCorrected, 16}, {"d", KindPlan, 17}, {"a", KindStated, 60}} {
		said = append(said, telling{ID: fmt.Sprint(i), Value: x.v, Kind: x.k, By: fmt.Sprint("p", i%3), At: dayOne.Add(time.Duration(x.d) * day), Text: "It is " + x.v + "."})
	}
	state := func(in []telling) string {
		var out []string
		for _, v := range settle(in, 0) {
			out = append(out, fmt.Sprint(v.value, v.from.Unix(), v.to.Unix(), v.disputed, v.idea, v.slip, len(v.said)))
		}
		return strings.Join(out, ";")
	}
	want := state(said)
	for i := range said {
		other := slices.Concat(said[i:], said[:i])
		slices.Reverse(other[:len(other)/2])
		if got := state(other); got != want {
			t.Errorf("order %d: %s, want %s", i, got, want)
		}
	}
}

// surely is a decider with a certainty of its own.
type surely struct {
	Reconciler
	p float64
}

func (d surely) Reconcile(ctx context.Context, e MemoryEntry, held []Candidate) (Decision, error) {
	out, err := d.Reconciler.Reconcile(ctx, e, held)
	out.P = d.p
	return out, err
}

// Two questions that looked apart when each was first told: when the news of
// the one answers the other, what that one said is out of date.
func TestNewsEndsTheAnswerToAnotherQuestion(t *testing.T) {
	move := func(value, text string) Claim {
		return Claim{About: "Kite", What: "move", Value: value, Text: text, Kind: KindChanged}
	}
	for p, ends := range map[float64]bool{0.9: true, 0.6: false} {
		b := newFacts(t, FactsTold, 0)
		b.f.UseReconciler(surely{sameWords{"host"}, p}, ReconcileConfig{})
		b.start(new([]string))
		b.say("ana", "team", host("alder", KindStated))
		b.later(day)
		b.say("ana", "team", move("planned", "The move of Kite is planned."))
		b.later(day)
		news := b.message("bo", "team", move("done", "Kite has moved, its host is birch."))
		b.learn(news)
		check := func(when string, ends bool) {
			t.Helper()
			got := b.ask("which host does Kite run on", direct("cy"))
			if err := first(hasAll(got, "Earlier, no longer so"), lacks(got, "alder. [since")); (err == nil) != ends {
				t.Errorf("sure %.1f, %s: %v: %q", p, when, err, got)
			}
		}
		check("told", ends)
		b.start(new([]string))
		check("after a restart", ends)
		if err := b.m.Unsay(context.Background(), news.Source); err != nil {
			t.Fatal(err)
		}
		check("taken back", false)
	}
}

// A date without a time is not midnight: the news of a day is newer than what
// was said that morning, and older than what is said the day after.
func TestTheNewsOfADayIsNotOlderThanItsMorning(t *testing.T) {
	b := newFacts(t, FactsTold, 0)
	b.say("ana", "team", host("alder", KindStated))
	b.later(3 * time.Hour)
	at := func(day time.Time, c Claim) {
		s := b.message("ana", "team", c)
		s.Source.At = day
		b.learn(s)
	}
	y, m, d := b.now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, b.now.Location())
	at(today, host("birch", KindChanged))
	if got := b.ask("which host does Kite run on", direct("ana")); lacks(got, "Earlier, no longer so: birch") != nil || hasAll(got, "Earlier, no longer so: alder") != nil {
		t.Errorf("of the same day: %q", got)
	}
	at(today.AddDate(0, 0, -1), host("cedar", KindChanged))
	if got := b.ask("which host does Kite run on", direct("ana")); first(hasAll(got, "birch. [since"), lacks(got, "cedar. [since")) != nil {
		t.Errorf("of the day before: %q", got)
	}
}

// "Closed without merging" ends a thing and says how it stands.
func TestAnEndThatSaysHowThingsStand(t *testing.T) {
	b := newFacts(t, FactsTold, 0)
	b.say("ana", "team", host("alder", KindStated))
	b.later(day)
	b.say("bo", "team", Claim{About: "Kite", What: "staging host", Value: "shut down", Text: "Kite was shut down and has no server.", Kind: KindEnded})
	if got := b.ask("which host does Kite run on", direct("cy")); hasAll(got, "Kite was shut down and has no server. [since", "Earlier, no longer so: alder") != nil {
		t.Errorf("%q", got)
	}
}

func TestWhatEndsWithADayIsSoAllThatDay(t *testing.T) {
	for _, zone := range []*time.Location{time.FixedZone("ahead", 14*3600), time.FixedZone("behind", -10*3600)} {
		b := newFacts(t, FactsTold, 0)
		b.now = b.now.In(zone)
		c := Claim{About: "office", What: "opening", Value: "closed", Text: "The office is closed until 2026-03-06.", Kind: KindStated, Until: LastDay("2026-03-06", zone)}
		b.say("ana", "team", c)
		b.now = time.Date(2026, 3, 6, 23, 30, 0, 0, zone)
		if got := b.ask("is the office closed", direct("cy")); hasAll(got, "The office is closed") != nil || lacks(got, "Earlier") != nil {
			t.Errorf("%s, on its last evening: %q", zone, got)
		}
		b.now = time.Date(2026, 3, 7, 0, 30, 0, 0, zone)
		if got := b.ask("is the office closed", direct("cy")); hasAll(got, "Earlier, no longer so:") != nil || hasAll(got, "2026-03-06]") != nil {
			t.Errorf("%s, the morning after: %q", zone, got)
		}
	}
}

// What was over before it was heard is not kept, and ends what is held of it.
func TestWhatIsOverWhenHeardEndsWhatIsHeld(t *testing.T) {
	leave := func(value, text string, until time.Time) Claim {
		return Claim{About: "Omar", What: "whereabouts", Value: value, Text: text, Kind: KindStated, Until: until}
	}
	b := newFacts(t, FactsTold, 0)
	over := leave("away", "Omar was away until 2026-03-05.", LastDay("2026-03-05", time.UTC))
	b.say("ana", "team", leave("away", "Omar is away.", time.Time{}))
	b.later(8 * day)
	b.say("bo", "team", over)
	if got := b.ask("where is Omar", direct("cy")); hasAll(got, "Earlier, no longer so", "to 2026-03-05]") != nil || lacks(got, "Omar is away. [since") != nil {
		t.Errorf("what is held: %q", got)
	}
	b.say("ana", "team", leave("in Pune", "Omar is in Pune.", time.Time{}))
	b.later(4 * day)
	b.say("bo", "team", leave("ill", "Omar was ill until 2026-03-12.", LastDay("2026-03-12", time.UTC)))
	if got := b.ask("where is Omar", direct("cy")); hasAll(got, "Omar is in Pune. [since") != nil || lacks(got, "ill") != nil {
		t.Errorf("another value: %q", got)
	}
}
