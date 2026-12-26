package memory

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// partRig is a findRig whose store answers a question with the first part of
// each file, as the real one does with a long file. calls counts its requests.
type partRig struct {
	*outRig
	calls atomic.Int64
}

func newPartRig(t testing.TB, level string) *partRig {
	t.Helper()
	t.Setenv("KARMAX_MEMORY_NEWEST_PART", level)
	r := &partRig{outRig: findRig(t, true)}
	r.st.set(func() {
		r.st.extra = func(w http.ResponseWriter, req *http.Request) bool {
			r.calls.Add(1)
			q := req.URL.Query().Get("q")
			if !strings.HasPrefix(req.URL.Path, "/v1/retrieve") || q == "" {
				return false
			}
			var paths []string
			for p, doc := range r.st.files {
				if matchScore(q, doc) > 0 {
					paths = append(paths, p)
				}
			}
			slices.SortFunc(paths, func(a, b string) int {
				if x, y := matchScore(q, r.st.files[a]), matchScore(q, r.st.files[b]); x != y {
					return map[bool]int{true: -1, false: 1}[x > y]
				}
				return strings.Compare(a, b)
			})
			hits := []any{}
			for _, p := range paths[:min(len(paths), 5)] {
				doc := r.st.files[p]
				if len(doc) > 200 {
					doc = doc[:200]
				}
				hits = append(hits, map[string]any{"path": p, "content": doc, "score": 0.5, "excerpted": len(doc) == 200})
			}
			writeJSON(w, map[string]any{"memories": hits, "rank": "fused"})
			return true
		}
	})
	return r
}

func (r *partRig) results(q string, who Asker) []SearchResult {
	r.t.Helper()
	got, err := r.m.Recall(context.Background(), Query{Text: q, TopK: 5}, who)
	if err != nil {
		r.t.Fatal(err)
	}
	return got.Results
}

// part is the paragraph a read adds for the first file.
func (r *partRig) part(q string, who Asker) string {
	r.t.Helper()
	return r.shownParts(q, who)[0].Entry.Content
}

// off is the same read with the switch unset.
func (r *partRig) off(q string, who Asker) []SearchResult {
	r.t.Helper()
	was := r.m.newest
	r.m.newest = NewestPartOff
	defer func() { r.m.newest = was }()
	return r.results(q, who)
}

// shownParts are the parts themselves, before room is made for them.
func (r *partRig) shownParts(q string, who Asker) map[int]SearchResult {
	r.t.Helper()
	g := gate{scopes: r.m.scopes, factsOn: r.m.rules().on()}
	f := r.m.find
	r.m.find = nil // what the store itself answers
	base := r.off(q, who)
	r.m.find = f
	parts, _, err := r.m.newestParts(context.Background(), Query{Text: q}, who, g, base)
	if err != nil {
		r.t.Fatal(err)
	}
	return parts
}

func size(rs []SearchResult) (n int) {
	for _, x := range rs {
		n += len(x.Entry.Content)
	}
	return n
}

const (
	meera    = "facts/people/meera.md"
	askMeera = "Where is Meera at the moment?"
)

// long is a file of a person whose first paragraphs fill the excerpt.
func long(last ...string) []string {
	return append([]string{
		"Meera is in the Pune office, on the second floor, next to the design team and the big window.",
		"Meera keeps the spare badge of the Pune office in the drawer by the door, for visitors who come early.",
		"The canteen is closed on Sundays.",
	}, last...)
}

func at(day int) Source {
	return Source{Audience: AudienceOperator, Operator: true, At: time.Date(2026, 11, day, 9, 0, 0, 0, time.UTC)}
}

func TestNewestPartQuestionsAboutNow(t *testing.T) {
	for _, q := range []string{"Where is Meera at the moment?", "Does Meera still run the Kite project?", "What is the status of Kite?",
		"latest on the Kite launch", "Meera current office", "Meera abhi kahan hai?", "Kite ka kya status hai", "ab tak Kite chal raha hai?",
		"Where's Meera?", "Is PR #2024 still open?", "May I still use the Kite badge?"} {
		if !asksNow(q) {
			t.Errorf("%q is not read as about now", q)
		}
	}
	for _, q := range []string{"What was the status of Kite?", "Where is the note from October?", "What is the status of Kite in October?",
		"Where did Meera sit?", "latest state on 2026-11-03", "status as of 3 Nov", "Is that still from last week?", "current plan in 2025?",
		"Meera pehle kahan thi?", "When does Kite launch?", "Who is Meera?", "status 3/11/2026", ""} {
		if asksNow(q) {
			t.Errorf("%q is read as about now", q)
		}
	}
}

