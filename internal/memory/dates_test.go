package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// datedNote is a document as GitLoom keeps it: with when it happened, how
// exactly that is known and from where.
type datedNote struct {
	Content, Precision, Source string
	Tags                       []string
	Confidence                 float64
	Occurred, End              int64
	ttl                        time.Duration
}

// dateLoom keeps what a write leaves out, as GitLoom's engine/keep.go does: an
// occurrence is one thing, and a write that brings one brings all of it.
type dateLoom struct {
	mu   sync.Mutex
	docs map[string]datedNote
	sent int
}

func (l *dateLoom) doc(path string) datedNote { l.mu.Lock(); defer l.mu.Unlock(); return l.docs[path] }

func (l *dateLoom) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	file, slug, section := strings.Cut(r.URL.Query().Get("path"), "#")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
		var body struct {
			Memories []struct {
				Path, Content, TTL string
				Tags               []string
				Confidence         float64
				Occurred           any `json:"occurred_at"`
			}
		}
		_ = decodeJSON(r, &body)
		for _, m := range body.Memories {
			l.sent++
			was, now := l.docs[m.Path], datedNote{Content: m.Content, Tags: m.Tags, Confidence: m.Confidence}
			switch at := m.Occurred.(type) {
			case nil:
				now.Occurred, now.Precision, now.Source = was.Occurred, was.Precision, was.Source
			case float64:
				now.Occurred = int64(at)
			case json.Number:
				now.Occurred, _ = at.Int64()
			case string:
				if day, err := time.Parse(time.DateOnly, at); err == nil {
					now.Occurred, now.Precision = day.Add(12*time.Hour).Unix(), "day"
				}
			}
			if len(now.Tags) == 0 {
				now.Tags = was.Tags
			}
			if now.Confidence == 0 {
				now.Confidence = was.Confidence
			}
			if now.ttl = was.ttl; m.TTL != "" {
				start := time.Now()
				now.ttl = ttlExpiry(m.TTL, start).Sub(start)
			}
			if now.ttl != 0 {
				now.End = time.Unix(now.Occurred, 0).Add(now.ttl).Unix()
			}
			l.docs[m.Path] = now
		}
		writeJSON(w, map[string]any{"written": 1})
	case r.Method == http.MethodDelete:
		if d := l.docs[file]; section {
			d.Content = cutSection(d.Content, slug)
			l.docs[file] = d
		} else {
			delete(l.docs, file)
		}
		writeJSON(w, map[string]any{"status": "accepted"})
	case strings.HasPrefix(r.URL.Path, "/v1/memories"):
		d, ok := l.docs[file]
		if ok && section {
			ok = false
			for _, f := range splitFacts(d.Content) {
				if !ok && f.header != "" && serverSlug(f.header) == slug {
					ok, d.Content = true, f.body
				}
			}
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"error": map[string]any{"code": "not_found", "message": "none"}})
			return
		}
		out := map[string]any{"path": r.URL.Query().Get("path"), "content": d.Content, "updated_at": time.Now().Unix(),
			"tags": d.Tags, "user_tags": d.Tags, "confidence": d.Confidence, "occurred_at": d.Occurred,
			"occurred_precision": d.Precision, "occurred_source": d.Source}
		if d.End != 0 {
			out["expires_at"] = d.End
		}
		writeJSON(w, out)
	default:
		writeJSON(w, map[string]any{"status": "ok"})
	}
}

const (
	oneNote   = "facts/projects/kestrel.md"
	twinNote  = "facts/projects/osprey.md"
	manyNotes = "facts/people/dana.md"
	dueNote   = "incidents/2026/03/heron.md"
	ships     = "Kestrel ships on Friday."
	shipsMon  = "Kestrel ships on Monday."
	inPune    = "Dana moved to Pune."
	inGoa     = "Dana moved to Goa."
)

func onDay(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 12, 0, 0, 0, time.UTC) }

