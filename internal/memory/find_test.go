package memory

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/withheld"
	"go.uber.org/zap"
)

// findRig is a store whose search shows only its best files, as the real one
// does, with KARMAX_MEMORY_FIND on and its index filled.
func findRig(t testing.TB, on bool) *outRig {
	t.Helper()
	if on {
		t.Setenv("KARMAX_MEMORY_FIND", "1")
	}
	r := newOutRig(t)
	r.st.set(func() { r.st.limited = true })
	if on {
		// The first fill in the background holds the namespace; one that runs
		// beside the test's own leaves that with part of the notes.
		select {
		case <-r.m.find.first:
		case <-time.After(30 * time.Second):
			t.Fatal("the first fill does not end")
		}
	}
	return r
}

// put stores a document as written, and what each of its facts came from.
func (r *outRig) put(path string, notes []string, src []Source) {
	r.t.Helper()
	var b strings.Builder
	for i, n := range notes {
		fmt.Fprintf(&b, "## %s\n%s\n\n", noteHeader(i), n)
		s := Source{Audience: AudienceOperator, Operator: true}
		if i < len(src) {
			s = src[i]
		}
		r.m.recordSource(path, n, s)
	}
	r.st.set(func() { r.st.files[path] = b.String() })
}

func noteHeader(i int) string { return fmt.Sprintf("2026-11-%02d — note %d", i+1, i+1) }

// filled syncs the index with the store, as it does in the background.
func (r *outRig) filled() {
	r.t.Helper()
	if r.m.find == nil {
		r.t.Fatal("the index is off")
	}
	if err := r.m.find.load(); err != nil {
		r.t.Fatal(err)
	}
	if err := r.m.find.sync(context.Background(), r.m.remote); err != nil {
		r.t.Fatal(err)
	}
}

func (r *outRig) read(q string, who Asker, topK int) string {
	r.t.Helper()
	got, err := r.m.Recall(context.Background(), Query{Text: q, TopK: topK}, who)
	if err != nil {
		r.t.Fatal(err)
	}
	var b strings.Builder
	for _, x := range got.Results {
		b.WriteString(x.Entry.ID + ": " + x.Entry.Content + "\n")
	}
	return b.String()
}

// Off, a read is what it was: no index, nothing added.
func TestFindOffIsTheReadOfToday(t *testing.T) {
	r := findRig(t, false)
	r.put("facts/context/a.md", []string{"Kestrel deploys on Friday."}, nil)
	if r.m.find != nil {
		t.Fatal("an index without the switch")
	}
	if got := r.read("When does Kestrel deploy?", TheOperator, 5); !strings.Contains(got, "Friday") {
		t.Errorf("read %q", got)
	}
}

// filler are files that rank above the one that answers.
func (r *outRig) filler(n int, words string) {
	for i := range n {
		r.put(fmt.Sprintf("facts/context/filler%02d.md", i), []string{words + " " + words + " filler"}, nil)
	}
}

// 1. A number the question names brings the newest notes that carry it, and
// the same number in another repository is another thing.
func TestFindTheNewestNotesOfANumber(t *testing.T) {
	r := findRig(t, true)
	r.filler(8, "review status acme web")
	r.put("facts/projects/web.md", []string{
		"PR #412 in acme/web was opened for the login page.",
		"PR #412 in acme/web was approved by the reviewer.",
		"PR #412 in acme/web was merged on Thursday.",
	}, nil)
	r.put("facts/projects/api.md", []string{"PR #412 in acme/api was closed without a merge."}, nil)
	r.filled()
	q := "What is the review status of acme/web PR #412?"
	got := r.read(q, TheOperator, 8)
	if !strings.Contains(got, "merged on Thursday") || !strings.Contains(got, "approved by the reviewer") {
		t.Errorf("the two newest notes of the number are missing: %q", got)
	}
	// What the number rule itself takes: the two newest, of acme/web only.
	var texts []string
	for _, n := range r.m.find.numbered(numRefs(q), findNumberNotes, func(*findNote) bool { return false }) {
		texts = append(texts, n.text())
	}
	if len(texts) != 2 || !strings.Contains(texts[0], "merged") || !strings.Contains(texts[1], "approved") {
		t.Errorf("the number took %q", texts)
	}
}

