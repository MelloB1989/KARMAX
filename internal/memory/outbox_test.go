package memory

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// outStore is a GitLoom that can be slow, down, forgetful or picky, by hand.
type outStore struct {
	extra func(w http.ResponseWriter, r *http.Request) bool // answers what the rest of this does not
	mu    sync.Mutex
	files map[string]string
	// limited holds a retrieval to the limit it asks for.
	limited bool
	// held keeps accepted writes back until apply; lose drops the next n.
	held   bool
	queue  []func()
	lose   int
	down   bool
	refuse func(content string) int
	posts  []string // paths, in order
	calls  int      // requests that write, whatever they hold and however they end
	writes int      // those the store took: each is a new copy of its index and archive
	// drop is a document the store accepts and then fails to apply, which
	// loses everything that came in the same request.
	drop   func(content string) bool
	bodies []string
	last   map[string]gitloom.NewMemory // each document as it was last posted
	// supersedes and related are what documents were written with. As in
	// GitLoom, a write that leaves supersedes out keeps it.
	supersedes map[string]string
	related    map[string][]string
}

// storedAt is one moment: a clock that ticks between two reads would order
// documents by when they were asked for.
var storedAt = time.Now().Add(-time.Hour).Unix()

func (s *outStore) set(f func()) { s.mu.Lock(); defer s.mu.Unlock(); f() }

func (s *outStore) apply() {
	s.set(func() {
		for _, f := range s.queue {
			f()
		}
		s.queue = nil
	})
}

func (s *outStore) doc(path string) (out string) { s.set(func() { out = s.files[path] }); return }
func (s *outStore) sent() (out int)              { s.set(func() { out = len(s.posts) }); return }

func (s *outStore) accept(f func()) {
	switch {
	case s.lose > 0:
		s.lose--
	case s.held:
		s.queue = append(s.queue, f)
	default:
		f()
	}
}

