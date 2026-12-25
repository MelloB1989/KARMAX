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

// A store that does as it is told, and counts an end from when the thing
// happened, as GitLoom does. No answer may stay unsaved in it, be sent again
// and again, or be set aside, whatever its end and whichever switches are on.
func TestAnAnswerWithAnEndIsSaved(t *testing.T) {
	const path = "incidents/leave.md"
	day := 24 * time.Hour
	type step struct {
		text    string
		end     time.Duration // from when the case starts, 0 for none
		forGood bool
		ago     time.Duration // when it was told
		fact    bool          // a fact added to the file, not an answer
	}
	for name, c := range map[string]struct {
		steps    []step
		together bool          // all are queued before the first is sent
		want     time.Duration // 0 for good
	}{
		"an end":                    {steps: []step{{text: "Bo is on leave.", end: 5 * day}}, want: 5 * day},
		"told a week ago":           {steps: []step{{text: "Bo is on leave.", end: 5 * day, ago: 7 * day}}, want: 5 * day},
		"a later end":               {steps: []step{{text: "Bo is on leave.", end: 5 * day, ago: day}, {text: "Bo is on leave.", end: 15 * day}}, want: 15 * day},
		"a sooner end":              {steps: []step{{text: "Bo is on leave.", end: 15 * day, ago: day}, {text: "Bo is on leave.", end: 5 * day}}, want: 5 * day},
		"the same end again":        {steps: []step{{text: "Bo is on leave.", end: 5 * day, ago: day}, {text: "Bo is on leave.", end: 5 * day}}, want: 5 * day},
		"two ends before it goes":   {together: true, steps: []step{{text: "Bo is on leave.", end: 5 * day, ago: day}, {text: "Bo is away.", end: 15 * day}}, want: 15 * day},
		"a fact with a later end":   {steps: []step{{text: "Bo is on leave.", end: 5 * day, ago: day}, {text: "Kite is quiet.", end: 15 * day, fact: true}}, want: 15 * day},
		"a fact in the same send":   {together: true, steps: []step{{text: "Bo is on leave.", end: 5 * day, ago: day}, {text: "Kite is quiet.", end: 15 * day, fact: true}}, want: 15 * day},
		"its end dropped for good":  {steps: []step{{text: "Bo is on leave.", end: 5 * day, ago: day}, {text: "Bo is on leave.", forGood: true}}},
		"over before it is read":    {steps: []step{{text: "Bo is on leave.", end: 2 * time.Second}}, want: 2 * time.Second},
		"an end after one for good": {steps: []step{{text: "Bo is on leave.", forGood: true, ago: day}, {text: "Bo is on leave.", end: 5 * day}}, want: 5 * day},
	} {
		for mode, env := range map[string]string{"facts on": "KARMAX_MEMORY_FACTS=mark", "off": "", "reconcile": "KARMAX_MEMORY_RECONCILE=1"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				for _, k := range []string{"KARMAX_MEMORY_FACTS", "KARMAX_MEMORY_RECONCILE", "KARMAX_MEMORY_CAPTURE"} {
					t.Setenv(k, "")
				}
				if k, v, ok := strings.Cut(env, "="); ok {
					t.Setenv(k, v)
				}
				f := newFront(t)
				r := f.r
				start := time.Now()
				var end time.Time
				applied, n := time.Now(), 0
				f.says(path, func() map[string]any {
					if sent := r.st.sent(); sent != n {
						applied, n = time.Now(), sent
					}
					f.mu.Lock()
					m := f.applied[path]
					f.mu.Unlock()
					from, out := applied, map[string]any{"updated_at": r.clock.now()}
					// The SDK sends an instant as seconds.
					var sec int64
					if b, err := json.Marshal(m.OccurredAt); err != nil || json.Unmarshal(b, &sec) != nil {
						t.Errorf("occurred_at is %s, %v", b, err)
					} else if sec != 0 {
						from = time.Unix(sec, 0)
						out["occurred_at"] = sec
					}
					if end = ttlExpiry(m.TTL, from); !end.IsZero() {
						out["expires_at"] = end
					} else {
						out["expires_at"] = nil
					}
					return out
				})
				for _, x := range c.steps {
					e := fact("bo", x.text)
					at := time.Now().Add(-x.ago)
					e.Tags, e.ForGood, e.OccurredAt = []string{"standing"}, x.forGood, at
					if until := start.Add(x.end); x.end != 0 {
						e.ExpiresAt = &until
					}
					kind := rowAnswer
					if x.fact {
						kind = rowFact
					}
					if _, err := r.o.queue("test-ns", "test", kind, path, e, nil, nil); err != nil {
						t.Fatal(err)
					}
					if !c.together {
						if x.end != 0 && x.end < time.Minute {
							r.pass()
							if r.st.sent() != 1 {
								t.Fatal("it was over before it was sent")
							}
							time.Sleep(time.Until(*e.ExpiresAt) + 10*time.Millisecond)
						}
						// Not longer: ends are reckoned by the real clock too.
						r.run(15)
					}
				}
				r.run(24 * 60)
				if st, _ := r.o.status(); st.Unsaved != 0 || st.Quarantined != 0 {
					t.Fatalf("%+v; sent %d times, the store ends it %v", st, r.st.sent(), end)
				}
				if r.st.sent() > 2*len(c.steps) {
					t.Errorf("sent %d times", r.st.sent())
				}
				want := start.Add(c.want)
				switch {
				case c.want == 0:
					if !staysFor(end) {
						t.Errorf("the store ends it %v, want it for good", end)
					}
				case env == "": // whole days, from when it happened
					if end.Sub(want).Abs() > 8*day {
						t.Errorf("the store ends it %v, want about %v", end, want)
					}
				case !oneEnd(end, want):
					t.Errorf("the store ends it %v, want %v", end, want)
				}
			})
		}
	}
}