// The newest paragraph is cut off by the store and shown, with its day, right
// after its file; and it costs the store nothing.
func TestNewestPartIsShown(t *testing.T) {
	r := newPartRig(t, "on")
	r.put(meera, long("Meera moved to the Goa office."), nil)
	r.filled()
	before := r.calls.Load()
	off := r.off(askMeera, TheOperator)
	base := r.calls.Load() - before
	if strings.Contains(off[0].Entry.Content, "Goa") {
		t.Fatal("the excerpt is not cut")
	}
	before = r.calls.Load()
	got := r.results(askMeera, TheOperator)
	if n := r.calls.Load() - before; n != base {
		t.Errorf("%d calls to the store, %d without the switch", n, base)
	}
	if got[0].Entry.Content != off[0].Entry.Content {
		t.Error("the first result changed")
	}
	if c := got[1].Entry.Content; got[1].Entry.ID != meera || !strings.Contains(c, "Goa office") || !strings.Contains(c, "2026-11-04") {
		t.Errorf("after the file comes %q", c)
	}
	n := 0
	for _, x := range got {
		n += strings.Count(x.Entry.Content, "moved to the Goa office")
	}
	if n != 1 {
		t.Errorf("the paragraph is shown %d times", n)
	}
}

// Unset and shadow show what a read shows without the switch; shadow logs
// paths and counts, and no text.
func TestNewestPartOffAndShadow(t *testing.T) {
	for _, level := range []string{"", "shadow"} {
		r := newPartRig(t, level)
		core, logs := observer.New(zap.DebugLevel)
		r.m.log = zap.New(core)
		r.put(meera, long("Meera moved to the Goa office."), nil)
		r.filled()
		got := r.results(askMeera, TheOperator)
		if off := r.off(askMeera, TheOperator); fmt.Sprint(got) != fmt.Sprint(off) {
			t.Errorf("%q: read %v, not %v", level, got, off)
		}
		lines := logs.FilterMessageSnippet("newest part").All()
		if want := map[string]int{"": 0, "shadow": 1}[level]; len(lines) != want {
			t.Fatalf("%q: %d lines", level, len(lines))
		}
		for _, l := range lines {
			if s := fmt.Sprint(l.ContextMap()); strings.Contains(s, "Goa") || !strings.Contains(s, meera) {
				t.Errorf("logged %s", s)
			}
		}
	}
}

func TestNewestPartNotForThePast(t *testing.T) {
	r := newPartRig(t, "on")
	r.put(meera, long("Meera moved to the Goa office."), nil)
	r.filled()
	for _, q := range []string{"Where was Meera?", "Where is Meera in October?", "Where is Meera on 2026-11-01?"} {
		if got, off := r.results(q, TheOperator), r.off(q, TheOperator); fmt.Sprint(got) != fmt.Sprint(off) {
			t.Errorf("%q: read %v, not %v", q, got, off)
		}
	}
}

func TestNewestPartOfOneDay(t *testing.T) {
	put := func(r *partRig, first, second Source) {
		notes := long("Meera is at the Goa office.", "Meera is at the Delhi office.")
		r.put(meera, notes, []Source{at(1), at(2), at(3), first, second})
		r.st.set(func() {
			r.st.files[meera] = strings.ReplaceAll(r.st.files[meera], "2026-11-05", "2026-11-04")
		})
		r.filled()
	}
	late := at(4)
	late.At = late.At.Add(5 * time.Hour)
	for name, c := range map[string]struct {
		first, second Source
		want          string
	}{
		"by the time each was said":   {late, at(4), "Goa"},
		"by place when one has none":  {late, at(20), "Delhi"},
		"by place when they are even": {at(4), at(4), "Delhi"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPartRig(t, "on")
			put(r, c.first, c.second)
			if got := r.part(askMeera, TheOperator); !strings.Contains(got, c.want) {
				t.Errorf("shown %q, not %s", got, c.want)
			}
		})
	}
}