func (s *outStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fail := func(status int, code string) {
		w.WriteHeader(status)
		writeJSON(w, map[string]any{"error": map[string]any{"code": code, "message": code}})
	}
	if s.down {
		fail(http.StatusServiceUnavailable, "down")
		return
	}
	if s.extra != nil && s.extra(w, r) {
		return
	}
	q := r.URL.Query()
	switch {
	case r.URL.Path == "/v1/namespaces":
		writeJSON(w, map[string]any{"status": "ok"})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
		var body struct {
			Memories []gitloom.NewMemory
		}
		_ = decodeJSON(r, &body)
		if s.last == nil {
			s.last = map[string]gitloom.NewMemory{}
		}
		s.calls++
		// Whole or not at all, as GitLoom: it checks every memory before it
		// takes any, and publishes what a request wrote in one go.
		dropped := false
		for _, m := range body.Memories {
			s.posts, s.bodies = append(s.posts, m.Path), append(s.bodies, m.Content)
			if s.refuse != nil {
				if status := s.refuse(m.Content); status != 0 {
					fail(status, "refused")
					return
				}
			}
			dropped = dropped || s.drop != nil && s.drop(m.Content)
		}
		s.writes++
		for _, m := range body.Memories {
			s.last[m.Path] = m
		}
		if dropped {
			writeJSON(w, map[string]any{"written": 1})
			return
		}
		s.accept(func() {
			for _, m := range body.Memories {
				s.files[m.Path] = m.Content
				if s.related == nil {
					s.supersedes, s.related = map[string]string{}, map[string][]string{}
				}
				if s.related[m.Path] = m.Related; m.Supersedes != "" {
					s.supersedes[m.Path] = m.Supersedes
				}
			}
		})
		writeJSON(w, map[string]any{"written": 1})
	case r.Method == http.MethodDelete:
		s.calls++
		s.writes++
		for _, p := range strings.Split(q.Get("path"), ",") {
			s.posts = append(s.posts, "-"+p)
			s.accept(func() {
				file, slug, section := strings.Cut(p, "#")
				if section {
					s.files[file] = cutSection(s.files[file], slug)
				} else {
					delete(s.files, file)
				}
			})
		}
		writeJSON(w, map[string]any{"status": "accepted"})
	case strings.HasPrefix(r.URL.Path, "/v1/memories"):
		file, slug, section := strings.Cut(q.Get("path"), "#")
		c, ok := s.files[file]
		title := ""
		if ok && section {
			ok = false
			for _, f := range splitFacts(c) {
				if f.header != "" && serverSlug(f.header) == slug {
					ok, title, c = true, f.header, f.body
					break // the one its forget cuts too (cutSection)
				}
			}
		}
		if !ok {
			fail(http.StatusNotFound, "not_found")
			return
		}
		writeJSON(w, map[string]any{"path": q.Get("path"), "title": title, "content": c, "updated_at": storedAt, "related": s.related[file]})
	case strings.HasPrefix(r.URL.Path, "/v1/tree"):
		var leaves []any
		for p := range s.files {
			leaves = append(leaves, map[string]any{"path": p, "summary": "a document"})
		}
		writeJSON(w, map[string]any{"tree": map[string]any{"path": "", "children": leaves}})
	case strings.HasPrefix(r.URL.Path, "/v1/retrieve"):
		var hits []any
		var paths []string
		for p, doc := range s.files {
			if q.Get("q") == "" || matchScore(q.Get("q"), doc) > 0 {
				paths = append(paths, p)
			}
		}
		// Best first, as the store ranks, and no more than asked for when the
		// test asks to be held to it (limitedRetrieve).
		sort.SliceStable(paths, func(i, j int) bool {
			a, b := matchScore(q.Get("q"), s.files[paths[i]]), matchScore(q.Get("q"), s.files[paths[j]])
			if a != b {
				return a > b
			}
			return paths[i] < paths[j]
		})
		if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 && s.limited && len(paths) > n {
			paths = paths[:n]
		}
		for _, p := range paths {
			hits = append(hits, map[string]any{"path": p, "content": s.files[p], "score": 0.5})
		}
		writeJSON(w, map[string]any{"memories": hits, "rank": "fused"})
	default:
		http.NotFound(w, r)
	}
}

type outRig struct {
	t     testing.TB
	st    *outStore
	db    *store.Store
	m     *Manager
	o     *outbox
	clock *testClock
	url   string
	// timeout bounds a call from the next restart on, 0 as the program has it. A
	// manager that runs reads its own at any time, so a test never changes that.
	timeout time.Duration
}

func newOutRig(t testing.TB) *outRig {
	st := &outStore{files: map[string]string{}}
	srv := httptest.NewServer(st)
	t.Cleanup(srv.Close)
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := &outRig{t: t, st: st, db: db, clock: &testClock{t: time.Now()}, url: srv.URL}
	r.restart(true)
	return r
}

// restart is the daemon coming back over the same database: everything held
// only in memory is gone.
func (r *outRig) restart(on bool) {
	r.t.Helper()
	m := NewManager("test", "test-ns", r.t.TempDir(), r.db, zap.NewNop())
	m.UseGitLoom(GitLoomConfig{APIKey: "test-key", BaseURL: r.url, Namespace: "test-ns", Timeout: r.timeout})
	r.t.Cleanup(m.Stop)
	o, err := newOutbox(r.db, zap.NewNop(), on, func(string, string) *gitloomBackend { return m.remote })
	if err != nil {
		r.t.Fatal(err)
	}
	o.now, m.remote.now, m.remote.out = r.clock.now, r.clock.now, o
	r.m, r.o = m, o
}

func (r *outRig) save(subject, text string) Saved {
	r.t.Helper()
	got, err := r.m.Save(context.Background(), fact(subject, text))
	if err != nil {
		r.t.Fatalf("save %q: %v", text, err)
	}
	return got
}

func fact(subject, text string) MemoryEntry {
	return MemoryEntry{Role: "system", Content: text, Tags: []string{subject}, Category: "context", Source: Internal("test")}
}