// dateRig is a memory with notes from March, with the outbox and exact ends on
// or off.
func dateRig(t *testing.T, outbox bool) (*dateLoom, *outRig) {
	t.Setenv("KARMAX_TIMEZONE", "Asia/Kolkata")
	march := onDay(2026, 3, 2).Unix()
	due := time.Now().Add(20 * 24 * time.Hour).Unix()
	l := &dateLoom{docs: map[string]datedNote{
		oneNote:  {Content: ships, Tags: []string{"kestrel", "project"}, Confidence: 0.95, Occurred: march, Precision: "day", Source: "said"},
		twinNote: {Content: ships, Tags: []string{"osprey"}, Confidence: 0.5, Occurred: march, Precision: "day", Source: "said"},
		manyNotes: {Content: "Dana runs the design team.\n\n## 2026-01-10 — Dana moved to Pune\n\n" + inPune +
			"\n\n## 2026-02-03 — Dana has a cat\n\nDana has a cat.\n\n## 2026-03-02 — Dana likes tea\n\nDana likes tea.",
			Tags: []string{"dana"}, Confidence: 0.7, Occurred: march, Precision: "day", Source: "written"},
		dueNote: {Content: "Heron is due.", Tags: []string{"heron"}, Confidence: 0.7, Occurred: march, Precision: "day", Source: "said",
			End: due, ttl: time.Unix(due, 0).Sub(time.Unix(march, 0))},
	}}
	srv := httptest.NewServer(l)
	t.Cleanup(srv.Close)
	r := newOutRig(t)
	r.url = srv.URL
	r.restart(outbox)
	return l, r
}

func inEveryMode(t *testing.T, f func(t *testing.T, l *dateLoom, r *outRig)) {
	for _, outbox := range []bool{true, false} {
		for _, exact := range []string{"", "1"} {
			t.Run(fmt.Sprintf("outbox=%v reconcile=%q", outbox, exact), func(t *testing.T) {
				t.Setenv("KARMAX_MEMORY_RECONCILE", exact)
				l, r := dateRig(t, outbox)
				f(t, l, r)
			})
		}
	}
}

func correct(t *testing.T, r *outRig, handle, content, date string) (replaced bool) {
	t.Helper()
	var about Date
	if date != "" {
		var err error
		if about, err = ParseDate(date); err != nil {
			t.Fatal(err)
		}
	}
	replaced, err := r.m.CorrectOn(WithEveryMemory(WithOwnToken(context.Background())), handle, content, about)
	if err != nil {
		t.Fatalf("correct %s: %v", handle, err)
	}
	return replaced
}

// arrive lets everything that is queued reach the store.
func arrive(t *testing.T, r *outRig) {
	t.Helper()
	for range 30 {
		r.pass()
		r.clock.advance(time.Minute)
	}
	if st, err := r.o.status(); err != nil || st.Unsaved+st.Quarantined != 0 {
		t.Fatalf("not all of it arrived: %+v, %v", st, err)
	}
}

// but is the note with other words, and nothing else about it changed.
func (n datedNote) but(old, now string) datedNote {
	n.Content = strings.ReplaceAll(n.Content, old, now)
	return n
}

func same(t *testing.T, what string, got, want datedNote) {
	t.Helper()
	if got.ttl, want.ttl = 0, 0; !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %+v\nwant %+v", what, got, want)
	}
}

func TestACorrectionKeepsWhatTheNoteIsAbout(t *testing.T) {
	inEveryMode(t, func(t *testing.T, l *dateLoom, r *outRig) {
		one, twin, many := l.doc(oneNote), l.doc(twinNote), l.doc(manyNotes)
		if !correct(t, r, oneNote, shipsMon, "") {
			t.Error("a note of one fact was not replaced")
		}
		if !correct(t, r, manyNotes+"#2026-01-10-dana-moved-to-pune", inGoa, "") {
			t.Error("one section was not replaced")
		}
		arrive(t, r)
		same(t, "one fact", l.doc(oneNote), one.but(ships, shipsMon))
		same(t, "one section", l.doc(manyNotes), many.but("Dana moved to Pune", "Dana moved to Goa"))
		same(t, "another note with the same words", l.doc(twinNote), twin)

		// Corrected back, at once: the copy KARMAX has is its own.
		correct(t, r, oneNote, ships, "")
		correct(t, r, manyNotes+"#2026-01-10-dana-moved-to-goa", inPune, "")
		arrive(t, r)
		same(t, "one fact, corrected back", l.doc(oneNote), one)
		same(t, "one section, corrected back", l.doc(manyNotes), many)
	})
}