// The mark a question ends with, or quotes around it, are no part of a scope.
func TestFindANumberWhoseScopeEndsTheQuestion(t *testing.T) {
	r := findRig(t, true)
	r.filler(8, "review status acme web")
	r.put("facts/projects/web.md", []string{"PR #412 in acme/web was merged on Thursday."}, nil)
	r.put("facts/projects/api.md", []string{"PR #412 in acme/api was closed without a merge."}, nil)
	r.filled()
	for _, end := range []string{"acme/web", "acme/web?", "acme/web?!", "acme/web.", "`acme/web`?", "\"acme/web\"?", "“acme/web”?", "(acme/web)?"} {
		ns := r.m.find.numbered(numRefs("What about PR #412 in "+end), findNumberNotes, func(*findNote) bool { return false })
		if len(ns) != 1 || !strings.Contains(ns[0].text(), "merged") {
			t.Errorf("%q finds %d notes", end, len(ns))
		}
	}
}

// A date, an amount, a time or a phone number is no such number.
func TestFindADateOrAnAmountIsNoNumber(t *testing.T) {
	for _, q := range []string{"What happened on 2026-11-03?", "Who paid $412 for it?", "Is the call at 4:12?", "Call +1 555 0100 412 now", "Ticket for 412 kg of sand?"} {
		if refs := numRefs(q); len(refs) != 0 {
			t.Errorf("%q reads as numbers %v", q, refs)
		}
	}
	for q, want := range map[string]string{"PR #412": "412", "issue 7 in acme/web": "7", "invoice INV-2041": "2041", "KAR-55 is blocked": "55"} {
		if refs := numRefs(q); len(refs) == 0 || refs[0].num != want {
			t.Errorf("%q reads as %v, want %s", q, refs, want)
		}
	}
}

// 2. The newest note of the work item of a note that was found.
func TestFindTheNewestNoteOfAWorkItem(t *testing.T) {
	r := findRig(t, true)
	r.filler(8, "zebra")
	item := Source{Audience: AudienceOperator, Operator: true, Item: "item-7"}
	old := item
	old.At = time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	item.At = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	r.put("facts/context/heron.md", []string{"Heron migration started for the billing database."}, []Source{old})
	r.put("facts/context/later.md", []string{"The cutover moved to Monday after the dry run failed."}, []Source{item})
	r.filled()
	got := r.read("heron migration", TheOperator, 1)
	if !strings.Contains(got, "cutover moved to Monday") {
		t.Errorf("the work item's newest note is missing: %q", got)
	}
}

// 3. A note of a file search does not show is shown whole, by itself.
func TestFindTheBestSingleNotes(t *testing.T) {
	r := findRig(t, true)
	r.filler(8, "what offsite budget cap per team plan")
	notes := []string{"The budget meeting is on Tuesday."}
	for i := range 30 {
		notes = append(notes, fmt.Sprintf("Unrelated line %d about parking.", i))
	}
	notes = append(notes, "The offsite budget is capped at 9000 per team.")
	r.put("facts/context/long.md", notes, nil)
	r.filled()
	got := r.read("what is the offsite budget cap per team", TheOperator, 8)
	if !strings.Contains(got, "capped at 9000 per team") {
		t.Errorf("the single note is missing: %q", got)
	}
	if strings.Contains(got, "parking") {
		t.Errorf("the whole file came, not the note: %q", got)
	}
}

// 4. Never the same note twice; all within the limit; each with its day.
func TestFindAddsNoNoteTwiceAndKeepsToTheLimit(t *testing.T) {
	r := findRig(t, true)
	for i := range 40 {
		r.put(fmt.Sprintf("facts/context/f%02d.md", i), []string{fmt.Sprintf("Osprey %d fact: %s.", i, strings.Repeat("osprey wing data ", 40))}, nil)
	}
	r.filled()
	got, err := r.m.Recall(context.Background(), Query{Text: "osprey wing data", TopK: 3}, TheOperator)
	if err != nil {
		t.Fatal(err)
	}
	seen, added := map[string]bool{}, 0
	for i, x := range got.Results {
		key := x.Entry.ID + "\x00" + x.Entry.Content
		if seen[key] {
			t.Errorf("shown twice: %s", x.Entry.ID)
		}
		seen[key] = true
		if i >= 3 {
			added += len(x.Entry.Content)
			if x.Entry.OccurredAt.IsZero() {
				t.Errorf("%s has no day", x.Entry.ID)
			}
		}
	}
	if added > findTotalTokens*tokenChars {
		t.Errorf("added %d characters, over the limit", added)
	}
}