func (r *outRig) pass() { _, _ = r.o.pass(context.Background(), false) }

// settle runs the sender until nothing is unsaved, or fails after a day.
func (r *outRig) settle() {
	r.t.Helper()
	for range 24 * 60 {
		r.pass()
		if st, err := r.o.status(); err == nil && st.Unsaved == 0 {
			return
		}
		r.clock.advance(time.Minute)
	}
	st, _ := r.o.status()
	r.t.Fatalf("still unsaved after a day: %+v", st)
}

func (r *outRig) recalls(query, text string) bool {
	r.t.Helper()
	res, err := r.m.SearchSemantic(query, 10)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, x := range res {
		if strings.Contains(x.Entry.Content, text) {
			return true
		}
	}
	return false
}

const (
	kestrel = "The Kestrel release moved to Friday."
	kpath   = "facts/context/kestrel.md"
)

func TestAWriteIsSavedOnlyOnceTheStoreShowsIt(t *testing.T) {
	r := newOutRig(t)
	r.st.held = true
	got := r.save("kestrel", kestrel)
	if got.State != SaveQueued || !strings.HasPrefix(got.ID, outboxID) {
		t.Fatalf("saved = %+v, want queued", got)
	}
	if r.st.sent() != 0 {
		t.Fatal("the write went out before the sender ran")
	}
	if !r.recalls("kestrel release", kestrel) {
		t.Error("a queued fact is not recalled")
	}
	r.pass()
	if st, _ := r.o.status(); st.Unsaved != 1 || r.st.sent() != 1 {
		t.Fatalf("after the 202: %+v, %d posts; accepted is not saved", st, r.st.sent())
	}
	r.st.apply()
	r.clock.advance(2 * time.Minute)
	r.pass()
	if st, _ := r.o.status(); st.Unsaved != 0 {
		t.Fatalf("the store shows it and it is still unsaved: %+v", st)
	}
	if r.st.sent() != 1 {
		t.Errorf("%d posts for one write", r.st.sent())
	}
	if !r.recalls("kestrel release", kestrel) {
		t.Error("a saved fact is not recalled")
	}
}

func TestAnAcceptedWriteThatNeverArrivesIsSentAgain(t *testing.T) {
	r := newOutRig(t)
	r.st.lose = 2
	r.save("kestrel", kestrel)
	r.settle()
	if r.st.doc(kpath) != kestrel || r.st.sent() != 3 {
		t.Fatalf("doc = %q after %d posts", r.st.doc(kpath), r.st.sent())
	}
}

func TestABacklogOutlivesAnOutageAndKeepsThePace(t *testing.T) {
	r := newOutRig(t)
	r.st.down = true
	const subjects, each = 6, 5
	for i := range each {
		for s := range subjects {
			r.save(fmt.Sprintf("subject%d", s), fmt.Sprintf("Subject %d has fact number %d.", s, i))
		}
	}
	for range 90 {
		r.pass()
		r.clock.advance(time.Minute)
	}
	st, err := r.o.status()
	if err != nil || st.Unsaved != subjects*each || st.StuckSince.IsZero() || r.clock.now().Sub(st.StuckSince) < stuckTime {
		t.Fatalf("status during the outage = %+v, %v", st, err)
	}
	r.st.set(func() { r.st.down = false })
	start := r.clock.now()
	for r.o.some.Load() {
		before := r.st.calls
		r.pass()
		if n := r.st.calls - before; n > postsAMinute {
			t.Fatalf("%d posts in one minute", n)
		}
		r.clock.advance(time.Minute)
		if r.clock.now().Sub(start) > 3*time.Hour {
			t.Fatal("the backlog did not clear")
		}
	}
	for s := range subjects {
		doc := r.st.doc(fmt.Sprintf("facts/context/subject%d.md", s))
		for i := range each {
			if want := fmt.Sprintf("Subject %d has fact number %d.", s, i); strings.Count(doc, want) < 1 {
				t.Errorf("lost %q", want)
			}
		}
	}
	if r.st.sent() != subjects {
		t.Errorf("%d posts for %d documents: facts of one document go together", r.st.sent(), subjects)
	}
}