func TestACorrectionOfAWholeNoteOfManySectionsAddsToIt(t *testing.T) {
	inEveryMode(t, func(t *testing.T, l *dateLoom, r *outRig) {
		was := l.doc(manyNotes)
		if correct(t, r, manyNotes, "Dana left the team.", "") {
			t.Error("a subject of many facts was replaced by one of them")
		}
		arrive(t, r)
		got := l.doc(manyNotes)
		if !strings.HasPrefix(got.Content, was.Content) || !strings.HasSuffix(got.Content, "\n\nDana left the team.") {
			t.Errorf("the note says %q", got.Content)
		}
		got.Content = was.Content
		same(t, "all but the words", got, was)
	})
}

func TestACorrectionOfTheDate(t *testing.T) {
	inEveryMode(t, func(t *testing.T, l *dateLoom, r *outRig) {
		one, many := l.doc(oneNote), l.doc(manyNotes)
		correct(t, r, oneNote, ships, "2025-11-20") // only the date was wrong
		correct(t, r, manyNotes+"#2026-01-10-dana-moved-to-pune", inPune, "2026-01-12")
		arrive(t, r)
		want := one
		want.Occurred, want.Source = onDay(2025, 11, 20).Unix(), "" // GitLoom takes no source from a client
		same(t, "one fact", l.doc(oneNote), want)
		same(t, "one section", l.doc(manyNotes), many.but("2026-01-10 — Dana", "2026-01-12 — Dana"))

		correct(t, r, oneNote, ships, "2026-03-02")
		correct(t, r, manyNotes+"#2026-01-12-dana-moved-to-pune", inPune, "2026-01-10")
		arrive(t, r)
		one.Source = ""
		same(t, "one fact, dated back", l.doc(oneNote), one)
		same(t, "one section, dated back", l.doc(manyNotes), many)

		// The section that dates the note, now about an earlier day, and a time.
		correct(t, r, manyNotes+"#2026-03-02-dana-likes-tea", "Dana likes tea.", "2026-01-05")
		correct(t, r, oneNote, shipsMon, "2026-04-01T09:30:00+05:30")
		arrive(t, r)
		if got := l.doc(manyNotes); !strings.Contains(got.Content, "## 2026-01-05 — Dana likes tea") || got.Occurred != many.Occurred {
			// The opening fact has no date, so the note's may be its.
			t.Errorf("the note is %+v", got)
		}
		if got := l.doc(oneNote); got.Occurred != time.Date(2026, 4, 1, 4, 0, 0, 0, time.UTC).Unix() || got.Precision != "" || got.Content != shipsMon {
			t.Errorf("the note is %+v", got)
		}
	})
}

// Dated by a day long before, a TTL that is counted from today would end it.
func TestACorrectionKeepsTheEnd(t *testing.T) {
	inEveryMode(t, func(t *testing.T, l *dateLoom, r *outRig) {
		was := l.doc(dueNote)
		for _, date := range []string{"", "2026-02-01"} {
			correct(t, r, dueNote, "Heron is due"+strings.Repeat("!", len(date)+1), date)
			arrive(t, r)
			got := l.doc(dueNote)
			if off := time.Duration(got.End-was.End) * time.Second; off < -time.Hour || off > 49*time.Hour {
				t.Errorf("date %q: it ends %v from when it did", date, off)
			}
			if date == "" && (got.Occurred != was.Occurred || got.Source != was.Source) {
				t.Errorf("the note is %+v", got)
			}
		}
	})
}

