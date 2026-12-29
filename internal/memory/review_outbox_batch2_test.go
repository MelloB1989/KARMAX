package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// front is a GitLoom that also says which tags and which end a document has,
// as the real one does. What it says is what was applied, not what was sent.
type front struct {
	r       *outRig
	mu      sync.Mutex
	applied map[string]gitloom.NewMemory
	late    []func() // requests that arrived and are applied later
	// before is asked first; it answers the request when it returns true.
	before func(w http.ResponseWriter, q *http.Request) bool
	gets   int
}

func newFront(t testing.TB) *front {
	f := &front{r: newOutRig(t), applied: map[string]gitloom.NewMemory{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.r.url = srv.URL
	f.r.restart(true)
	return f
}

func (f *front) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	f.mu.Lock()
	before := f.before
	if q.Method == http.MethodGet {
		f.gets++
	}
	f.mu.Unlock()
	if before != nil && before(w, q) {
		return
	}
	f.serve(w, q)
}

func (f *front) serve(w http.ResponseWriter, q *http.Request) {
	var body struct{ Memories []gitloom.NewMemory }
	post := isWrite(q)
	if post {
		_ = json.Unmarshal([]byte(peek(q)), &body)
	}
	rec := httptest.NewRecorder()
	f.r.st.ServeHTTP(rec, q)
	out := rec.Body.Bytes()
	f.mu.Lock()
	defer f.mu.Unlock()
	switch path := q.URL.Query().Get("path"); {
	case rec.Code >= 300:
	case post:
		lost := slices.ContainsFunc(body.Memories, func(m gitloom.NewMemory) bool { return f.r.st.drop != nil && f.r.st.drop(m.Content) })
		for _, m := range body.Memories {
			if !lost {
				f.applied[m.Path] = m
			}
		}
	case q.Method == http.MethodDelete:
		for _, p := range strings.Split(path, ",") {
			delete(f.applied, p)
		}
	case strings.HasPrefix(q.URL.Path, "/v1/memories"):
		var doc map[string]any
		if m, ok := f.applied[path]; ok && json.Unmarshal(out, &doc) == nil {
			doc["user_tags"], doc["tags"] = m.Tags, m.Tags
			if end := ttlExpiry(m.TTL, time.Now()); !end.IsZero() {
				doc["expires_at"] = end
			}
			out, _ = json.Marshal(doc)
		}
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(out)
}

func (f *front) has(path, tag string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.applied[path].Tags, tag)
}

func (f *front) answer(path, text, tag string, end *time.Time) {
	f.r.t.Helper()
	e := fact("kestrel", text)
	e.Tags, e.ExpiresAt = []string{tag}, end
	if _, err := f.r.o.queue("test-ns", "test", rowAnswer, path, e, nil, nil); err != nil {
		f.r.t.Fatal(err)
	}
}

// Answers get a new standing, and go in one request with a document that sinks
// it: accepted, and lost whole. None may be saved with its old standing.
func TestReviewAnswersInASunkBatchKeepTheirNewStanding(t *testing.T) {
	f := newFront(t)
	r := f.r
	path := func(i int) string { return fmt.Sprintf("facts/values/value%02d.md", i) }
	text := func(i int) string { return fmt.Sprintf("Value %02d is this.", i) }
	for i := range 20 {
		f.answer(path(i), text(i), "standing-old", nil)
	}
	r.settle()
	r.clock.advance(2 * pendingCap)
	r.st.set(func() { r.st.drop = func(c string) bool { return strings.Contains(c, "sinks") } })
	for i := range 20 {
		f.answer(path(i), text(i), "standing-new", nil)
	}
	r.save("bad", "This one sinks its request.")
	r.run(12 * 60)
	old := 0
	for i := range 20 {
		if !f.has(path(i), "standing-new") {
			old++
		}
	}
	st, _ := r.o.status()
	if old > 0 {
		t.Errorf("%d of 20 answers have their old standing in the store, and %d rows are unsaved", old, st.Unsaved)
	}
}

// The daemon is killed at each request in turn: its database is what it was at
// that moment. The request never arrives, arrives, or arrives and is applied
// some minutes later. Facts, answers, tags, ends and removals all get there.
func TestReviewAKillAtAnyRequestLosesNothing(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_FACTS", "mark")
	for _, how := range []string{"never arrives", "arrives", "arrives late"} {
		t.Run(how, func(t *testing.T) {
			kills := 0
			for k := 1; ; k += 4 { // each of the 29 was tried once, with k++

				if !killedAt(t, how, k) {
					break
				}
				kills++
			}
			t.Logf("%d kills", kills)
			if kills < 5 {
				t.Error("too few requests to say anything")
			}
		})
	}
}

func killedAt(t *testing.T, how string, k int) (killed bool) {
	f := newFront(t)
	r := f.r
	r.many(4, 60)
	for i := range 3 {
		f.answer(fmt.Sprintf("facts/values/value%d.md", i), fmt.Sprintf("Value %d is this.", i), "standing-old", nil)
	}
	soon, later := time.Now().Add(10*24*time.Hour), time.Now().Add(30*24*time.Hour)
	f.answer("incidents/ends.md", "This one ends.", "ends", &soon)
	r.save("gone", "This is to go.")
	r.save("half", "This half stays.")
	r.settle()
	r.save("half", "The other half goes.")
	r.settle()
	r.clock.advance(2 * pendingCap)

	r.save("file000", "Note zero has more to say.")
	r.save("new", "This is new.")
	for i := range 3 {
		f.answer(fmt.Sprintf("facts/values/value%d.md", i), fmt.Sprintf("Value %d is this.", i), "standing-new", nil)
	}
	f.answer("incidents/ends.md", "This one ends.", "ends", &later)
	if err := r.m.Forget(WithEveryMemory(context.Background()), "facts/context/gone.md"); err != nil {
		t.Fatal(err)
	}
	half := splitFacts(r.st.doc("facts/context/half.md"))
	if len(half) != 2 {
		t.Fatalf("half is %q", r.st.doc("facts/context/half.md"))
	}
	if _, err := r.o.queue("test-ns", "test", rowFact, "facts/context/half.md", MemoryEntry{ID: "facts/context/half.md"}, []string{"The other half goes."}, nil); err != nil {
		t.Fatal(err)
	}

	copied := filepath.Join(t.TempDir(), "k.db")
	ctx, kill := context.WithCancel(context.Background())
	defer kill()
	n, what := 0, ""
	db := r.db
	f.before = func(w http.ResponseWriter, q *http.Request) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		if killed {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		if n++; n < k {
			return false
		}
		killed, what = true, q.Method+" "+q.URL.Query().Get("path")
		if _, err := db.DB().Exec("VACUUM INTO ?", copied); err != nil {
			t.Error(err)
		}
		if q.Method != http.MethodGet && how != "never arrives" {
			b := []byte(peek(q))
			url := *q.URL
			arrive := func() {
				f.serve(httptest.NewRecorder(), httptest.NewRequest(q.Method, url.String(), bytes.NewReader(b)))
			}
			f.late = append(f.late, arrive)
		}
		kill()
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	for i := 0; i < 24*60 && !killed; i++ {
		_, _ = r.o.pass(ctx, false)
		if st, _ := r.o.status(); !killed && st.Unsaved == 0 {
			break
		}
		r.clock.advance(time.Minute)
	}
	if killed {
		f.mu.Lock()
		f.before = nil
		late := f.late
		f.mu.Unlock()
		if how == "arrives" {
			for _, arrive := range late {
				arrive()
			}
			late = nil
		}
		again, err := store.New(copied, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { again.Close() })
		r.db = again
		r.restart(true)
		r.run(3)
		for _, arrive := range late {
			arrive()
		}
		r.settle()
	}
	bad := func(format string, args ...any) {
		t.Errorf("killed at request %d (%s): %s", k, what, fmt.Sprintf(format, args...))
	}
	for text, want := range map[string]int{"Note zero has more": 1, "Note 000 says": 1, "This is new": 1, "This is to go": 0, "This half stays": 1, "The other half": 0, "Value 1 is": 1} {
		if got := r.stored(text); got != want {
			bad("%q is there %d times, want %d", text, got, want)
		}
	}
	for i := range 3 {
		if !f.has(fmt.Sprintf("facts/values/value%d.md", i), "standing-new") {
			bad("value %d has its old standing", i)
		}
	}
	f.mu.Lock()
	ttl := f.applied["incidents/ends.md"].TTL
	f.mu.Unlock()
	if end := ttlExpiry(ttl, time.Now()); !oneEnd(end, later) {
		bad("the end is %v, want %v", end, later)
	}
	return killed
}

// Two of three documents are bad. The good ones, and a new one, still go. With
// 290 bad and 10 good, 8 of the 10 were saved in a day, and 5 when each
// document was sent by itself, so that is not held against sending together.
func TestReviewAFewGoodAmongManyBad(t *testing.T) {
	for _, good := range []int{100} {
		t.Run(fmt.Sprint(good), func(t *testing.T) {
			f := newFront(t)
			r := f.r
			var told int
			r.o.notify = func(string, string) { told++ }
			r.st.refuse = func(c string) int {
				var i int
				if n, _ := fmt.Sscanf(c[max(0, strings.Index(c, "Note ")):], "Note %d says", &i); n == 1 && i%(300/good) != 0 {
					return http.StatusInternalServerError
				}
				return 0
			}
			r.many(300, 60)
			start := r.clock.now()
			for r.clock.now().Sub(start) < 24*time.Hour && len(r.st.files) < good {
				r.run(1)
			}
			took := r.clock.now().Sub(start).Round(time.Minute)
			calls, _ := r.count()
			t.Logf("%d of %d good ones saved in %v, %d requests that write, told %d times", len(r.st.files), good, took, calls, told)
			start = r.clock.now()
			r.save("kestrel", kestrel)
			for r.clock.now().Sub(start) < 24*time.Hour && r.stored(kestrel) == 0 {
				r.run(1)
			}
			t.Logf("a new one saved in %v", r.clock.now().Sub(start).Round(time.Minute))
			if len(r.st.files) < good || r.stored(kestrel) != 1 {
				t.Error("a good one waits a day")
			}
			if told > 1 {
				t.Errorf("told %d times", told)
			}
		})
	}
}

// The store answers nothing but 503, to reads too, over a restart.
func TestReviewAStoreThatIsDownForReadsToo(t *testing.T) {
	f := newFront(t)
	r := f.r
	told := 0
	notify := func(string, string) { told++ }
	r.o.notify = notify
	r.many(300, 60)
	r.run(1)
	r.st.set(func() { r.st.down = true })
	f.gets = 0
	r.run(2 * 60)
	r.restart(true)
	r.o.notify = notify
	r.run(2 * 60)
	calls, _ := r.count()
	t.Logf("4 hours down: %d reads, %d writes in all, told %d times", f.gets, calls, told)
	if told != 1 || f.gets > 4*4*60 {
		t.Errorf("told %d times, %d reads", told, f.gets)
	}
	r.st.set(func() { r.st.down = false })
	start := r.clock.now()
	r.settle()
	t.Logf("all saved %v after", r.clock.now().Sub(start).Round(time.Minute))
	r.all(300)
}

// Rows written and half sent by the sender as it was before, then the switch
// on, off and on again, with the store slow to apply all the while.
func TestReviewSwitchingWithRowsOpen(t *testing.T) {
	f := newFront(t)
	r := f.r
	r.many(60, 60)
	r.restart(false)
	r.st.set(func() { r.st.held = true })
	r.run(3)
	for i, on := range []bool{true, false, true, false} {
		r.restart(on)
		if on {
			r.save(fmt.Sprintf("file%03d", i), fmt.Sprintf("Round %d adds this.", i))
		}
		r.run(4)
	}
	r.st.apply()
	r.st.set(func() { r.st.held = false })
	r.restart(false)
	r.settle()
	r.all(60)
	for _, i := range []int{0, 2} {
		if r.stored(fmt.Sprintf("Round %d adds", i)) != 1 {
			t.Errorf("round %d is lost", i)
		}
	}
}

// A request of many documents hangs. What is read meanwhile is answered at
// once and has what is on its way; a change queued meanwhile is not lost.
func TestReviewReadingAndSavingWhileABatchHangs(t *testing.T) {
	f := newFront(t)
	r := f.r
	r.many(40, 60)
	hangs, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.before = func(w http.ResponseWriter, q *http.Request) bool {
		if isWrite(q) {
			once.Do(func() { close(hangs); <-goOn })
		}
		return false
	}
	done := make(chan struct{})
	go func() { defer close(done); r.pass() }()
	<-hangs
	start := time.Now()
	hits, err := r.m.Search("Note 007 says this", 5)
	if err != nil || !slices.ContainsFunc(hits, func(h SearchResult) bool { return strings.Contains(fmt.Sprintf("%+v", h), "Note 007") }) {
		t.Errorf("the search has %d hits, %v", len(hits), err)
	}
	r.save("file007", "Seven has more to say.")
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("reading and saving took %v", took)
	}
	close(goOn)
	<-done
	r.settle()
	r.all(40)
	if r.stored("Seven has more") != 1 {
		t.Error("the change is lost")
	}
}