// A crash loses what is in memory at any step; the rows bring it back, once.
func TestACrashAtAnyStepLosesNothingAndDoublesNothing(t *testing.T) {
	steps := map[string]func(r *outRig){
		"before the post": func(r *outRig) {},
		"after the post, before it is applied": func(r *outRig) {
			r.st.held = true
			r.pass()
		},
		"after the post was applied, before that was recorded": func(r *outRig) {
			rows, _ := r.db.UnsavedMemory("test-ns")
			r.pass()
			// The record of the post is what the crash took.
			if err := r.db.UpdateMemoryOutbox(rows...); err != nil {
				r.t.Fatal(err)
			}
		},
		"after the post was lost": func(r *outRig) {
			r.st.lose = 1
			r.pass()
		},
	}
	for name, step := range steps {
		t.Run(name, func(t *testing.T) {
			r := newOutRig(t)
			r.st.files[kpath] = "Kestrel is the billing service."
			r.save("kestrel", kestrel)
			step(r)
			r.restart(true)
			if !r.recalls("kestrel release", kestrel) {
				t.Error("not recalled after the restart")
			}
			r.st.apply()
			r.st.set(func() { r.st.held = false })
			r.settle()
			doc := r.st.doc(kpath)
			if CountFacts(doc) != 2 || !strings.Contains(doc, "billing service") || !strings.Contains(doc, kestrel) {
				t.Fatalf("doc = %q, want both facts once", doc)
			}
		})
	}
}

func TestAFullDiskWritesDirectlyOrSaysSo(t *testing.T) {
	r := newOutRig(t)
	free := fillDisk(t, r.db)
	// Too long for the space left inside the last page.
	long := kestrel + strings.Repeat(" It carries one more detail.", 300)
	got, err := r.m.Save(context.Background(), fact("kestrel", long))
	if err != nil || got.State != SaveStored {
		t.Fatalf("with GitLoom up: %+v, %v", got, err)
	}
	if r.st.doc(kpath) != long {
		t.Fatalf("doc = %q", r.st.doc(kpath))
	}
	r.st.set(func() { r.st.down = true })
	if _, err := r.m.Save(context.Background(), fact("osprey", strings.ReplaceAll(long, "Kestrel", "Osprey"))); err == nil {
		t.Fatal("nothing could hold the fact, and the write reported success")
	}
	free()
	r.st.set(func() { r.st.down = false })
	r.save("osprey", "Osprey needs a new owner.")
	r.settle()
	if r.st.doc("facts/context/osprey.md") == "" {
		t.Error("writes do not recover once there is room")
	}
}

