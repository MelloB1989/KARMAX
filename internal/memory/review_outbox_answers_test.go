package memory

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// good runs an answer that the store keeps as it was sent, and says it in its
// own way (fields). It must be saved, and never set aside.
func (f *front) good(path string, fields func(sent []string, at time.Time) map[string]any, between func(n int)) {
	f.r.t.Helper()
	r := f.r
	told := 0
	r.o.notify = func(string, string) { told++ }
	applied, n := time.Time{}, 0
	f.says(path, func() map[string]any {
		if sent := r.st.sent(); sent != n {
			applied, n = r.clock.now(), sent
		}
		f.mu.Lock()
		tags := slices.Clone(f.applied[path].Tags)
		f.mu.Unlock()
		out := fields(tags, applied)
		if out["updated_at"] == nil {
			out["updated_at"] = applied.Unix()
		}
		return out
	})
	for i := range 6 {
		r.run(60)
		if between != nil {
			between(i)
		}
	}
	st, _ := r.o.status()
	if st.Unsaved != 0 || st.Quarantined != 0 || told != 0 {
		r.t.Errorf("%d unsaved, %d set aside, told %d times, sent %d times: %v", st.Unsaved, st.Quarantined, told, n, st.Quarantine)
	}
}

// The store says tags in its own order and case, with some of its own.
func TestReviewAGoodAnswerWithTheStoresOwnTagsIsSaved(t *testing.T) {
	f := newFront(t)
	const path = "facts/values/kestrel.md"
	f.answer(path, "Kestrel is in Go.", "Kestrel  Language", nil)
	f.good(path, func(sent []string, _ time.Time) map[string]any {
		up := []string{}
		for _, s := range sent {
			up = append([]string{strings.ToUpper(s)}, up...)
		}
		return map[string]any{"user_tags": up, "tags": append([]string{"inferred"}, up...)}
	}, nil)
}

// Ends of an answer about something long ago or today. GitLoom counts them from
// the day it is about (endAsTold).
func TestReviewAGoodAnswersEndInWholeDaysIsKept(t *testing.T) {
	for _, exact := range []string{"", "mark"} {
		for _, ago := range []time.Duration{0, 60 * 24 * time.Hour} {
			for _, left := range []time.Duration{3 * time.Hour, 25 * time.Hour, 30*24*time.Hour + 5*time.Hour} {
				t.Run(exact+" "+ago.String()+" "+left.String(), func(t *testing.T) {
					t.Setenv("KARMAX_MEMORY_FACTS", exact)
					f := newFront(t)
					const path = "incidents/ends.md"
					end, about := time.Now().Add(left), time.Now().Add(-ago)
					e := fact("ends", "This one ends.")
					e.ExpiresAt, e.OccurredAt = &end, about
					if _, err := f.r.o.queue("test-ns", "test", rowAnswer, path, e, nil, nil); err != nil {
						t.Fatal(err)
					}
					f.r.pass()
					f.r.clock.advance(2 * time.Minute)
					f.good(path, func(sent []string, _ time.Time) map[string]any {
						f.mu.Lock()
						m := f.applied[path]
						f.mu.Unlock()
						return map[string]any{"user_tags": sent, "tags": sent, "occurred_at": about, "expires_at": ttlExpiry(m.TTL, about)}
					}, nil)
				})
			}
		}
	}
}

// Somebody else adds a tag to the document once, right after it was applied.
func TestReviewAnothersTagDoesNotSetAnAnswerAside(t *testing.T) {
	f := newFront(t)
	const path = "facts/values/kestrel.md"
	f.answer(path, "Kestrel is in Go.", "standing", nil)
	f.good(path, func(sent []string, _ time.Time) map[string]any {
		if f.r.st.sent() == 1 {
			sent = append(sent, "added by hand")
		}
		return map[string]any{"user_tags": sent, "tags": sent}
	}, nil)
}

// An answer learned in one chat is reworded by the operator while it is on its
// way. Both end, and the operator's words are what is there.
func TestReviewAnAnswerCorrectedOnItsWayIsSettled(t *testing.T) {
	f := newFront(t)
	r := f.r
	const path = "facts/values/kestrel.md"
	from := Source{Conversation: "ana", Boundary: "ana"}
	e := fact("kestrel", "Kestrel is in Go.")
	e.Source, e.Tags = from, []string{"kestrel language", "boundary:ana"} // as documents does
	if _, err := r.o.queue("test-ns", "test", rowAnswer, path, e, nil, nil); err != nil {
		t.Fatal(err)
	}
	r.pass()
	r.clock.advance(20 * time.Second)
	edit := fact("kestrel", "Kestrel is in Rust.")
	edit.Role, edit.ID = roleEdit, path
	edit.Source = Internal("operator")
	if _, err := r.o.queue("test-ns", "test", rowFact, path, edit, []string{"Kestrel is in Go."}, nil); err != nil {
		t.Fatal(err)
	}
	f.good(path, func(sent []string, _ time.Time) map[string]any {
		return map[string]any{"user_tags": sent, "tags": sent}
	}, nil)
	if doc := r.st.doc(path); !strings.Contains(doc, "Rust") || strings.Contains(doc, "Go.") {
		t.Errorf("the store has %q", doc)
	}
}

// KARMAX starts again between each look. A changed answer is still set aside
// some day, and is never said to be saved.
func TestReviewAChangedAnswerOverRestarts(t *testing.T) {
	f := newFront(t)
	r := f.r
	const path = "facts/values/kestrel.md"
	f.answer(path, "Kestrel is in Go.", "standing", nil)
	applied, n := time.Time{}, 0
	f.says(path, func() map[string]any {
		if sent := r.st.sent(); sent != n {
			applied, n = r.clock.now(), sent
		}
		return map[string]any{"updated_at": applied.Unix(), "user_tags": []string{"else"}, "tags": []string{"else"}}
	})
	for range 12 {
		r.run(2)
		r.restart(true)
	}
	st, _ := r.o.status()
	t.Logf("sent %d times over 12 restarts, %d unsaved, %d set aside", n, st.Unsaved, st.Quarantined)
	if st.Unsaved+st.Quarantined != 1 {
		t.Error("it is counted as saved")
	}
	r.run(3 * 60)
	if st, _ := r.o.status(); st.Quarantined != 1 {
		t.Errorf("%+v", st)
	}
}
