package memory

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/store"
)

// trueLoom keeps and answers as GitLoom ca475dc does: model/tags.go
// NormalizeTag, engine/keep.go, frontmatter.ExpiresAt, nav.go handleGet.
type trueLoom struct {
	r     *outRig
	mu    sync.Mutex
	docs  map[string]*tdoc
	queue []func()
	held  bool
	lose  func() bool
	fail  func() int
	posts []string
	reqs  int
	log   []map[string]*tdoc
}
type tdoc struct {
	content  string
	tags     []string
	occ, end int64
	ttl      time.Duration
	upd      int64
}

func newTrue(t testing.TB) *trueLoom {
	l := &trueLoom{r: newOutRig(t), docs: map[string]*tdoc{}}
	srv := httptest.NewServer(l)
	t.Cleanup(srv.Close)
	l.r.url = srv.URL
	l.r.restart(true)
	return l
}
func (l *trueLoom) apply() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, f := range l.queue {
		f()
	}
	l.queue = nil
}
func (l *trueLoom) get(p string) *tdoc { l.mu.Lock(); defer l.mu.Unlock(); return l.docs[p] }
func (l *trueLoom) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fail := func(s int) {
		w.WriteHeader(s)
		writeJSON(w, map[string]any{"error": map[string]any{"code": "x", "message": "x"}})
	}
	switch {
	case q.URL.Path == "/v1/namespaces":
		writeJSON(w, map[string]any{"status": "ok"})
	case q.Method == http.MethodPost && q.URL.Path == "/v1/memories":
		var body struct {
			Memories []map[string]json.RawMessage
		}
		_ = decodeJSON(q, &body)
		l.reqs++
		if l.fail != nil {
			if s := l.fail(); s != 0 {
				fail(s)
				return
			}
		}
		lost := l.lose != nil && l.lose()
		var fs []func()
		for _, m := range body.Memories {
			var p string
			_ = json.Unmarshal(m["path"], &p)
			lost = lost || zlose != nil && zlose(p)
		}
		for _, m := range body.Memories {
			var path, content, ttl string
			var tags []string
			var occ int64
			_ = json.Unmarshal(m["path"], &path)
			_ = json.Unmarshal(m["content"], &content)
			_ = json.Unmarshal(m["ttl"], &ttl)
			_ = json.Unmarshal(m["tags"], &tags)
			_ = json.Unmarshal(m["occurred_at"], &occ)
			for i, t := range tags {
				tags[i] = strings.ToLower(strings.Join(strings.Fields(t), " "))
			}
			l.posts = append(l.posts, path)
			now := time.Now()
			fs = append(fs, func() {
				d := &tdoc{content: content, tags: tags, occ: occ, upd: l.r.clock.now().Unix()}
				if ttl != "" {
					d.ttl = ttlExpiry(ttl, now).Sub(now)
				}
				if old := l.docs[path]; old != nil {
					if len(d.tags) == 0 {
						d.tags = old.tags
					}
					if d.occ == 0 {
						d.occ = old.occ
					}
					if d.ttl == 0 {
						d.ttl = old.ttl
					}
				}
				if d.occ == 0 {
					d.occ = now.Unix()
				}
				if d.ttl != 0 {
					d.end = time.Unix(d.occ, 0).Add(d.ttl).Unix()
				}
				l.docs[path] = d
			})
		}
		if !lost {
			if l.held {
				l.queue = append(l.queue, fs...)
			} else {
				for _, f := range fs {
					f()
				}
			}
		}
		writeJSON(w, map[string]any{"written": len(fs)})
	case q.Method == http.MethodDelete:
		l.reqs++
		if l.fail != nil {
			if s := l.fail(); s != 0 {
				fail(s)
				return
			}
		}
		lost := l.lose != nil && l.lose()
		for _, p := range strings.Split(q.URL.Query().Get("path"), ",") {
			l.posts = append(l.posts, "-"+p)
			f := func() { delete(l.docs, p) }
			if lost {
			} else if l.held {
				l.queue = append(l.queue, f)
			} else {
				f()
			}
		}
		writeJSON(w, map[string]any{"status": "accepted"})
	case strings.HasPrefix(q.URL.Path, "/v1/retrieve"):
		hits := []any{}
		for p, d := range l.docs {
			if matchScore(q.URL.Query().Get("q"), d.content) > 0 {
				h := map[string]any{"path": p, "content": d.content, "score": 0.9, "tags": d.tags, "user_tags": d.tags, "occurred_at": d.occ, "updated_at": d.upd}
				if d.end != 0 {
					h["expires_at"] = d.end
				}
				hits = append(hits, h)
			}
		}
		writeJSON(w, map[string]any{"memories": hits, "rank": "fused"})
	case strings.HasPrefix(q.URL.Path, "/v1/memories"):
		d := l.docs[q.URL.Query().Get("path")]
		if d == nil {
			w.WriteHeader(404)
			writeJSON(w, map[string]any{"error": map[string]any{"code": "not_found", "message": "x"}})
			return
		}
		out := map[string]any{"path": q.URL.Query().Get("path"), "content": d.content, "updated_at": d.upd, "occurred_at": d.occ, "tags": append([]string{}, d.tags...), "user_tags": append([]string{}, d.tags...), "confidence": 0.85}
		if d.end != 0 {
			out["expires_at"] = d.end
		}
		writeJSON(w, out)
	default:
		http.NotFound(w, q)
	}
}

