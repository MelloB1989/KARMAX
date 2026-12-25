package memory

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// says has reads of path answered with fields of the test's own, at the time
// that the document was last applied.
func (f *front) says(path string, fields func() map[string]any) {
	f.before = func(w http.ResponseWriter, q *http.Request) bool {
		if q.Method != http.MethodGet || q.URL.Query().Get("path") != path {
			return false
		}
		rec := httptest.NewRecorder()
		f.serve(rec, q)
		var doc map[string]any
		if rec.Code < 300 && json.Unmarshal(rec.Body.Bytes(), &doc) == nil {
			for k, v := range fields() {
				doc[k] = v
			}
			w.WriteHeader(rec.Code)
			writeJSON(w, doc)
			return true
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
		return true
	}
}

// A store that applies an answer and keeps other tags or another end for it:
// the row ends, not saved, and the operator hears of it once.
func TestAnAnswerTheStoreChangesIsNotSaved(t *testing.T) {
	soon := time.Now().Add(10 * 24 * time.Hour)
	for name, says := range map[string]map[string]any{
		"other tags": {"user_tags": []string{"else"}, "tags": []string{"else"}},
		"no tags":    {"user_tags": []string{}, "tags": []string{}},
		"a tag more": {"user_tags": []string{"standing", "standing-old"}},
		"no end":     {"expires_at": nil},
		"other end":  {"expires_at": time.Now().Add(90 * 24 * time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KARMAX_MEMORY_FACTS", "mark")
			f := newFront(t)
			r := f.r
			told := 0
			r.o.notify = func(string, string) { told++ }
			const path = "incidents/ends.md"
			applied, n := time.Time{}, 0
			f.says(path, func() map[string]any {
				if sent := r.st.sent(); sent != n {
					applied, n = r.clock.now(), sent
				}
				out := map[string]any{"updated_at": applied}
				for k, v := range says {
					out[k] = v
				}
				return out
			})
			f.answer(path, "This one ends.", "standing", &soon)
			r.run(24 * 60)
			st, _ := r.o.status()
			if st.Unsaved != 0 || st.Quarantined != 1 || !strings.Contains(st.Quarantine[0], "does not keep") {
				t.Errorf("%+v", st)
			}
			if told != 1 {
				t.Errorf("told %d times", told)
			}
			if n > 8 {
				t.Errorf("sent %d times", n)
			}
		})
	}
}

// The store takes answers and applies nothing for a day. Their old copies say
// so, and none is given up or taken for saved.
func TestAnswersOutlastAStoreThatIsStuck(t *testing.T) {
	f := newFront(t)
	r := f.r
	const path = "facts/values/kestrel.md"
	f.answer(path, "Kestrel is in Go.", "standing-old", nil)
	r.settle()
	r.clock.advance(2 * pendingCap)
	stuck := true
	r.st.set(func() { r.st.drop = func(string) bool { return stuck } })
	f.answer(path, "Kestrel is in Go.", "standing-new", nil)
	r.run(24 * 60)
	if st, _ := r.o.status(); st.Unsaved != 1 || st.Quarantined != 0 {
		t.Errorf("%+v", st)
	}
	r.st.set(func() { stuck = false })
	r.settle()
	if !f.has(path, "standing-new") {
		t.Error("the new standing is lost")
	}
}
