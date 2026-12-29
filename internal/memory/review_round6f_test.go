package memory

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

func zq(t *testing.T, r *outRig, path string, e MemoryEntry, was ...string) string {
	t.Helper()
	id, err := r.o.queue("test-ns", "test", rowFact, path, e, was, nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
func zf(r *outRig, text string) MemoryEntry {
	e := fact("s", text)
	e.CreatedAt, e.OccurredAt = r.clock.now(), r.clock.now()
	return e
}

// 1a. A note said about a file in which a removal waits.
func TestY1NoteBesideAWaitingRemoval(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	const a, b = "facts/context/a.md", "facts/context/b.md"
	l.docs[a] = &tdoc{content: "Old A."}
	l.lose = func() bool { return true } // the replacement is lost for a while
	id := zq(t, r, b, zf(r, "New A."))
	zq(t, r, a, MemoryEntry{ID: a, After: id}, "Old A.")
	r.run(3)
	l.lose = nil
	n := len(l.posts)
	note := zq(t, r, a, zf(r, "Ordinary note."))
	r.o.db.ReleaseMemoryOutbox(0)
	sentAt := -1
	for i := range 120 {
		r.run(1)
		if d := l.get(a); d != nil && strings.Contains(d.content, "Ordinary") {
			sentAt = i
			break
		}
	}
	t.Logf("the note arrived after %d minutes; posts since %v; row %+v", sentAt, l.posts[n:], rowOf(t, r, note).Status)
}

// 1b. Two facts change places: each removal waits for a write to the other's file.
func TestY2TwoThatWaitForEachOther(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	core, told := 0, 0
	_ = core
	r.o.notify = func(string, string) { told++ }
	const a, b = "facts/context/a.md", "facts/context/b.md"
	l.docs[a], l.docs[b] = &tdoc{content: "Fact one."}, &tdoc{content: "Fact two."}
	one := zq(t, r, b, zf(r, "Fact one."))
	r1 := zq(t, r, a, MemoryEntry{ID: a, After: one}, "Fact one.")
	two := zq(t, r, a, zf(r, "Fact two."))
	r2 := zq(t, r, b, MemoryEntry{ID: b, After: two}, "Fact two.")
	r.run(12 * 60)
	for _, id := range []string{one, r1, two, r2} {
		if x := rowOf(t, r, id); x.Status != store.OutboxSaved {
			t.Errorf("after 12 hours %s is %s, failing %d, tries %d", x.Path, x.Status, x.Failing, x.Attempts)
		}
	}
	t.Logf("%d requests, told %d, a=%+v b=%+v", l.reqs, told, l.get(a), l.get(b))
}

// 1c. The replacement goes to a file where another removal waits, whose own
// replacement is refused/lost for ever.
func TestY3ChainBehindALostReplacement(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	told := []string{}
	r.o.notify = func(_, b string) { told = append(told, b) }
	const a, b = "facts/context/a.md", "facts/context/b.md"
	l.docs[a] = &tdoc{content: "Old A."}
	poison := true
	zlose = func(p string) bool { return poison && p == b }
	defer func() { zlose = nil }()
	id := zq(t, r, b, zf(r, "New A.")) // lost every time
	zq(t, r, a, MemoryEntry{ID: a, After: id}, "Old A.")
	note := zq(t, r, a, zf(r, "Ordinary note."))
	r.run(2 * 24 * 60)
	if x := rowOf(t, r, note); x.Status != store.OutboxSaved {
		t.Errorf("after 2 days the note is %s, failing %d; posts to its file: %v; told %v", x.Status, x.Failing, strings.Count(strings.Join(l.posts, " ")+" ", a+" "), told)
	}
}

// 2. Two sections of one file say the same: one is removed.
func TestY4OneOfTwoSectionsWithTheSameWords(t *testing.T) {
	live(t)
	r := newOutRig(t)
	doc := "## 2026-03-02 — Invoice\n\nPaid in full.\n\n## 2026-04-02 — Invoice\n\nPaid in full.\n\n## 2026-05-01 — Other\n\nSomething else."
	r.st.set(func() { r.st.files[kpath] = doc })
	h := kpath + "#" + serverSlug("2026-04-02 — Invoice")
	ok, err := r.m.ForgetFact(WithEveryMemory(WithOwnToken(context.Background())), h)
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	r.settle()
	if got := r.st.doc(kpath); strings.Count(got, "Paid in full.") != 1 {
		t.Errorf("one was removed, and there are %d left:\n%s", strings.Count(got, "Paid in full."), got)
	}
}

func TestY5CorrectOneOfTwo(t *testing.T) {
	live(t)
	r := newOutRig(t)
	r.st.set(func() {
		r.st.files[kpath] = "## 2026-03-02 — Invoice\n\nPaid in full.\n\n## 2026-04-02 — Invoice\n\nPaid in full."
	})
	if _, err := r.m.Correct(WithEveryMemory(WithOwnToken(context.Background())), kpath+"#"+serverSlug("2026-04-02 — Invoice"), "Paid by half in April."); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if got := r.st.doc(kpath); strings.Count(got, "Paid in full.") != 1 || !strings.Contains(got, "2026-04-02 — Paid by half") {
		t.Errorf("the store has:\n%s", got)
	}
}

// 3. After one alarm, an outage.
func TestY6OutageAfterAStuckRow(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	var told []string
	r.o.notify = func(_, b string) { told = append(told, b) }
	bad, down := true, false
	zlose = func(p string) bool { return down || bad && p == "facts/context/bad.md" }
	defer func() { zlose = nil }()
	zq(t, r, "facts/context/bad.md", zf(r, "This one never lands."))
	i := 0
	hours := func(n int) {
		for range n * 2 {
			i++
			zq(t, r, fmt.Sprintf("facts/context/n%d.md", i), zf(r, fmt.Sprintf("Note %d.", i)))
			r.run(30)
		}
	}
	hours(30)
	t.Log("before the outage:", told)
	n := len(told)
	down = true
	hours(12)
	if len(told) == n {
		t.Errorf("nothing arrived for 12 hours, and the operator was not told; told before: %q", told)
	}
	l.fail = func() int { return 503 }
	hours(12)
	if len(told) == n {
		t.Error("nor when it answered 503 for 12 hours")
	}
}

// 4. A note with an end is corrected, and ends while the correction waits.
func TestY7CorrectionOfANoteThatEnds(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	now := time.Now()
	wallNow = r.clock.now
	defer func() { wallNow = time.Now }()
	const p = "incidents/2026/12/bo.md"
	for _, gone := range []bool{false, true} {
		l.docs[p] = &tdoc{content: "Bo is on leave.", occ: r.clock.now().Add(-48 * time.Hour).Unix(), end: r.clock.now().Add(30 * time.Minute).Unix(), tags: []string{"bo"}}
		l.fail = func() int { return 503 }
		e := edit(p, "Bo is on sick leave.", Internal("test"), Date{})
		e.CreatedAt = r.clock.now()
		zq(t, r, p, e, "Bo is on leave.")
		r.run(60)
		if gone {
			delete(l.docs, p)
		}
		l.fail = nil
		r.run(5 * 60)
		if d := l.get(p); d != nil {
			t.Errorf("gone=%v: ended, and its correction is kept: %q, about %v, ends %v after now, tags %v", gone, d.content, time.Unix(d.occ, 0).Sub(now), time.Unix(d.end, 0).Sub(r.clock.now()), d.tags)
		}
		delete(l.docs, p)
	}
}

// 5. The replacement is itself corrected before it goes.
func TestY8ReplacementReworded(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	const a, b = "facts/context/a.md", "facts/context/b.md"
	l.docs[a] = &tdoc{content: "Kestrel is in Go."}
	id := zq(t, r, b, zf(r, "Kestrel is in Rust."))
	zq(t, r, a, MemoryEntry{ID: a, After: id}, "Kestrel is in Go.")
	e := edit(id, "Kestrel is in Zig.", Internal("test"), Date{})
	zq(t, r, b, e, "Kestrel is in Rust.")
	zlose = func(p string) bool { return p == b }
	defer func() { zlose = nil }()
	r.run(30)
	if l.get(a) == nil && l.get(b) == nil {
		t.Errorf("neither is in the store after 30 minutes; %v", l.posts)
	}
}

// 6. The operator's own correction and forget while a clean-up is under way.
func TestY9OperatorsCorrectionDuringACleanUp(t *testing.T) {
	live(t)
	t.Setenv("KARMAX_MEMORY_OUTBOX_PACE", "20s")
	r := newOutRig(t)
	l := newBulkY(r)
	srv := httptest.NewServer(l)
	defer srv.Close()
	r.url = srv.URL
	old := r.clock.now().Add(-24 * time.Hour).Unix()
	for i := range 3000 {
		p := fmt.Sprintf("facts/projects/p%04d.md", i)
		l.docs[p] = &tdoc{content: fmt.Sprintf("Project %04d.", i), upd: old}
	}
	l.docs[kpath] = &tdoc{content: kestrel, upd: old}
	r.restart(true)
	for i := range 3000 {
		p := fmt.Sprintf("facts/projects/p%04d.md", i)
		zq(t, r, p, MemoryEntry{ID: p}, fmt.Sprintf("Project %04d.", i))
	}
	r.run(2)
	start := r.clock.now()
	e := edit(kpath, "Kestrel is on Monday.", Internal("test"), Date{})
	zq(t, r, kpath, e, kestrel)
	bf := zf(r, "A dated fact.")
	bf.OccurredAt = start.Add(-72 * time.Hour)
	zq(t, r, "facts/context/dated.md", bf)
	var c, d time.Duration
	for range 24 * 60 {
		r.run(1)
		l.apply()
		if x := l.get(kpath); c == 0 && x != nil && strings.Contains(x.content, "Monday") {
			c = r.clock.now().Sub(start)
		}
		if d == 0 && l.get("facts/context/dated.md") != nil {
			d = r.clock.now().Sub(start)
		}
		if c != 0 && d != 0 {
			break
		}
	}
	t.Logf("the correction arrived after %v, the dated fact after %v", c, d)
}

// 1d. The same through the manager: two plans whose ends are swapped.
func TestYAEndsSwappedThroughTheManager(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	d1, d2 := time.Now().Add(10*24*time.Hour), time.Now().Add(20*24*time.Hour)
	say := func(text string, end time.Time) Saved {
		e := fact("bo", text)
		e.Category, e.ExpiresAt, e.EndsApart = "task", &end, true
		s, err := r.m.Save(context.Background(), e)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	say("Bo is on leave.", d1)
	say("Kite is quiet for now.", d2)
	r.run(120)
	for p, d := range l.docs {
		t.Log("before", p, d.content)
	}
	t.Logf("%+v", say("Bo is on leave.", d2))
	t.Logf("%+v", say("Kite is quiet for now.", d1))
	n := len(l.posts)
	r.run(150)
	st, _ := r.o.status()
	for p, d := range l.docs {
		t.Log("after", p, d.content)
	}
	if st.Unsaved != 0 {
		rows, _ := r.db.HeldMemory("test-ns")
		for _, x := range rows {
			t.Logf("%s %s tries %d failing %d %s", x.Path, x.Status, x.Attempts, x.Failing, x.Entry)
		}
		t.Errorf("2.5 hours later %d are unsaved, %d were sent, stuck since %v", st.Unsaved, len(l.posts)-n, st.StuckSince)
	}
}
