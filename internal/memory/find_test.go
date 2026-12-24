package memory

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// findRig is a store whose search shows only its best files, as the real one
// does, with KARMAX_MEMORY_FIND on and its index filled.
func findRig(t *testing.T, on bool) *outRig {
	t.Helper()
	if on {
		t.Setenv("KARMAX_MEMORY_FIND", "1")
	}
	r := newOutRig(t)
	r.st.limited = true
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