func TestACorrectionOfAQueuedFactKeepsItsDate(t *testing.T) {
	l, r := dateRig(t, true)
	e := fact("falcon", "Falcon is red.")
	e.OccurredAt, e.DayOnly = onDay(2026, 2, 7), true
	saved, err := r.m.Save(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	correct(t, r, saved.ID, "Falcon is blue.", "")
	arrive(t, r)
	if got := l.doc("facts/context/falcon.md"); got.Content != "Falcon is blue." || got.Occurred != e.OccurredAt.Unix() || got.Precision != "day" {
		t.Errorf("the note is %+v", got)
	}
}

func TestACorrectionOfNothingMakesNothing(t *testing.T) {
	inEveryMode(t, func(t *testing.T, l *dateLoom, r *outRig) {
		for _, handle := range []string{"facts/projects/nothing.md", oneNote + "#2026-01-01-nothing"} {
			if _, err := r.m.Correct(WithEveryMemory(context.Background()), handle, shipsMon); !errors.Is(err, ErrNotStored) {
				t.Errorf("%s: %v, want ErrNotStored", handle, err)
			}
		}
		arrive(t, r)
		if l.sent != 0 || len(l.docs) != 4 {
			t.Errorf("%d writes, %d documents", l.sent, len(l.docs))
		}
	})
}

// Who corrects may narrow who is told it; the operator's own token changes
// nothing of where it came from.
func TestTheOwnTokenKeepsTheSourceOfWhatItCorrects(t *testing.T) {
	for _, outbox := range []bool{true, false} {
		_, r := dateRig(t, outbox)
		e := fact("falcon", "Falcon is red.")
		e.Source = ChatSource("slack", "", "C1", "U1", "m1", onDay(2026, 2, 7))
		if _, err := r.m.Save(context.Background(), e); err != nil {
			t.Fatal(err)
		}
		arrive(t, r)
		const path = "facts/context/falcon.md"
		correct(t, r, path, "Falcon is blue.", "")
		arrive(t, r)
		if got := r.m.SourceOfFacts([]string{path}); got.Chat != "C1" || got.Person != "U1" || got.Audience != e.Source.Audience {
			t.Errorf("outbox=%v: its source is %+v", outbox, got)
		}
		if _, err := r.m.Correct(WithEveryMemory(context.Background()), path, "Falcon is green."); err != nil {
			t.Fatal(err)
		}
		arrive(t, r)
		if got := r.m.SourceOfFacts([]string{path}); got.Audience != AudienceOperator {
			t.Errorf("outbox=%v: corrected by nobody known, it may be told to %q", outbox, got.Audience)
		}
	}
}

func TestADateIsChecked(t *testing.T) {
	t.Setenv("KARMAX_TIMEZONE", "Asia/Kolkata")
	for _, bad := range []string{"", "yesterday", "2026-02-30", "2026-13-01", "02/03/2026", "0026-03-02", "2226-03-02", "2026-03"} {
		if d, err := ParseDate(bad); err == nil {
			t.Errorf("%q was read as %v", bad, d)
		}
	}
	if d, err := ParseDate(" 2026-03-02 "); err != nil || !d.Day || !d.At.Equal(onDay(2026, 3, 2)) {
		t.Errorf("a day is %+v, %v", d, err)
	}
	if d, err := ParseDate("2026-03-02T10:00:00Z"); err != nil || d.Day || !d.At.Equal(time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("a time is %+v, %v", d, err)
	}
}

func TestTheLocalStoreRefusesADate(t *testing.T) {
	r := newOutRig(t)
	m := NewManager("test", "local", t.TempDir(), r.db, r.m.log)
	t.Cleanup(m.Stop)
	if err := r.db.AddMemoryEntry(store.StoredMemoryEntry{ID: "a", Namespace: "local", Content: ships}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CorrectOn(WithEveryMemory(context.Background()), "a", shipsMon, Date{onDay(2026, 3, 2), true}); !errors.Is(err, ErrNoDates) {
		t.Errorf("%v, want ErrNoDates", err)
	}
}