// A newer paragraph about something else is not the answer; one under the same
// heading is.
func TestNewestPartIsAboutTheMatter(t *testing.T) {
	r := newPartRig(t, "on")
	r.put(meera, long("Meera moved to the Goa office.", "The printer needs toner."), nil)
	r.filled()
	if got := r.part(askMeera, TheOperator); !strings.Contains(got, "Goa") {
		t.Errorf("shown %q", got)
	}
	r = newPartRig(t, "on")
	r.put(meera, long("She moved to the Goa office.", "The printer needs toner."), nil)
	r.st.set(func() {
		for _, h := range []string{"note 1", "note 4"} {
			r.st.files[meera] = strings.Replace(r.st.files[meera], h, "Desk", 1)
		}
	})
	r.filled()
	if got := r.part(askMeera, TheOperator); !strings.Contains(got, "Goa") {
		t.Errorf("under the same heading: shown %q", got)
	}
	// Another number is another matter.
	r = newPartRig(t, "on")
	r.put("facts/projects/web.md", []string{"PR #41 in acme/web is waiting for a review by the web team, who are away until the end of the week.",
		"The web team of acme sits on the third floor and takes the PR reviews in turn, one each day.", "PR #41 in acme/web is merged.", "PR #42 in acme/web is open."}, nil)
	r.filled()
	if got := r.part("What is the status of PR #41 in acme/web?", TheOperator); !strings.Contains(got, "merged") {
		t.Errorf("of PR #41 shown %q", got)
	}
}

