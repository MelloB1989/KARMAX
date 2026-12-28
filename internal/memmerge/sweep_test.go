package memmerge

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type sweepRig struct {
	t    *testing.T
	s    *store.Store
	mem  *memory.Manager
	mg   *Merger
	logs *observer.ObservedLogs
	// answer makes the merges of one group, by its entries' numbers and texts.
	answer func(nums []int, texts []string) []map[string]any
	asked  []string
}

func newSweepRig(t *testing.T, mode string) *sweepRig {
	t.Helper()
	for _, k := range []string{"KARMAX_MEMORY_FACTS", "KARMAX_MEMORY_RECONCILE", "KARMAX_MEMORY_CAPTURE", "KARMAX_MEMORY_OUTBOX", "KARMAX_MEMORY_PEOPLE_DIRS"} {
		t.Setenv(k, "")
	}
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	core, logs := observer.New(zap.InfoLevel)
	r := &sweepRig{t: t, s: s, logs: logs}
	r.mem = memory.NewFactory(t.TempDir(), s, zap.NewNop()).For("", "ns")
	r.mg = New(Config{Namespace: "ns", Sweep: mode, Ask: r.ask}, s, r.mem, zap.New(core))
	return r
}

func (r *sweepRig) add(id, text string) {
	r.t.Helper()
	if err := r.s.InsertMemoryEntry(store.StoredMemoryEntry{ID: id, AgentID: "a", Namespace: "ns", Role: "user", Content: text, Tags: "[]", Category: "project"}); err != nil {
		r.t.Fatal(err)
	}
}

var groupLine = regexp.MustCompile(`(?m)^(?:GROUP (\d+)|(\d+)\. (.*))$`)

func (r *sweepRig) ask(_ context.Context, _, prompt string) (string, bool) {
	r.asked = append(r.asked, prompt)
	_, question, _ := strings.Cut(prompt, "no two entries of the group are the same fact.")
	var out []map[string]any
	var nums []int
	var texts []string
	flush := func() {
		if len(nums) > 0 {
			merges := []map[string]any{}
			if r.answer != nil {
				merges = r.answer(nums, texts)
			}
			out = append(out, map[string]any{"group": len(out) + 1, "merges": merges})
		}
		nums, texts = nil, nil
	}
	for _, m := range groupLine.FindAllStringSubmatch(question, -1) {
		if m[1] != "" {
			flush()
			continue
		}
		var n int
		fmt.Sscan(m[2], &n)
		nums, texts = append(nums, n), append(texts, m[3])
	}
	flush()
	b, _ := json.Marshal(map[string]any{"groups": out})
	return string(b), true
}

// longest merges a whole group into its longest text.
func longest(nums []int, texts []string) []map[string]any {
	fact := slices.MaxFunc(texts, func(a, b string) int { return len(a) - len(b) })
	return []map[string]any{{"fact": fact, "importance": "medium", "replaces": nums}}
}