// Break: a number must never open a note that search would not show to that
// person. A colleague, a group and another company ask for a number whose
// notes only the operator, or only acme, may read.
func TestFindANumberOpensNothingTheRuleKeeps(t *testing.T) {
	r := findRig(t, true)
	r.m.scopes = ScopesOn
	r.filler(8, "invoice status")
	mine := Source{Audience: AudienceOperator, Operator: true}
	acme := Source{Audience: AudienceBoundary, Boundary: "acme", At: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)}
	r.put("facts/projects/pay.md", []string{"Invoice INV-2041 is disputed; the operator's private note."}, []Source{mine})
	r.put("facts/projects/acme.md", []string{"Invoice INV-2041 for acme was paid in full."}, []Source{acme})
	r.filled()
	for name, who := range map[string]Asker{
		"colleague":       chatSource("C").Asker(),
		"group":           ChatSource("whatsapp", "work", "group-1", "someone", "m1", time.Now()).Asker(),
		"another company": {Conversation: "boundary:globex"},
	} {
		got := r.read("What is the status of invoice INV-2041?", who, 8)
		if strings.Contains(got, "private note") || strings.Contains(got, "paid in full") {
			t.Errorf("%s reads what the rule keeps: %q", name, got)
		}
	}
	if got := r.read("What is the status of invoice INV-2041?", TheOperator, 8); !strings.Contains(got, "private note") {
		t.Errorf("the operator does not read it: %q", got)
	}
}

// Break: a note forgotten after it was indexed is not shown.
func TestFindAForgottenNoteIsNotShown(t *testing.T) {
	r := findRig(t, true)
	r.filler(8, "kiwi status")
	r.put("facts/context/gone.md", []string{"Kiwi launch code word is papaya."}, nil)
	r.filled()
	r.st.set(func() { delete(r.st.files, "facts/context/gone.md") })
	r.filled()
	if got := r.read("kiwi launch code word", TheOperator, 8); strings.Contains(got, "papaya") {
		t.Errorf("a deleted note was shown: %q", got)
	}
}

// wordKeeper withholds one word.
type wordKeeper string

func (w wordKeeper) Mask(text string) string { return strings.ReplaceAll(text, string(w), "(removed)") }
func (w wordKeeper) Out(text string) (string, bool) {
	out := w.Mask(text)
	return out, out != text
}

// Break: a withheld word in a note only the index adds is masked, as in every
// read.
func TestFindAWithheldWordIsMaskedInWhatIsAdded(t *testing.T) {
	withheld.Set(wordKeeper("7QK4M"))
	t.Cleanup(func() { withheld.Set(nil) })
	r := findRig(t, true)
	r.filler(8, "kiwi rollout approved plan")
	r.put("facts/context/key.md", []string{"Kiwi rollout was approved with 7QK4M."}, nil)
	r.filled()
	got := r.read("kiwi rollout approved", TheOperator, 8)
	if !strings.Contains(got, "key.md") || !strings.Contains(got, "filler07") {
		t.Fatalf("the index added nothing: %q", got)
	}
	if strings.Contains(got, "7QK4M") {
		t.Errorf("a withheld word was shown: %q", got)
	}
}

// Break: an edit KARMAX makes is followed; the old text is not shown.
func TestFindAnEditIsFollowed(t *testing.T) {
	r := findRig(t, true)
	r.filler(8, "plum office move")
	r.put("facts/context/plum.md", []string{"The plum office move is on Monday."}, nil)
	r.filled()
	r.put("facts/context/plum.md", []string{"The plum office move is on Friday."}, nil)
	r.m.find.fetch(context.Background(), r.m.remote, "facts/context/plum.md") // what touched queues
	got := r.read("when is the plum office move", TheOperator, 8)
	if strings.Contains(got, "Monday") || !strings.Contains(got, "Friday") {
		t.Errorf("the edit was not followed: %q", got)
	}
}