// What is over is not how things are now: past its end, said to be over, or
// outdated by another note.
func TestNewestPartIsNotWhatIsOver(t *testing.T) {
	const goa, delhi = "Meera moved to the Goa office.", "Meera is visiting the Delhi office."
	day := func(d int) int64 { return time.Date(2026, 11, d, 9, 0, 0, 0, time.UTC).UnixMilli() }
	for name, change := range map[string]func(ns, doc string) store.NoteChange{
		"past its end": func(ns, doc string) store.NoteChange {
			return store.NoteChange{Said: []store.SaidRow{{ID: saidID(doc, factHash(delhi)), Namespace: ns, Doc: doc, Path: meera, Fact: factHash(delhi), At: day(5), Until: day(6)}}}
		},
		"said to be over": func(ns, doc string) store.NoteChange {
			return store.NoteChange{Names: []store.NameRow{{ID: shortHash(nameEnded, doc, factHash(delhi)), Namespace: ns, Kind: nameEnded, Name: doc, Means: delhi, Boundary: "m1", At: day(6)}}}
		},
		"outdated": func(ns, doc string) store.NoteChange {
			side := func(text string, d int) store.MarkSide {
				return store.MarkSide{Doc: doc, Path: meera, Fact: factHash(text), Text: text, At: day(d)}
			}
			said := func(text string, d int) store.SaidRow {
				return store.SaidRow{ID: saidID(doc, factHash(text)), Namespace: ns, Doc: doc, Path: meera, Fact: factHash(text), At: day(d)}
			}
			return store.NoteChange{Said: []store.SaidRow{said(delhi, 5), said(goa, 7)},
				Marks: []store.MarkRow{{ID: "m", Namespace: ns, Kind: store.MarkOutdated, Old: side(delhi, 5), New: side(goa, 7), P: 1, At: day(7)}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPartRig(t, "on")
			r.m.facts = &facts{FactsConfig: FactsConfig{Mode: FactsMark, People: newOffice()}, db: r.db, log: zap.NewNop(), spaces: map[string]*space{}}
			r.put(meera, long(goa, delhi), []Source{at(1), at(2), at(3), at(4), at(5)})
			r.filled()
			if parts := r.shownParts(askMeera, TheOperator); len(parts) != 1 || !strings.Contains(parts[0].Entry.Content, "Delhi") {
				t.Fatalf("while it holds, shown %v", parts)
			}
			c := change(r.m.namespace, docKey(r.m.namespace, meera))
			c.Namespace, c.Seen, c.At = r.m.namespace, -1, day(7)
			if err := r.db.SaveNoteChange(c); err != nil {
				t.Fatal(err)
			}
			r.m.facts.spaces = map[string]*space{}
			if parts := r.shownParts(askMeera, TheOperator); len(parts) != 1 || !strings.Contains(parts[0].Entry.Content, "Goa") {
				t.Errorf("when it is over, shown %v", parts)
			}
		})
	}
}

// A file of one paragraph has no other, and one whose newest is shown needs
// none; a paragraph without a day is never called the newest.
func TestNewestPartNothingToAdd(t *testing.T) {
	for name, doc := range map[string]string{
		"one paragraph":   "## 2026-11-01 — note\n" + strings.Repeat("Meera is in the Pune office. ", 20),
		"newest is shown": "## 2026-11-09 — note\nMeera is in Goa.\n\n## 2026-11-01 — note\n" + strings.Repeat("Meera is in the Pune office. ", 20),
	} {
		t.Run(name, func(t *testing.T) {
			r := newPartRig(t, "on")
			r.st.set(func() { r.st.files[meera] = doc })
			r.filled()
			if got, off := r.results(askMeera, TheOperator), r.off(askMeera, TheOperator); fmt.Sprint(got) != fmt.Sprint(off) {
				t.Errorf("read %v, not %v", got, off)
			}
		})
	}
	r := newPartRig(t, "on")
	r.st.set(func() {
		r.st.files[meera] = "## 2026-11-01 — note\n" + strings.Repeat("Meera is in the Pune office. ", 20) + "\n\n## Desk\nMeera sits by the door."
	})
	r.filled()
	if parts := r.shownParts(askMeera, TheOperator); len(parts) == 1 && strings.Contains(parts[0].Entry.Content, "door") {
		t.Errorf("a paragraph without a day is shown as the newest: %v", parts)
	}
}

// Ten files: the best three only, and the answer stays within the limit, with
// what came first still first.
func TestNewestPartOfTenFiles(t *testing.T) {
	r := newPartRig(t, "on")
	for i := range 10 {
		r.put(fmt.Sprintf("facts/context/f%02d.md", i), long(fmt.Sprintf("Meera now has desk %d. %s", i, strings.Repeat("It is by the wall. ", 20))), []Source{at(1), at(2), at(3), at(4)})
	}
	r.filled()
	off, got := r.off(askMeera, TheOperator), r.results(askMeera, TheOperator)
	parts := r.shownParts(askMeera, TheOperator)
	if len(parts) != newestFiles {
		t.Errorf("%d parts", len(parts))
	}
	if grown := size(got) - size(off); grown > newestGrowth {
		t.Errorf("%d characters longer", grown)
	}
	if got[0].Entry.Content != off[0].Entry.Content {
		t.Error("the first result changed")
	}
	if !strings.Contains(got[1].Entry.Content, "desk 0") {
		t.Errorf("after the first file comes %q", got[1].Entry.Content)
	}
}

// Room comes from the older notes of the same file, the oldest first, and never
// from the first note, a newer one, or one of a number the question names.
func TestNewestPartMakesRoom(t *testing.T) {
	note := func(id, day, text string) SearchResult {
		return SearchResult{Entry: MemoryEntry{ID: id, Content: "## " + day + "\n" + text + " " + day, OccurredAt: time.Now()}}
	}
	ids := func(rs []SearchResult) (out []string) {
		for _, x := range rs {
			out = append(out, strings.TrimPrefix(strings.Split(x.Entry.Content, "\n")[0], "## "))
		}
		return out
	}
	fill := strings.Repeat("x", 400)
	results := []SearchResult{note("a", "2026-11-01", "one"), note("b", "2026-11-01", "two")}
	more := []SearchResult{note("a", "2026-10-01", fill), note("a", "2026-10-03", fill), note("a", "2026-10-02", fill), note("a", "2026-12-01", fill),
		note("a", "2026-10-04", "PR #41 "+fill), note("b", "2026-10-05", fill)}
	parts := map[int]SearchResult{0: note("a", "2026-11-20", fill)}
	all, left, shown, grown := fitNewest("status of PR #41", results, more, parts)
	if want := []string{"2026-11-01", "2026-11-20", "2026-11-01"}; !slices.Equal(ids(all), want) || len(shown) != 1 {
		t.Errorf("shown %v", ids(all))
	}
	if want := []string{"2026-10-01", "2026-10-03", "2026-12-01", "2026-10-04", "2026-10-05"}; !slices.Equal(ids(left), want) || grown != 0 {
		t.Errorf("left %v, %d longer", ids(left), grown)
	}
	// Two files and nothing to drop: only one part fits.
	parts[1] = note("b", "2026-11-21", fill)
	if _, left, shown, grown = fitNewest("status", results, more[:1], parts); len(left) != 1 || len(shown) != 1 || grown > newestGrowth {
		t.Errorf("%d parts, %d left, %d longer", len(shown), len(left), grown)
	}
	// A long one is cut, on a whole letter.
	parts = map[int]SearchResult{0: note("a", "2026-11-20", strings.Repeat("é", 900))}
	if _, _, shown, grown = fitNewest("status", results, nil, parts); grown > newestPartChars || !strings.HasSuffix(shown[0].Entry.Content, "é…") {
		t.Errorf("%d longer", grown)
	}
}

// Break: the newest paragraph is the operator's own, or another company's. A
// stranger, a group and another company get the newest they may read, or none.
func TestNewestPartKeepsTheRule(t *testing.T) {
	group := ChatSource("whatsapp", "work", "group-1", "someone", "m1", at(4).At)
	stranger := chatSource("C").Asker()
	mine, acme := at(5), Source{Audience: AudienceBoundary, Boundary: "acme", At: at(5).At}
	theirs := func(d int) Source { s := group; s.At = at(d).At; return s }
	r := newPartRig(t, "on")
	r.m.scopes = ScopesOn
	r.put(meera, long("Meera moved to the Goa office.", "Meera is in the Delhi office for a secret review.", "Meera is with acme in the Cochin office."),
		[]Source{theirs(1), theirs(2), theirs(3), theirs(4), mine, acme})
	r.filled()
	before := r.calls.Load()
	read := func(who Asker) string {
		var b strings.Builder
		for _, x := range r.results(askMeera, who) {
			b.WriteString(x.Entry.Content + "\n")
		}
		return b.String()
	}
	if got := read(group.Asker()); !strings.Contains(got, "Goa") || strings.Contains(got, "secret") || strings.Contains(got, "acme") {
		t.Errorf("the group reads %q", got)
	}
	r.calls.Store(before)
	for name, who := range map[string]Asker{"stranger": stranger, "another company": {Conversation: "boundary:globex"}} {
		if got := read(who); strings.Contains(got, "Goa") || strings.Contains(got, "secret") || strings.Contains(got, "acme") {
			t.Errorf("%s reads %q", name, got)
		}
		if parts := r.shownParts(askMeera, who); len(parts) != 0 {
			t.Errorf("%s is shown %v", name, parts)
		}
	}
	if got := read(TheOperator); !strings.Contains(got, "acme") {
		t.Errorf("the operator reads %q", got)
	}
}

// Break: a paragraph forgotten since it was indexed is not shown.
func TestNewestPartForgotten(t *testing.T) {
	r := newPartRig(t, "on")
	r.put(meera, long("Meera moved to the Goa office."), nil)
	r.filled()
	r.st.set(func() { r.st.files[meera] = strings.Split(r.st.files[meera], "## 2026-11-04")[0] })
	r.m.find.fetch(context.Background(), r.m.remote, meera)
	for _, x := range r.results(askMeera, TheOperator) {
		if strings.Contains(x.Entry.Content, "Goa") {
			t.Errorf("shown %q", x.Entry.Content)
		}
	}
}

// What the switch costs a read: 20,000 notes, the best three files with 200
// paragraphs each.
func BenchmarkNewestPart(b *testing.B) {
	r := newPartRig(b, "on")
	f := r.m.find
	var results []SearchResult
	for d := range 100 {
		doc := fmt.Sprintf("facts/context/doc%03d.md", d)
		var rows []store.FindNote
		for i := range 200 {
			body := fmt.Sprintf("Meera and team %d moved to desk %d of the office.", d, i)
			rows = append(rows, store.FindNote{Doc: doc, Fact: factHash(body), Seq: i, Header: noteHeader(i % 28), Body: body})
		}
		if err := r.db.PutFindDoc(f.ns, store.FindDoc{Doc: doc, Updated: time.Now().Unix(), IndexedAt: time.Now().Unix()}, rows); err != nil {
			b.Fatal(err)
		}
		f.set(doc, time.Now(), rows)
		results = append(results, SearchResult{Entry: MemoryEntry{ID: doc, Content: joinFacts([]docFact{{header: rows[0].Header, body: rows[0].Body}})}})
	}
	f.mu.Lock()
	f.ready = true
	f.mu.Unlock()
	q := Query{Text: askMeera}
	more := r.m.findMore(q.Text, results[:5])
	b.ResetTimer()
	for range b.N {
		if all, _, _ := r.m.withNewest(context.Background(), q, TheOperator, gate{}, results[:5], more); len(all) == 5 {
			b.Fatal("nothing added")
		}
	}
}