func fillDisk(t testing.TB, st *store.Store) func() {
	t.Helper()
	limit := func(pages int) {
		var now int
		if err := st.DB().QueryRow(fmt.Sprintf("PRAGMA max_page_count = %d", pages)).Scan(&now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.DB().Exec(`CREATE TABLE filler (x BLOB)`); err != nil {
		t.Fatal(err)
	}
	limit(1)
	for size := 3000; size > 0; size /= 2 {
		for {
			if _, err := st.DB().Exec(`INSERT INTO filler VALUES (randomblob(?))`, size); err != nil {
				break
			}
		}
	}
	return func() { limit(1 << 30) }
}

func TestARefusedWriteIsSetAsideAndBlocksNothing(t *testing.T) {
	r := newOutRig(t)
	r.st.refuse = func(c string) int {
		if strings.Contains(c, "unacceptable") {
			return http.StatusUnprocessableEntity
		}
		return 0
	}
	r.save("kestrel", kestrel)
	bad := r.save("kestrel", "Something unacceptable about Kestrel.")
	r.save("kestrel", "Kestrel is on call this week.")
	r.save("osprey", "Osprey needs a new owner.")
	r.settle()
	doc := r.st.doc(kpath)
	if !strings.Contains(doc, kestrel) || !strings.Contains(doc, "on call") || strings.Contains(doc, "unacceptable") {
		t.Errorf("doc = %q", doc)
	}
	if r.st.doc("facts/context/osprey.md") == "" {
		t.Error("another document was held up")
	}
	st, err := r.o.status()
	if err != nil || st.Quarantined != 1 || len(st.Quarantine) != 1 || !strings.Contains(st.Quarantine[0], bad.ID) {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if strings.Contains(st.Quarantine[0], "unacceptable") {
		t.Error("the status shows the refused text")
	}
}

func TestForgettingAQueuedFactKeepsItGone(t *testing.T) {
	ctx := context.Background()
	t.Run("before it is sent", func(t *testing.T) {
		r := newOutRig(t)
		id := r.save("kestrel", kestrel).ID
		if ok, err := r.m.ForgetFact(WithEveryMemory(ctx), id); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if r.recalls("kestrel release", kestrel) {
			t.Error("still recalled")
		}
		r.clock.advance(2 * pendingCap)
		r.settle()
		if r.st.doc(kpath) != "" {
			t.Errorf("doc = %q", r.st.doc(kpath))
		}
	})
	t.Run("while the store is applying it", func(t *testing.T) {
		r := newOutRig(t)
		r.st.held = true
		id := r.save("kestrel", kestrel).ID
		r.pass()
		if _, err := r.m.ForgetFact(WithEveryMemory(ctx), id); err != nil {
			t.Fatal(err)
		}
		r.pass()
		r.st.apply() // the write lands after the forget was asked for
		if r.recalls("kestrel release", kestrel) {
			t.Error("still recalled")
		}
		r.st.set(func() { r.st.held = false })
		r.settle()
		if r.st.doc(kpath) != "" {
			t.Errorf("it came back: %q", r.st.doc(kpath))
		}
	})
	t.Run("with another, and only one is said again", func(t *testing.T) {
		r := newOutRig(t)
		r.st.files[kpath] = "Kestrel is the billing service.\n\n## Kestrel moved\n\n" + kestrel
		if err := r.m.Forget(WithEveryMemory(context.Background()), kpath); err != nil {
			t.Fatal(err)
		}
		r.save("kestrel", kestrel)
		r.settle()
		if r.st.doc(kpath) != kestrel {
			t.Errorf("doc = %q", r.st.doc(kpath))
		}
	})
	t.Run("and said again it returns", func(t *testing.T) {
		r := newOutRig(t)
		id := r.save("kestrel", kestrel).ID
		if err := r.m.Forget(WithEveryMemory(context.Background()), id); err != nil {
			t.Fatal(err)
		}
		r.save("kestrel", kestrel)
		if !r.recalls("kestrel release", kestrel) {
			t.Error("a fact said again is not recalled")
		}
		r.settle()
		if r.st.doc(kpath) != kestrel {
			t.Errorf("doc = %q", r.st.doc(kpath))
		}
	})
}

func TestForgettingAStoredFactKeepsTheRest(t *testing.T) {
	r := newOutRig(t)
	r.st.files[kpath] = "Kestrel is the billing service.\n\n## Kestrel moved\n\n" + kestrel
	if err := r.m.Forget(WithEveryMemory(context.Background()), kpath+"#kestrel-moved"); err != nil {
		t.Fatal(err)
	}
	if r.recalls("kestrel release", kestrel) || !r.recalls("kestrel billing", "billing service") {
		t.Error("the forget does not show at once, or took too much")
	}
	r.settle()
	if got := r.st.doc(kpath); got != "Kestrel is the billing service." {
		t.Errorf("doc = %q", got)
	}
	if err := r.m.Forget(WithEveryMemory(context.Background()), kpath+"#kestrel-moved"); !errors.Is(err, ErrNotStored) {
		t.Errorf("forgetting it twice: %v, want ErrNotStored", err)
	}
}

func TestACorrectionIsOneWriteAndOneCopy(t *testing.T) {
	r := newOutRig(t)
	r.st.files[kpath] = "Kestrel is the billing service.\n\n## Kestrel moved\n\n" + kestrel
	replaced, err := r.m.Correct(WithEveryMemory(context.Background()), kpath+"#kestrel-moved", "The Kestrel release moved to Monday.")
	if err != nil || !replaced {
		t.Fatal(replaced, err)
	}
	r.restart(true)
	if r.recalls("kestrel release", "Friday") || !r.recalls("kestrel release", "Monday") {
		t.Error("recall does not show the correction, or still shows what it corrected")
	}
	r.settle()
	doc := r.st.doc(kpath)
	if strings.Contains(doc, "Friday") || strings.Count(doc, "moved to Monday.") != 1 || CountFacts(doc) != 2 || r.st.sent() != 1 {
		t.Fatalf("doc = %q after %d posts", doc, r.st.sent())
	}
	past, err := r.m.History(kpath)
	if err != nil || len(past) != 1 || past[0].Was != kestrel || past[0].Why != WhyCorrected {
		t.Fatalf("history = %+v, %v", past, err)
	}
}

func TestCorrectingAQueuedFactSendsOnlyTheCorrection(t *testing.T) {
	r := newOutRig(t)
	id := r.save("kestrel", kestrel).ID
	if replaced, err := r.m.Correct(WithEveryMemory(context.Background()), id, "The Kestrel release moved to Monday."); err != nil || !replaced {
		t.Fatal(replaced, err)
	}
	r.settle()
	if got := r.st.doc(kpath); got != "The Kestrel release moved to Monday." {
		t.Errorf("doc = %q", got)
	}
}

func TestRewritingADocumentKeepsWhatItKeeps(t *testing.T) {
	r := newOutRig(t)
	r.st.files[kpath] = "Kestrel is the billing service.\n\n## Kestrel moved\n\n" + kestrel
	now := "Kestrel is the billing service.\n\n## Kestrel moved\n\n" + monday
	if err := r.m.Update(WithEveryMemory(context.Background()), kpath, now); err != nil {
		t.Fatal(err)
	}
	look := func(when string) {
		t.Helper()
		if !r.recalls("kestrel billing", "billing service") || !r.recalls("kestrel release", "Monday") || r.recalls("kestrel release", "Friday") {
			t.Errorf("%s: recall is wrong", when)
		}
	}
	look("queued")
	start := r.clock.now()
	r.settle()
	look("saved")
	if r.st.doc(kpath) != now || r.st.sent() != 1 || r.clock.now().Sub(start) > 10*time.Minute {
		t.Errorf("doc = %q after %d posts and %v", r.st.doc(kpath), r.st.sent(), r.clock.now().Sub(start))
	}
	// And when a fact of it goes before it was sent.
	if err := r.m.Update(WithEveryMemory(context.Background()), kpath, now+"\n\n## Kestrel on call\n\nKestrel is on call."); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Forget(WithEveryMemory(context.Background()), kpath); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if r.st.doc(kpath) != "" {
		t.Errorf("doc = %q", r.st.doc(kpath))
	}
}

// One write can carry several sections, which the document holds as several facts.
func TestForgettingAQueuedWriteOfSeveralSections(t *testing.T) {
	r := newOutRig(t)
	id := r.save("kestrel", kestrel+"\n\n## Kestrel on call\n\nKestrel is on call.").ID
	r.pass()
	r.clock.advance(time.Minute)
	r.pass()
	if err := r.m.Forget(WithEveryMemory(context.Background()), id); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if r.st.doc(kpath) != "" {
		t.Errorf("doc = %q", r.st.doc(kpath))
	}
}

func TestLiveFactsGoBeforeBackfillAndLogs(t *testing.T) {
	r := newOutRig(t)
	if err := r.m.Write(LoopLog("ticker", "tick 1 done")); err != nil {
		t.Fatal(err)
	}
	old := fact("osprey", "Osprey started in spring.")
	old.OccurredAt = r.clock.now().AddDate(0, -3, 0)
	if err := r.m.Write(old); err != nil {
		t.Fatal(err)
	}
	r.save("kestrel", kestrel)
	r.settle()
	var order []string
	r.st.set(func() { order = append(order, r.st.posts...) })
	if len(order) != 3 || order[0] != kpath || order[1] != "facts/context/osprey.md" || !IsLoopLogPath(order[2]) {
		t.Errorf("order = %v", order)
	}
}

func TestSwitchedOffTheOutboxFlushesAndWritesGoStraight(t *testing.T) {
	r := newOutRig(t)
	r.save("kestrel", kestrel)
	r.restart(false)
	if !r.recalls("kestrel release", kestrel) {
		t.Error("what is left is not recalled")
	}
	got := r.save("kestrel", "Kestrel is on call this week.")
	if got.State != SaveStored || r.st.sent() != 1 {
		t.Fatalf("off: %+v after %d posts, want a direct write", got, r.st.sent())
	}
	if doc := r.st.doc(kpath); !strings.Contains(doc, kestrel) || !strings.Contains(doc, "on call") {
		t.Errorf("the direct write lost what was queued: %q", doc)
	}
	if err := r.o.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if doc := r.st.doc(kpath); CountFacts(doc) != 2 {
		t.Errorf("doc = %q", doc)
	}
}

func TestFlushIgnoresThePaceAndReportsAFailure(t *testing.T) {
	r := newOutRig(t)
	for i := range 7 {
		r.save(fmt.Sprintf("subject%d", i), fmt.Sprintf("Subject %d exists.", i))
	}
	r.st.set(func() { r.st.down = true })
	if err := r.o.flush(context.Background()); err == nil {
		t.Fatal("flushed into an outage without an error")
	}
	r.st.set(func() { r.st.down = false })
	if err := r.o.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.st.sent() != 7 {
		t.Errorf("%d posts", r.st.sent())
	}
}

func TestTheFactoryStartsNothingWithTheSwitchUnset(t *testing.T) {
	st := &outStore{files: map[string]string{}}
	srv := httptest.NewServer(st)
	defer srv.Close()
	build := func(db *store.Store) *ManagerFactory {
		f := NewFactory(t.TempDir(), db, zap.NewNop())
		f.UseGitLoom(GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"})
		return f
	}
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t.Setenv("KARMAX_MEMORY_OUTBOX", "")
	f := build(db)
	if f.stopOut != nil {
		t.Fatal("a sender runs with the switch unset")
	}
	if got, err := f.For("agent", "agent").Save(context.Background(), fact("kestrel", kestrel)); err != nil || got.State != SaveStored {
		t.Fatalf("%+v, %v", got, err)
	}
	if n, _, _, _, _ := db.MemoryOutboxCounts(); n != 0 {
		t.Fatalf("%d rows with the switch unset", n)
	}
	f.StopAll()

	t.Setenv("KARMAX_MEMORY_OUTBOX", "1")
	f = build(db)
	defer f.StopAll()
	if got, err := f.For("agent", "agent").Save(context.Background(), fact("osprey", "Osprey needs a new owner.")); err != nil || got.State != SaveQueued {
		t.Fatalf("%+v, %v", got, err)
	}
	for deadline := time.Now().Add(20 * time.Second); st.doc("facts/context/osprey.md") == ""; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the sender never sent it")
		}
	}
}

func TestNoSecretReachesTheStoreOrTheQueue(t *testing.T) {
	r := newOutRig(t)
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	r.save("kestrel", "The Kestrel deploy token is "+secret+" for now.")
	rows, err := r.db.UnsavedMemory("test-ns")
	if err != nil || len(rows) != 1 || strings.Contains(rows[0].Entry, secret) {
		t.Fatalf("queued with the secret: %v %v", rows, err)
	}
	r.settle()
	if doc := r.st.doc(kpath); strings.Contains(doc, secret) || !strings.Contains(doc, "[masked]") {
		t.Errorf("doc = %q", doc)
	}
}