func live(t *testing.T) {
	for k, v := range map[string]string{"KARMAX_MEMORY_OUTBOX": "1", "KARMAX_MEMORY_RECONCILE": "1", "KARMAX_MEMORY_REVISIONS": "1", "KARMAX_MEMORY_FIND": "1", "KARMAX_MEMORY_SCOPES": "shadow", "KARMAX_MEMORY_FACTS": ""} {
		t.Setenv(k, v)
	}
}

func rowOf(t testing.TB, r *outRig, id string) store.MemoryOutboxRow {
	rows, err := r.db.MemoryOutboxByID(id)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	return rows[0]
}

// 1. GitLoom folds a run of spaces in a tag into one.
func TestZTagWithTwoSpaces(t *testing.T) {
	live(t)
	l := newTrue(t)
	e := fact("x", "Kestrel is in Go.")
	e.Tags, e.OccurredAt = []string{"kestrel  language"}, time.Now()
	id, err := l.r.o.queue("test-ns", "test", rowAnswer, "facts/answers/kestrel/a.md", e, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	l.r.run(24 * 60)
	if x := rowOf(t, l.r, id); x.Status != store.OutboxSaved {
		t.Errorf("status %v after %d sends: %s; the store has %+v", x.Status, len(l.posts), x.Reason, l.get("facts/answers/kestrel/a.md"))
	}
}

// 2. A corrected answer with another end, told of an earlier day, whose write is lost.
func TestZLostEndOfAnEarlierTelling(t *testing.T) {
	live(t)
	l := newTrue(t)
	const p = "incidents/2026/12/answers/bo/a.md"
	day := 24 * time.Hour
	q := func(end, ago time.Duration) string {
		e := fact("bo", "Bo is on leave.")
		x := time.Now().Add(end)
		e.ExpiresAt, e.OccurredAt = &x, time.Now().Add(-ago)
		id, err := l.r.o.queue("test-ns", "test", rowAnswer, p, e, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	q(15*day, 0)
	l.r.run(60)
	l.lose = func() bool { return true }
	id := q(5*day, day)
	l.r.run(60)
	x, d := rowOf(t, l.r, id), l.get(p)
	if x.Status == store.OutboxSaved {
		t.Errorf("saved, and the store ends it in %v, want 5 days", time.Until(time.Unix(d.end, 0)).Round(time.Hour))
	}
}

// 3. live switches: the same words with another tag.
func TestZSameWordsNewTag(t *testing.T) {
	live(t)
	l := newTrue(t)
	const p = "facts/context/kestrel.md"
	e := fact("kestrel", "Kestrel is in Go.")
	e.OccurredAt = time.Now()
	l.r.o.queue("test-ns", "test", rowFact, p, e, nil, nil)
	l.r.run(60)
	e.Tags = []string{"kestrel", "work:karmax-12"}
	id, _ := l.r.o.queue("test-ns", "test", rowFact, p, e, nil, nil)
	l.r.run(60)
	if x, d := rowOf(t, l.r, id), l.get(p); x.Status == store.OutboxSaved && !slices.Contains(d.tags, "work:karmax-12") {
		t.Errorf("saved after %d sends, and the store has the tags %q", len(l.posts), d.tags)
	}
}

// 4. facts with an end, on the live switches, some lost.
func TestZFactEnds(t *testing.T) {
	live(t)
	day := 24 * time.Hour
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("IST", 19800)} {
		for _, ago := range []time.Duration{-3 * day, -30 * day, 0, day, 400 * day} {
			for _, first := range []time.Duration{0, 3 * day, 40 * day} {
				for _, lost := range []int{0, 1, 2} {
					l := newTrue(t)
					const p = "incidents/2026/12/bo.md"
					if first != 0 {
						e := fact("bo", "Kite is quiet.")
						x := time.Now().Add(first).In(zone)
						e.ExpiresAt, e.OccurredAt = &x, time.Now().Add(-2*day)
						l.r.o.queue("test-ns", "test", rowFact, p, e, nil, nil)
						l.r.run(30)
					}
					n := lost
					l.lose = func() bool { n--; return n >= 0 }
					e := fact("bo", "Bo is on leave.")
					x := time.Now().Add(10*day + 1234567891).In(zone)
					e.ExpiresAt, e.OccurredAt = &x, time.Now().Add(-ago).In(zone)
					id, _ := l.r.o.queue("test-ns", "test", rowFact, p, e, nil, nil)
					l.r.run(24 * 60)
					row, d := rowOf(t, l.r, id), l.get(p)
					want := x
					if first == 40*day {
						want = time.Now().Add(first)
					}
					if row.Status != store.OutboxSaved || d == nil || !strings.Contains(d.content, "Bo is") || time.Unix(d.end, 0).Sub(want).Abs() > 3*time.Hour {
						t.Errorf("ago %v first %v lost %d: %v, posts %d, doc %+v, ends in %v want %v", ago, first, lost, row.Status, len(l.posts), d, time.Until(time.Unix(d.end, 0)), time.Until(want))
					}
				}
			}
		}
	}
}

// 5. an answer with the store's end, in odd zones and precision.
func TestZAnswerEnds(t *testing.T) {
	day := 24 * time.Hour
	for _, mode := range []string{"on", "live"} {
		live(t)
		if mode == "on" {
			t.Setenv("KARMAX_MEMORY_FACTS", "on")
		}
		for _, ago := range []time.Duration{-3 * day, -30 * day, 0, day, 400 * day, 60 * 365 * day} {
			for _, left := range []time.Duration{time.Hour, 10*day + 987654321, 60 * 365 * day} {
				l := newTrue(t)
				const p = "incidents/2026/12/answers/bo/a.md"
				e := fact("bo", "Bo is on leave.")
				x := time.Now().Add(left).In(time.FixedZone("x", -34200))
				e.ExpiresAt, e.OccurredAt = &x, time.Now().Add(-ago)
				id, _ := l.r.o.queue("test-ns", "test", rowAnswer, p, e, nil, nil)
				l.r.run(24 * 60)
				row, d := rowOf(t, l.r, id), l.get(p)
				if row.Status != store.OutboxSaved || len(l.posts) != 1 {
					t.Errorf("%s ago %v left %v: %v %s, posts %d, doc %+v", mode, ago, left, row.Status, row.Reason, len(l.posts), d)
				}
			}
		}
	}
}

// 6. random changes on the live switches, with lag, loss and refusals.
func TestZSim(t *testing.T) {
	live(t)
	for seed := range int64(60) {
		rnd := rand.New(rand.NewSource(seed))
		l := newTrue(t)
		r := l.r
		faults := true
		l.held = true
		l.lose = func() bool { return faults && rnd.Intn(6) == 0 }
		l.fail = func() int {
			if faults && rnd.Intn(6) == 0 {
				return 503
			}
			return 0
		}
		type want map[string]bool
		has := map[string]want{}
		n := 0
		step := func(mins int) {
			for range mins {
				r.pass()
				if rnd.Intn(3) == 0 {
					l.apply()
				}
				r.clock.advance(time.Minute)
			}
		}
		for range 60 {
			p := fmt.Sprintf("facts/context/s%d.md", rnd.Intn(5))
			if has[p] == nil {
				has[p] = want{}
			}
			var cur []string
			for k, v := range has[p] {
				if v {
					cur = append(cur, k)
				}
			}
			slices.Sort(cur)
			e := fact("s", "")
			e.OccurredAt = time.Now()
			switch op := rnd.Intn(6); {
			case op < 3 || len(cur) == 0:
				n++
				e.Content = fmt.Sprintf("Fact %d-%03d is so.", seed, n)
				if op == 0 { // says a forgotten one again
					for k, v := range has[p] {
						if !v && k < e.Content {
							e.Content = k
						}
					}
				}
				has[p][e.Content] = true
				_, _ = r.o.queue("test-ns", "test", rowFact, p, e, nil, nil)
			case op < 5:
				was := cur[rnd.Intn(len(cur))]
				n++
				e.Content = fmt.Sprintf("Fact %d-%03d is so.", seed, n)
				if op == 4 {
					e.Role, e.ID = roleEdit, p
				}
				has[p][was], has[p][e.Content] = false, true
				_, _ = r.o.queue("test-ns", "test", rowFact, p, e, []string{was}, nil)
			default:
				was := cur[rnd.Intn(len(cur))]
				has[p][was] = false
				_, _ = r.o.queue("test-ns", "test", rowFact, p, MemoryEntry{ID: p}, []string{was}, nil)
			}
			step(rnd.Intn(8))
			if rnd.Intn(15) == 0 {
				r.restart(true)
			}
		}
		faults = false
		for range 24 * 60 {
			r.pass()
			l.apply()
			r.clock.advance(time.Minute)
		}
		st, _ := r.o.status()
		if st.Unsaved != 0 || st.Quarantined != 0 {
			t.Errorf("seed %d: %+v", seed, st)
		}
		for p, w := range has {
			doc := ""
			if d := l.get(p); d != nil {
				doc = d.content
			}
			for k, v := range w {
				if c := strings.Count(doc, "\n"+k) + b2i(strings.HasPrefix(doc, k)); v && c != 1 || !v && c != 0 {
					t.Errorf("seed %d: %s %q want %v, there %d times", seed, p, k, v, c)
				}
			}
		}
	}
}

var _ gitloom.NewMemory
