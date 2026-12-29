package memory

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

const threeInvoices = "Lead.\n\n## 2026-03-02 — Invoice\n\nPaid in full.\n\n## 2026-04-02 — Invoice\n\nPaid in full.\n\n## 2026-05-02 — Invoice\n\nPaid in full."

func invoiceOf(month string) string { return kpath + "#" + serverSlug("2026-"+month+"-02 — Invoice") }

// A section just forgotten is not there by its handle before the store has it
// out: a second correction of it would go beside the first.
func TestYAForgottenSectionDoesNotLoad(t *testing.T) {
	live(t)
	r := newOutRig(t)
	r.st.set(func() { r.st.files[kpath] = threeInvoices })
	own := WithOwnToken(context.Background())
	if ok, err := r.m.ForgetFact(WithEveryMemory(own), invoiceOf("04")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if e, err := r.m.remote.load(context.Background(), invoiceOf("04")); e != nil {
		t.Errorf("forgotten, and its handle still loads: %q %v", e.Content, err)
	}
	if e, err := r.m.remote.load(context.Background(), invoiceOf("05")); e == nil {
		t.Errorf("another section with the same words does not load: %v", err)
	}
	if _, err := r.m.Correct(WithEveryMemory(own), invoiceOf("03"), "Paid by half in March."); err != nil {
		t.Fatal(err)
	}
	_, again := r.m.Correct(WithEveryMemory(own), invoiceOf("03"), "Paid by a third in March.")
	r.settle()
	got := r.st.doc(kpath)
	if again == nil && strings.Contains(got, "half") {
		t.Errorf("both were told corrected; the store has\n%s", got)
	}
	if strings.Count(got, "Paid in full.") != 1 || !strings.Contains(got, "2026-05-02") {
		t.Errorf("one was to stay; the store has\n%s", got)
	}
}

// Whichever read of the handle fails, no other section goes in its place.
func TestYAFailedReadTakesNoOtherSection(t *testing.T) {
	live(t)
	for fails := 1; fails <= 4; fails++ {
		r := newOutRig(t)
		n := 0
		r.st.set(func() {
			r.st.files[kpath] = threeInvoices
			r.st.extra = func(w http.ResponseWriter, q *http.Request) bool {
				if q.Method != http.MethodGet || !strings.Contains(q.URL.Query().Get("path"), "#") {
					return false
				}
				if n++; n != fails {
					return false
				}
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
		})
		ok, err := r.m.ForgetFact(WithEveryMemory(WithOwnToken(context.Background())), invoiceOf("04"))
		r.settle()
		got := r.st.doc(kpath)
		if left := strings.Count(got, "Paid in full."); left < 2 || left == 3 && ok && err == nil {
			t.Errorf("read %d fails (%v, %v): the store has\n%s", fails, ok, err, got)
		}
	}
}

// The operator corrects a note's end after that end: the correction is news.
func TestYACorrectionOfAnEndedNoteStays(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	const p = "incidents/2026/12/bo.md"
	now := r.clock.now()
	l.docs[p] = &tdoc{content: "Bo is on leave until 25 December.", tags: []string{"bo"}, occ: now.Add(-54 * time.Hour).Unix(), end: now.Add(-6 * time.Hour).Unix()}
	if _, err := r.m.Correct(WithEveryMemory(WithOwnToken(context.Background())), p, "Bo is on leave until 9 January."); err != nil {
		t.Fatal(err)
	}
	r.run(3 * 60)
	if d := l.get(p); d == nil || !strings.Contains(d.content, "9 January") || strings.Contains(d.content, "25 December") || d.end != 0 && d.end < r.clock.now().Unix() {
		t.Errorf("told corrected, and the store has %+v", d)
	}
}