func (r *sweepRig) rows() []store.StoredMemoryEntry {
	r.t.Helper()
	out, err := r.s.ListMemoryEntries("ns", 1<<30)
	if err != nil {
		r.t.Fatal(err)
	}
	slices.SortFunc(out, func(a, b store.StoredMemoryEntry) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func (r *sweepRig) texts() (out []string) {
	for _, e := range r.rows() {
		out = append(out, e.Content)
	}
	slices.Sort(out)
	return
}

func (r *sweepRig) tick() int {
	r.t.Helper()
	n, err := r.mg.Tick(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *sweepRig) run() string {
	rows, err := r.s.MergeUndos("ns", "")
	if err != nil || len(rows) == 0 {
		r.t.Fatalf("no merge was written down: %v", err)
	}
	return rows[0].Run
}

var teas = []string{"Omar", "Priya", "Lena", "Kofi", "Mei", "Ravi"}

// alikeNotes adds n pairs that say the same, of different subjects.
func (r *sweepRig) alikeNotes(n int) {
	for i := range n {
		w := fmt.Sprintf("falcon%c%c", 'a'+i/26, 'a'+i%26)
		r.add(fmt.Sprintf("facts/projects/%s.md#one", w), fmt.Sprintf("The %s release checklist lives in the shared drive folder", w))
		r.add(fmt.Sprintf("facts/projects/%s.md#two", w), fmt.Sprintf("The %s release checklist lives in the shared drive folder for engineers", w))
	}
}

// The stuck case: a run that merges nothing is not the next run again.
func TestTheNextRunTakesSomethingElse(t *testing.T) {
	r := newSweepRig(t, SweepOn)
	r.mg.cfg.MaxCalls = 1
	r.alikeNotes(callGroups + 3)
	r.tick()
	r.tick()
	if len(r.asked) != 2 {
		t.Fatalf("%d calls in two runs of one each", len(r.asked))
	}
	names := regexp.MustCompile(`falcon[a-z]{2}`)
	for _, n := range names.FindAllString(r.asked[1], -1) {
		if strings.Contains(r.asked[0], n) {
			t.Fatalf("%s was asked about twice", n)
		}
	}
	r.tick()
	if len(r.asked) != 2 {
		t.Fatal("a run without candidates asked the model")
	}
	// Until one of the notes changes.
	e := r.rows()[0]
	if err := r.s.UpdateMemoryEntry(e.ID, e.Content+" and testers"); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if len(r.asked) != 3 || strings.Count(r.asked[2], "\nGROUP ") != 1 {
		t.Fatalf("a changed note was not asked about alone: %d calls", len(r.asked))
	}
}

func TestARunAsksAtMostItsBudget(t *testing.T) {
	r := newSweepRig(t, SweepOn)
	r.alikeNotes(5 * callGroups)
	if r.tick(); len(r.asked) != 3 {
		t.Fatalf("%d calls, want the 3 of the default", len(r.asked))
	}
}

func TestAMergeAndItsUndoEndWhereItBegan(t *testing.T) {
	for name, fact := range map[string]string{
		"a new text":            "The falconaa nightly release checklist lives in the shared drive folder for engineers",
		"the text of a note":    "The falconaa release checklist lives in the shared drive folder for engineers",
		"with a prefix and tag": "[project][high] The falconaa release checklist lives in the shared drive folder for engineers",
	} {
		t.Run(name, func(t *testing.T) {
			r := newSweepRig(t, SweepOn)
			r.alikeNotes(1)
			if name == "a new text" { // each note has a word the other has not
				one := r.rows()[0]
				if err := r.s.UpdateMemoryEntry(one.ID, "The falconaa nightly release checklist lives in the shared drive folder"); err != nil {
					t.Fatal(err)
				}
			}
			r.add("facts/projects/other.md", "Lunch is served on the terrace")
			before := r.rows()
			r.answer = func(nums []int, _ []string) []map[string]any {
				return []map[string]any{{"fact": fact, "importance": "high", "replaces": nums}}
			}
			if n := r.tick(); n == 0 || len(r.rows()) != 2 {
				t.Fatalf("%d gone, left: %q", n, r.texts())
			}
			merges, _, left, err := r.mg.Undo(context.Background(), r.run())
			if err != nil || merges != 1 || len(left) != 0 {
				t.Fatalf("undo: %d %v %v", merges, left, err)
			}
			if after := r.rows(); !reflect.DeepEqual(before, after) {
				t.Fatalf("before %+v\nafter  %+v", before, after)
			}
			calls := len(r.asked)
			if r.tick(); len(r.asked) != calls || len(r.rows()) != 3 {
				t.Fatal("what was undone was proposed again")
			}
			if _, _, left, _ := r.mg.Undo(context.Background(), r.run()); len(left) != 1 {
				t.Fatalf("a second undo did something: %v", left)
			}
		})
	}
}

// A plan that cannot be applied is tried three times, then set aside.
func TestAPlanThatFailsIsSetAside(t *testing.T) {
	r := newSweepRig(t, SweepOn)
	r.add("facts/projects/heron.md#1", "The heron invoice of 500 dollars goes to accounting for review")
	r.add("facts/projects/heron.md#2", "The heron invoice of 500 dollars goes to accounting for a review soon")
	r.answer = func(nums []int, _ []string) []map[string]any {
		return []map[string]any{{"fact": "The heron invoice goes to accounting for review", "replaces": nums}}
	}
	for range 5 {
		r.tick()
	}
	if len(r.asked) != maxTries || len(r.rows()) != 2 {
		t.Fatalf("%d calls, notes %q", len(r.asked), r.texts())
	}
	rows, err := r.s.MergePairs("ns", store.MergeAside)
	if err != nil || len(rows) != 1 || rows[0].Tries != maxTries || !strings.Contains(rows[0].Reason, "lacks 1 number") {
		t.Fatalf("%+v %v", rows, err)
	}
	if r.logs.FilterMessageSnippet("set aside").Len() != 1 {
		t.Fatal("the log does not say that it was set aside")
	}
}

func TestAnUnreadableReplyCountsAsAFailure(t *testing.T) {
	r := newSweepRig(t, SweepOn)
	r.alikeNotes(1)
	calls := 0
	r.mg.cfg.Ask = func(context.Context, string, string) (string, bool) { calls++; return "I cannot do that", true }
	for range 5 {
		r.tick()
	}
	if calls != maxTries {
		t.Fatalf("%d calls", calls)
	}
}

// Look-alikes that are not duplicates are never even asked about.
func TestLookAlikesAreNotCandidates(t *testing.T) {
	for name, p := range map[string][2]string{
		"amount":       {"The heron contract is worth 500 dollars per month", "The heron contract is worth 700 dollars per month"},
		"unit":         {"The heron contract is worth 5 lakh for the pilot", "The heron contract is worth 5 crore for the pilot"},
		"date":         {"The heron kickoff meeting is on Nov 3 in the main office", "The heron kickoff meeting is on Nov 5 in the main office"},
		"iso date":     {"The heron kickoff meeting is on 2026-11-03 in the main office", "The heron kickoff meeting is on 2026-12-03 in the main office"},
		"weekday":      {"The heron sync happens every Monday in the main office", "The heron sync happens every Friday in the main office"},
		"person":       {"Omar approved the heron budget for the main office", "Priya approved the heron budget for the main office"},
		"person after": {"The heron budget was approved by Omar for the main office", "The heron budget was approved by Priya for the main office"},
		"small person": {"the heron budget was approved by omar for the main office", "the heron budget was approved by priya for the main office"},
		"not":          {"The heron budget was approved for the main office", "The heron budget was not approved for the main office"},
		"contraction":  {"The heron team does want the main office", "The heron team doesn't want the main office"},
		"state":        {"The heron budget was approved for the main office", "The heron budget was rejected for the main office"},
		"relative day": {"The heron budget review is tomorrow at the main office", "The heron budget review is tomorrow at the main office."},
		"address":      {"Send the heron budget to ram@example.com for the main office", "Send the heron budget to sita@example.com for the main office"},
		"script":       {"heron बजट मंजूर ओमर main office review meeting", "heron बजट मंजूर प्रिया main office review meeting"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSweepRig(t, SweepOn)
			r.answer = longest
			for i, who := range teas { // by which a name is known
				r.add(fmt.Sprintf("facts/context/tea%d.md", i), fmt.Sprintf("Yesterday's guest %s had %s", who, strings.Repeat("tea ", i+1)))
			}
			r.add("facts/projects/heron.md#1", p[0])
			r.add("facts/projects/heron.md#2", p[1])
			r.tick()
			for _, q := range r.asked {
				if strings.Contains(q, "heron") {
					t.Fatalf("asked about %q", p)
				}
			}
			if got := r.texts(); !slices.Contains(got, p[0]) || !slices.Contains(got, p[1]) {
				t.Fatalf("a note is gone: %q", got)
			}
		})
	}
}

func TestAMergedTextMustHoldEverything(t *testing.T) {
	of := []string{"Omar pays 1,500 dollars on Nov 3", "Omar pays 1500 dollars on Nov 3 2026 but not in cash"}
	var notes []store.StoredMemoryEntry
	for _, text := range append(of, "We met Omar and Priya") {
		notes = append(notes, store.StoredMemoryEntry{Content: text})
	}
	l := newLexicon(notes)
	for text, ok := range map[string]bool{
		"Omar pays 1500 dollars on 2026-11-03, not in cash":           true,
		"Omar pays 1500 dollars on 3 November 2026, never in cash":    true,
		"Omar pays 1500 dollars on Nov 3 2026 in cash":                false,
		"Omar pays 1500 dollars in 2026, not in cash":                 false,
		"The client pays 1500 dollars on Nov 3 2026, not in cash":     false,
		"Omar pays on Nov 3 2026, not in cash":                        false,
		"Omar pays 1500 dollars on Nov 3 2026 to Priya, not in cash":  false,
		"Omar pays 1500 dollars on Nov 3 2026 at 5 pm, not in cash":   false,
		"Omar pays 1500 rupees on Nov 3 2026, not in cash":            false,
		"Omar pays 1500 dollars tomorrow, on Nov 3 2026, not in cash": false,
	} {
		if why := l.unfaithful(text, of); (why == "") != ok {
			t.Errorf("%q: %q", text, why)
		}
	}
}

func TestWhatIsNeverMerged(t *testing.T) {
	const a, b = "The heron checklist lives in the shared drive folder", "The heron checklist lives in the shared drive folder for engineers"
	chat := func(who string) memory.Source { return memory.ChatSource("whatsapp", "me", who, who, "", time.Time{}) }
	for name, set := range map[string]func(r *sweepRig) [2]string{
		"rules": func(r *sweepRig) [2]string {
			return [2]string{"facts/people/omar-haddad/rules.md#1", "facts/people/omar-haddad/rules.md#2"}
		},
		"rules folder": func(r *sweepRig) [2]string { return [2]string{"rules/heron.md#1", "rules/heron.md#2"} },
		"two people": func(r *sweepRig) [2]string {
			return [2]string{"facts/people/omar-haddad/facts.md#1", "facts/people/priya-nair/facts.md#1"}
		},
		"logs": func(r *sweepRig) [2]string {
			return [2]string{"facts/context/heron/2026-10.md#1", "facts/context/heron/2026-10.md#2"}
		},
		"audiences": func(r *sweepRig) [2]string {
			ids := [2]string{"facts/projects/heron.md", "facts/projects/heron-two.md"}
			if _, err := r.mem.Save(context.Background(), memory.MemoryEntry{ID: ids[0], Role: "user", Content: a, Category: "project", Source: chat("one@chat.example")}); err != nil {
				t.Fatal(err)
			}
			if _, err := r.mem.Save(context.Background(), memory.MemoryEntry{ID: ids[1], Role: "user", Content: b, Category: "project", Source: chat("two@chat.example")}); err != nil {
				t.Fatal(err)
			}
			return [2]string{}
		},
		"pinned": func(r *sweepRig) [2]string {
			if err := r.s.InsertMemoryEntry(store.StoredMemoryEntry{ID: "facts/projects/heron.md#1", Namespace: "ns", Content: a, Tags: "[]", Pinned: true}); err != nil {
				t.Fatal(err)
			}
			return [2]string{"", "facts/projects/heron.md#2"}
		},
		"ends": func(r *sweepRig) [2]string {
			end := time.Now().Add(48 * time.Hour)
			if err := r.s.InsertMemoryEntry(store.StoredMemoryEntry{ID: "facts/projects/heron.md#1", Namespace: "ns", Content: a, Tags: "[]", ExpiresAt: &end}); err != nil {
				t.Fatal(err)
			}
			return [2]string{"", "facts/projects/heron.md#2"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSweepRig(t, SweepOn)
			r.answer = longest
			for i, id := range set(r) {
				if id != "" {
					r.add(id, []string{a, b}[i])
				}
			}
			if len(r.rows()) != 2 {
				t.Fatalf("set up: %+v", r.rows())
			}
			if r.tick(); len(r.asked) != 0 || len(r.rows()) != 2 {
				t.Fatalf("%d calls, %q", len(r.asked), r.texts())
			}
		})
	}
}

func TestShadowAsksNothingAndChangesNothing(t *testing.T) {
	r := newSweepRig(t, SweepShadow)
	r.answer = longest
	r.alikeNotes(3)
	before := r.rows()
	r.tick()
	pairs, _ := r.s.MergePairs("ns", "")
	if len(r.asked) != 0 || !reflect.DeepEqual(before, r.rows()) || len(pairs) != 0 {
		t.Fatal("shadow did something")
	}
	for _, e := range r.logs.All() {
		if s := fmt.Sprint(e.Message, e.ContextMap()); strings.Contains(s, "falcon") {
			t.Fatalf("the log holds a text or a path: %s", s)
		}
	}
	if got := r.logs.FilterMessageSnippet("looked at every note").All(); len(got) != 1 || got[0].ContextMap()["groups"] != int64(3) {
		t.Fatalf("%+v", got)
	}
}

// Unset is the pass of before: its prompt, its choice of subject, its limit.
func TestUnsetIsThePassOfBefore(t *testing.T) {
	s, ids := contosoMemory(t, 8)
	model := &pairingModel{ids: ids}
	var asked string
	mg := New(Config{Namespace: "ns", Ask: func(ctx context.Context, k, p string) (string, bool) { asked = p; return model.ask(ctx, k, p) }},
		s, memory.NewFactory(t.TempDir(), s, zap.NewNop()).For("", "ns"), zap.NewNop())
	n, err := mg.Tick(context.Background())
	if err != nil || n != 8 {
		t.Fatalf("%d gone, %v", n, err)
	}
	if !strings.HasPrefix(asked, mergePrompt+"\n\nSubject: facts/projects/contoso.md\n") && !strings.HasPrefix(asked, mergePrompt+"\n\nSubject: contoso\nEntries:\n1. Contoso renewal note") {
		t.Fatalf("another question: %.200q", asked[len(mergePrompt):])
	}
	undo, _ := s.MergeUndos("ns", "")
	pairs, _ := s.MergePairs("ns", "")
	if len(undo)+len(pairs) != 0 {
		t.Fatal("the pass of before wrote to the sweep's tables")
	}
}

// Why the live pass stood still: a cluster of 27 entries is given 28 times 30
// seconds, which is all of a run, so it is never begun. It is carried from run
// to run, and what is behind it with it. One of 26 fits.
func TestThePassOfBeforeCarriesAClusterThatNeverFits(t *testing.T) {
	s, ids := contosoMemory(t, 29)
	mg := New(Config{Namespace: "ns"}, s, memory.NewFactory(t.TempDir(), s, zap.NewNop()).For("", "ns"), zap.NewNop())
	big := cluster{subject: "contoso", category: "project", fact: "all of it", importance: "medium", was: map[string]string{}}
	small := cluster{subject: "contoso", category: "project", fact: "two of it", importance: "medium", was: map[string]string{}}
	for i := 1; i <= 29; i++ {
		text := fmt.Sprintf("Contoso renewal note %02d", i)
		c := &big
		if i > 27 {
			c = &small
		}
		c.ids = append(c.ids, ids[text])
		c.was[ids[text]] = text
	}
	run, stop := context.WithTimeout(context.Background(), 14*time.Minute)
	defer stop()
	if mg.timeFor(run, big, 0) || !mg.timeFor(run, cluster{ids: big.ids[:26]}, 0) {
		t.Fatal("the limit is not between 26 and 27 entries")
	}
	mg.setCarry([]cluster{big, small})
	for range 9 {
		ctx, cancel := context.WithTimeout(context.Background(), 14*time.Minute) // runtime's loopRunTimeout
		n, err := mg.Tick(ctx)
		cancel()
		if err != nil || n != 0 || len(mg.carry) != 2 {
			t.Fatalf("%d gone, %d carried, %v", n, len(mg.carry), err)
		}
	}
}

// Every entry is looked at, also behind the 2000 of before.
func TestEveryEntryIsLookedAt(t *testing.T) {
	r := newSweepRig(t, SweepOn)
	r.answer = longest
	r.add("facts/projects/heron.md#1", "The heron checklist lives in the shared drive folder")
	r.add("facts/projects/heron.md#2", "The heron checklist lives in the shared drive folder for engineers")
	for i := range 4000 {
		r.add(fmt.Sprintf("facts/context/n%d.md", i), manyNotes(i))
	}
	if n := r.tick(); n != 1 || len(r.asked) != 1 || !strings.Contains(r.asked[0], "heron") {
		t.Fatalf("%d gone, %d calls", n, len(r.asked))
	}
	if got := r.logs.FilterMessageSnippet("looked at every note").All()[0].ContextMap(); got["entries"] != int64(4002) || got["beyond_the_old_limit"] != int64(2002) {
		t.Fatalf("%v", got)
	}
}

// manyNotes is a note unlike the others, of words that many notes share.
func manyNotes(i int) string {
	word := func(n int) string { return fmt.Sprintf("w%c%c", 'a'+n%26, 'a'+n/26%26) }
	return fmt.Sprintf("The %s team moved %s to %s with %s, order %d", word(i), word(i*7+3), word(i*13+5), word(i*31+11), i)
}

func TestTenThousandEntriesAreGroupedInTime(t *testing.T) {
	var entries []store.StoredMemoryEntry
	for i := range 10000 {
		text := manyNotes(i)
		if i%2 == 0 { // the worst: thousands of notes in the same words
			text = fmt.Sprintf("The nightly backup of the shared drive finished without a problem on host %d", i)
		}
		entries = append(entries, store.StoredMemoryEntry{ID: fmt.Sprintf("facts/context/n%d.md", i), Content: text})
	}
	began := time.Now()
	findGroups(entries, newLexicon(entries), func(string, string) bool { return false })
	took := time.Since(began)
	t.Logf("10,000 entries: %s", took)
	if took > 5*time.Second && !raceOn {
		t.Fatalf("took %s", took)
	}
}

func TestTheOrderOfTheListingChangesNoGroup(t *testing.T) {
	var entries []store.StoredMemoryEntry
	for i := range 60 {
		text := fmt.Sprintf("The falcon%c release checklist lives in the shared drive folder %s", 'a'+i%20, strings.Repeat("really ", i/20))
		entries = append(entries, store.StoredMemoryEntry{ID: fmt.Sprintf("facts/projects/falcon%c.md#%d", 'a'+i%20, i), Content: text})
	}
	paths := func() (out [][]string) {
		for _, g := range findGroups(entries, newLexicon(entries), func(string, string) bool { return false }) {
			var ids []string
			for _, m := range g.members {
				ids = append(ids, entries[m].ID)
			}
			out = append(out, ids)
		}
		return
	}
	first := paths()
	slices.Reverse(entries)
	if second := paths(); len(first) == 0 || !reflect.DeepEqual(first, second) {
		t.Fatalf("%v\n%v", first, second)
	}
}

func TestPlanOnlyReads(t *testing.T) {
	r := newSweepRig(t, "")
	r.alikeNotes(12)
	before := r.rows()
	p, err := r.mg.Plan(context.Background())
	if err != nil || len(p.Groups) != 12 || p.WouldGo != 12 || p.Entries != 24 {
		t.Fatalf("%+v %v", p, err)
	}
	if !reflect.DeepEqual(before, r.rows()) || len(r.asked) != 0 {
		t.Fatal("the plan did something")
	}
}