// The measuring command's reads: off is today's read, on adds, through the
// same Reader, and a colleague is kept to the rule.
func TestFindMeasureReadsOffAndOn(t *testing.T) {
	r := findRig(t, false)
	r.filler(8, "review status acme web")
	r.put("facts/projects/web.md", []string{"PR #412 in acme/web was approved.", "PR #412 in acme/web was merged."}, nil)
	cfg := GitLoomConfig{APIKey: "test-key", BaseURL: r.url, Namespace: "test-ns"}
	reads, err := FindMeasure(context.Background(), r.db, cfg, ScopesOn, TheOperator, []string{"review status of acme/web PR #412"}, 8, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(reads) != 1 || len(reads[0].On.Shown) <= len(reads[0].Off.Shown) {
		t.Fatalf("on added nothing: %+v", reads)
	}
	for i, x := range reads[0].Off.Shown {
		if reads[0].On.Shown[i] != x {
			t.Errorf("on changed what off shows at %d: %+v", i, reads[0])
		}
	}
	for _, a := range reads[0].Added {
		if a.Day == "" || !strings.HasPrefix(a.Day, "20") {
			t.Errorf("an added note has no day: %+v", a)
		}
	}
	reads, err = FindMeasure(context.Background(), r.db, cfg, ScopesOn, chatSource("C").Asker(), []string{"review status of acme/web PR #412"}, 8, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(reads[0].Added) != 0 {
		t.Errorf("a colleague was shown the operator's notes: %+v", reads[0].Added)
	}
}

// Time per search on 20,000 notes: what the index adds to a read, and what it
// takes to load. Run: go test ./internal/memory -run '^$' -bench BenchmarkFind20k
func BenchmarkFind20k(b *testing.B) {
	r := findRig(b, true)
	f := r.m.find
	words := []string{"invoice", "budget", "deploy", "migration", "review", "office", "travel", "hiring", "billing", "release"}
	var docs []string
	for d := range 2000 {
		doc := fmt.Sprintf("facts/context/doc%04d.md", d)
		var rows []store.FindNote
		for i := range 10 {
			body := fmt.Sprintf("Note %d of %s: the %s of team %d moved, see PR #%d in acme/repo%d and ticket OPS-%d.",
				i, doc, words[(d+i)%len(words)], d%50, d*10+i, d%20, d*10+i)
			rows = append(rows, store.FindNote{Doc: doc, Fact: factHash(body), Seq: i, Header: noteHeader(i % 28), Body: body})
		}
		docs = append(docs, doc)
		f.set(doc, time.Now(), rows)
	}
	f.mu.Lock()
	f.ready = true
	f.mu.Unlock()
	qs := []string{"What is the status of PR #4021 in acme/repo2?", "When was the billing migration of team 7?", "ticket OPS-15003 status", "who is hiring for the office move"}
	b.Run("added", func(b *testing.B) {
		for i := range b.N {
			_ = r.m.findMore(qs[i%len(qs)], nil)
		}
	})
	b.Run("load", func(b *testing.B) {
		for range b.N {
			g := newFinder(r.db, "bench", zap.NewNop())
			for _, doc := range docs[:200] {
				f.mu.RLock()
				var rows []store.FindNote
				for _, k := range f.docs[doc] {
					n := f.notes[k]
					rows = append(rows, store.FindNote{Doc: n.doc, Fact: n.fact, Header: n.header, Body: n.body})
				}
				f.mu.RUnlock()
				g.set(doc, time.Now(), rows)
			}
		}
	})
}

// The first fill takes the documents from the listing, whole: no read of
// each. One the listing cuts is read on its own.
func TestFindTheFirstFillReadsTheListing(t *testing.T) {
	r := findRig(t, true)
	for i := range 30 {
		r.put(fmt.Sprintf("facts/context/doc%02d.md", i), []string{fmt.Sprintf("Note %d of the fill.", i)}, nil)
	}
	r.put("facts/context/cut.md", []string{"A long note that the listing cuts."}, nil)
	gets := 0
	r.st.set(func() {
		r.st.extra = func(w http.ResponseWriter, q *http.Request) bool {
			switch {
			case q.Method == http.MethodGet && q.URL.Path == "/v1/memories":
				gets++
			case strings.HasPrefix(q.URL.Path, "/v1/retrieve") && q.URL.Query().Get("q") == "":
				var hits []any
				for p, doc := range r.st.files {
					hits = append(hits, map[string]any{"path": p, "content": doc, "excerpted": p == "facts/context/cut.md", "updated_at": storedAt})
				}
				writeJSON(w, map[string]any{"memories": hits})
				return true
			}
			return false
		}
	})
	r.filled()
	if gets != 1 {
		t.Errorf("%d documents were read one by one, want only the one the listing cut", gets)
	}
	if got := r.read("long note the listing cuts", TheOperator, 8); !strings.Contains(got, "cut.md") {
		t.Errorf("the cut document is not indexed: %q", got)
	}
}

// One process fills a namespace: another, meanwhile, takes what it wrote.
func TestFindOneProcessFillsANamespace(t *testing.T) {
	r := findRig(t, true)
	// The manager's own first fill may hold the claim still: the other process
	// takes it after that, before there is a note.
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		won, _, err := r.db.KVClaim(findFillGroup, r.m.find.ns, "another", time.Minute)
		if err != nil || (!won && time.Now().After(end)) {
			t.Fatal(won, err)
		}
		if won {
			break
		}
	}
	r.put("facts/context/a.md", []string{"Alpaca shearing is in May."}, nil)
	if err := r.m.find.sync(context.Background(), r.m.remote); err != nil {
		t.Fatal(err)
	}
	if docs, _ := r.db.FindDocs(r.m.find.ns); len(docs) != 0 {
		t.Errorf("a second process filled too: %+v", docs)
	}
	// The other process wrote it; this one loads it at its next pass.
	if err := r.db.PutFindDoc(r.m.find.ns, store.FindDoc{Doc: "facts/context/a.md", Updated: time.Now().Unix()},
		notesOf("facts/context/a.md", "Alpaca shearing is in May.")); err != nil {
		t.Fatal(err)
	}
	if err := r.m.find.sync(context.Background(), r.m.remote); err != nil {
		t.Fatal(err)
	}
	r.m.find.mu.RLock()
	n := len(r.m.find.docs)
	r.m.find.mu.RUnlock()
	if n != 1 {
		t.Errorf("what the other process wrote was not loaded: %d documents", n)
	}
}

// A deleted message's words leave what a read adds at once, also when
// another process took the deletion: the note is not shown, and the
// document is built again from the note as memory has it now.
func TestFindADeletedMessagesWordsAreNotShown(t *testing.T) {
	r := findRig(t, true)
	r.filler(8, "office move date plan")
	said := ChatSource("whatsapp", "wa", "chat-1", "someone", "m9", time.Now())
	r.put("facts/context/move.md", []string{"Ravi said the office move is on the 12th, keep it quiet."}, []Source{said})
	// A note that only repeats the words, said in another message, stays.
	r.put("facts/context/echo.md", []string{"Someone else heard the office move is on the 12th, keep it quiet."},
		[]Source{ChatSource("whatsapp", "wa", "chat-2", "another", "m10", time.Now())})
	r.filled()
	if got := r.read("office move date plan", TheOperator, 8); !strings.Contains(got, "keep it quiet") {
		t.Fatalf("setup: %q", got)
	}
	// The message is deleted: memory takes the claim out of its note, and
	// the scrub takes the words out of the index.
	r.st.set(func() { r.st.files["facts/context/move.md"] = "The office move date is not set." })
	if err := r.db.ScrubWords(store.Scrub{Chat: "chat-1", EventIDs: []string{"comms:wa:m9"}, Words: []string{"the office move is on the 12th, keep it quiet"}}); err != nil {
		t.Fatal(err)
	}
	if got := r.read("office move date plan", TheOperator, 8); strings.Contains(got, "Ravi said") {
		t.Errorf("the deleted message's note was shown: %q", got)
	}
	// The next fill, this process's or the background's (one at a time).
	var notes []store.FindNote
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if err := r.m.find.sync(context.Background(), r.m.remote); err != nil {
			t.Fatal(err)
		}
		notes, _ = r.db.FindNotes(r.m.find.ns)
		if slices.ContainsFunc(notes, func(n store.FindNote) bool { return n.Doc == "facts/context/move.md" }) {
			break
		}
	}
	rebuilt := false
	echo := false
	for _, n := range notes {
		if strings.Contains(n.Body, "Ravi said") {
			t.Errorf("the index holds the deleted message's note again: %+v", n)
		}
		rebuilt = rebuilt || n.Doc == "facts/context/move.md"
		echo = echo || n.Doc == "facts/context/echo.md"
	}
	if !echo {
		t.Error("a note of another message that repeats the words was dropped")
	}
	if !rebuilt {
		docs, _ := r.db.FindDocs(r.m.find.ns)
		t.Errorf("the document was not built again from the note: %+v", docs)
	}
}
