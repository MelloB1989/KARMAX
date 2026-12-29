package memory

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
)

// many queues n notes, each a document of its own with about size bytes.
func (r *outRig) many(n, size int) {
	r.t.Helper()
	for i := range n {
		r.save(fmt.Sprintf("file%03d", i), fileText(i, size))
	}
}

func fileText(i, size int) string {
	text := fmt.Sprintf("Note %03d says this.", i)
	return text + strings.Repeat(" more", max(0, size-len(text))/5)
}

// run is the sender's own loop for some minutes: it looks again when it said.
func (r *outRig) run(minutes int) {
	for end := r.clock.now().Add(time.Duration(minutes) * time.Minute); r.clock.now().Before(end); {
		next, _ := r.o.pass(context.Background(), false)
		r.clock.advance(min(max(next, time.Second), time.Minute))
	}
}

func (r *outRig) count() (calls, writes int) {
	r.st.set(func() { calls, writes = r.st.calls, r.st.writes })
	return
}

// all fails unless the store holds each of the n notes, once.
func (r *outRig) all(n int, but ...int) {
	r.t.Helper()
	skip := map[int]bool{}
	for _, i := range but {
		skip[i] = true
	}
	for i := range n {
		if want := fmt.Sprintf("Note %03d says", i); !skip[i] && r.stored(want) != 1 {
			r.t.Fatalf("%q is in the store %d times", want, r.stored(want))
		}
	}
}

func TestABacklogGoesInFewWrites(t *testing.T) {
	for _, size := range []int{100, 2000} {
		r := newOutRig(t)
		r.many(310, size)
		start := r.clock.now()
		r.settle()
		r.all(310)
		_, writes := r.count()
		t.Logf("310 notes of %d bytes: %d writes in %v", size, writes, r.clock.now().Sub(start))
		if most := 310*(size+300)/maxBatchBytes + 1; writes > most {
			t.Errorf("%d bytes: %d writes, want at most %d", size, writes, most)
		}
		if r.st.sent() != 310 {
			t.Errorf("%d documents sent for 310", r.st.sent())
		}
		for i, p := range r.st.posts {
			if want := fmt.Sprintf("facts/context/file%03d.md", i); p != want {
				t.Fatalf("document %d is %s, want %s: not in order", i, p, want)
			}
		}
	}
}

// Every request stays under what GitLoom takes: 256 KiB and 500 memories.
func TestABatchKeepsTheStoresLimits(t *testing.T) {
	r := newOutRig(t)
	r.st.extra = func(w http.ResponseWriter, q *http.Request) bool {
		if q.Method != http.MethodPost || q.URL.Path != "/v1/memories" {
			return false
		}
		// One too long by itself goes alone, as it always did.
		if n := strings.Count(peek(q), `"path":`); n > maxBatch || n > 1 && q.ContentLength > 256<<10 {
			t.Errorf("a request of %d memories, %d bytes", n, q.ContentLength)
		}
		return false
	}
	r.many(maxBatch+20, 20)
	r.save("big", "Big "+strings.Repeat("<&>", 40_000))
	r.save("wide", "Wide "+strings.Repeat("<&>", 9_000))
	r.settle()
	r.all(maxBatch + 20)
	if r.stored("Big ") != 1 || r.stored("Wide ") != 1 {
		t.Error("a long one is not stored")
	}
}

func TestTheSecondBatchWaitsAndALoneNoteDoesNot(t *testing.T) {
	r := newOutRig(t)
	calls := func() int { n, _ := r.count(); return n }
	r.save("kestrel", kestrel)
	r.pass()
	if calls() != 1 {
		t.Fatal("a single note was not sent at once")
	}
	r.save("osprey", "Osprey needs a new owner.")
	r.save("heron", "Heron is the search service.")
	r.clock.advance(59 * time.Second)
	next, err := r.o.pass(context.Background(), false)
	if calls() != 1 || err != nil || next > time.Second {
		t.Fatalf("%d writes within the minute, next look in %v, %v", calls(), next, err)
	}
	r.clock.advance(time.Second)
	r.pass()
	if calls() != 2 {
		t.Fatalf("%d writes, want both in the second", calls())
	}
	r.settle()
	r.clock.advance(time.Hour)
	r.save("kite", "Kite is quiet.")
	r.pass()
	if calls() != 3 {
		t.Error("a note after a quiet time waited")
	}
}

func TestThePaceIsASwitch(t *testing.T) {
	for v, want := range map[string]time.Duration{"": time.Minute, "5m": 5 * time.Minute, "off": 0, "nonsense": time.Minute} {
		t.Setenv("KARMAX_MEMORY_OUTBOX_PACE", v)
		if r := newOutRig(t); r.o.pace != want {
			t.Errorf("%q is %v, want %v", v, r.o.pace, want)
		}
	}
}

// One the store refuses is set aside, and the others are written once each.
func TestOneRefusedDocumentDoesNotHoldTheBatch(t *testing.T) {
	r := newOutRig(t)
	r.st.refuse = func(c string) int {
		if strings.Contains(c, "Note 077") {
			return http.StatusBadRequest
		}
		return 0
	}
	r.many(120, 100)
	r.run(30)
	r.all(120, 77)
	if st, _ := r.o.status(); st.Quarantined != 1 || st.Unsaved != 0 {
		t.Errorf("%+v", st)
	}
	if _, writes := r.count(); writes > 8 {
		t.Errorf("%d writes", writes)
	}
}

// The store says which one it is, so nothing has to be halved.
func TestTheStoreNamesTheRefusedDocument(t *testing.T) {
	r := newOutRig(t)
	r.st.extra = func(w http.ResponseWriter, q *http.Request) bool {
		if q.Method != http.MethodPost || q.URL.Path != "/v1/memories" {
			return false
		}
		body := peek(q)
		at := strings.Index(body, "Note 077")
		if at < 0 {
			return false
		}
		r.st.calls++
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{"error": map[string]any{"code": "invalid_path",
			"message": fmt.Sprintf("memory %d: path is not one", strings.Count(body[:at], "\"path\":")-1)}})
		return true
	}
	r.many(120, 100)
	r.run(5)
	r.all(120, 77)
	if calls, writes := r.count(); writes != 1 || calls != 3 {
		t.Errorf("%d requests and %d writes, want 3 and 1", calls, writes)
	}
}

// One the store accepts and cannot apply loses its whole batch without a
// word. The others still arrive, soon, and in few writes.
func TestADocumentThatSinksItsBatchIsFound(t *testing.T) {
	r := newOutRig(t)
	r.st.drop = func(c string) bool { return strings.Contains(c, "Note 077") }
	r.many(120, 100)
	r.run(4 * 60)
	r.all(120, 77)
	if _, writes := r.count(); writes > 40 {
		t.Errorf("%d writes", writes)
	}
	r.save("kestrel", kestrel)
	r.run(2)
	if r.stored(kestrel) != 1 {
		t.Error("a new note waits behind it")
	}
}

// The store accepts and applies nothing for a day, then catches up. What it
// accepted is not sent again and again meanwhile.
func TestAStoreThatIsBehindIsNotSentItAllAgain(t *testing.T) {
	r := newOutRig(t)
	r.many(310, 2000)
	r.st.held = true
	r.run(24 * 60)
	if n := r.st.sent(); n > 310+40 {
		t.Errorf("%d documents sent for 310", n)
	}
	if _, writes := r.count(); writes > 50 {
		t.Errorf("%d writes", writes)
	}
	r.st.apply()
	r.st.set(func() { r.st.held = false })
	r.settle()
	r.all(310)
}

func TestAFaultBacksOffKeepsTheQueueAndIsToldOnce(t *testing.T) {
	for name, status := range map[string]int{"a full disk": http.StatusInsufficientStorage, "a fault": http.StatusInternalServerError} {
		t.Run(name, func(t *testing.T) {
			r := newOutRig(t)
			var told []string
			notify := func(title, body string) { told = append(told, title+": "+body) }
			r.o.notify = notify
			r.st.refuse = func(string) int { return status }
			r.many(310, 100)
			r.run(6 * 60)
			r.restart(true)
			r.o.notify = notify
			r.run(6 * 60)
			calls, writes := r.count()
			if writes != 0 || calls > 12*7 {
				t.Errorf("%d requests in 12 hours", calls)
			}
			if st, _ := r.o.status(); st.Unsaved != 310 || st.Quarantined != 0 {
				t.Errorf("the queue is %+v", st)
			}
			if len(told) != 1 || strings.Contains(told[0], "Note") {
				t.Errorf("told %q", told)
			}
			r.st.set(func() { r.st.refuse = nil })
			r.run(90)
			r.all(310)
			if _, writes := r.count(); writes > 12 {
				t.Errorf("%d writes after it", writes)
			}
			r.st.set(func() { r.st.refuse = func(string) int { return status } })
			r.save("kestrel", kestrel)
			r.pass()
			if len(told) != 2 {
				t.Errorf("the next trouble was not told: %q", told)
			}
		})
	}
}

// A document the store chokes on does not keep the others.
func TestADocumentThatIsAFaultDoesNotHoldTheOthers(t *testing.T) {
	r := newOutRig(t)
	r.st.refuse = func(c string) int {
		if strings.Contains(c, "Note 077") {
			return http.StatusInternalServerError
		}
		return 0
	}
	r.many(120, 100)
	r.run(3 * 60)
	r.all(120, 77)
	if _, writes := r.count(); writes > 12 {
		t.Errorf("%d writes", writes)
	}
}

// killed is the daemon gone between the request and what it would have noted.
func TestAKillAroundABatchLosesAndDoublesNothing(t *testing.T) {
	for _, arrived := range []bool{true, false} {
		r := newOutRig(t)
		r.many(50, 100)
		ctx, kill := context.WithCancel(context.Background())
		r.st.held = true
		r.st.extra = func(w http.ResponseWriter, q *http.Request) bool {
			if q.Method != http.MethodPost || q.URL.Path != "/v1/memories" {
				return false
			}
			kill()
			r.st.extra = nil
			return !arrived
		}
		_, _ = r.o.pass(ctx, false)
		r.restart(true)
		r.run(3) // the store is slow to apply it
		r.st.apply()
		r.st.set(func() { r.st.held = false })
		r.settle()
		r.all(50)
		if want := map[bool]int{true: 50, false: 50}[arrived]; r.st.sent() != want {
			t.Errorf("arrived %v: %d documents reached the store, want %d", arrived, r.st.sent(), want)
		}
	}
}

// Forgets of whole documents go together too.
func TestForgetsGoTogether(t *testing.T) {
	r := newOutRig(t)
	r.many(40, 100)
	r.settle()
	_, before := r.count()
	r.clock.advance(2 * pendingCap)
	for i := range 40 {
		if err := r.m.Forget(WithEveryMemory(context.Background()), fmt.Sprintf("facts/context/file%03d.md", i)); err != nil {
			t.Fatal(err)
		}
	}
	r.settle()
	if len(r.st.files) != 0 {
		t.Errorf("%d documents are left", len(r.st.files))
	}
	if _, writes := r.count(); writes-before > 2 {
		t.Errorf("%d writes for 40 forgets", writes-before)
	}
}

// A change queued while a batch is put together is in it or after it.
func TestAChangeDuringABatchIsKept(t *testing.T) {
	r := newOutRig(t)
	r.many(20, 100)
	once := false
	r.st.extra = func(w http.ResponseWriter, q *http.Request) bool {
		if !once && q.Method == http.MethodGet && strings.Contains(q.URL.RawQuery, "file010") {
			once = true
			// Not by Save, which would ask this very server.
			if _, err := r.o.queue("test-ns", "test", rowFact, "facts/context/file003.md", fact("file003", "Note 003 has more to say."), nil, nil); err != nil {
				t.Error(err)
			}
		}
		return false
	}
	r.settle()
	r.all(20)
	if r.stored("more to say") != 1 {
		t.Error("the change is lost")
	}
}

// peek is a request's body, left to be read again.
func peek(q *http.Request) string {
	b, _ := io.ReadAll(q.Body)
	q.Body = io.NopCloser(bytes.NewReader(b))
	return string(b)
}

// Ten documents that the store answers with a fault, wherever they are among
// three hundred: the others are saved within the hour, in a bounded number of
// requests, and the bad ones are kept.
func TestTheGoodOnesAreSavedWithinTheHour(t *testing.T) {
	for name, at := range map[string]func(i int) int{
		"spread": func(i int) int { return i*30 + 7 }, "first": func(i int) int { return i },
		"last": func(i int) int { return 299 - i }, "sevenths": func(i int) int { return i * 7 },
	} {
		t.Run(name, func(t *testing.T) {
			r := newOutRig(t)
			var bad []int
			for i := range 10 {
				bad = append(bad, at(i))
			}
			r.st.refuse = func(c string) int {
				for _, i := range bad {
					if strings.Contains(c, fmt.Sprintf("Note %03d ", i)) {
						return http.StatusInternalServerError
					}
				}
				return 0
			}
			r.many(300, 50)
			start := r.clock.now()
			for r.clock.now().Sub(start) < time.Hour && len(r.st.files) < 290 {
				r.run(1)
			}
			calls, writes := r.count()
			t.Logf("%d saved in %v: %d requests, %d of them writes", len(r.st.files), r.clock.now().Sub(start).Round(time.Minute), calls, writes)
			r.all(300, bad...)
			if writes > 60 || calls > 200 {
				t.Error("too many requests")
			}
			r.run(24 * 60)
			if later, _ := r.count(); later-calls > 10*30 {
				t.Errorf("%d more requests in a day for the ten", later-calls)
			}
			if st, _ := r.o.status(); st.Unsaved != 10 {
				t.Errorf("%+v", st)
			}
		})
	}
}

// What a direct write adds while a batch is read is not written over by it.
func TestADirectWriteDuringABatchIsKept(t *testing.T) {
	r := newOutRig(t)
	r.many(20, 50)
	once := false
	r.st.extra = func(w http.ResponseWriter, q *http.Request) bool {
		if !once && q.Method == http.MethodGet && strings.Contains(q.URL.RawQuery, "file010") {
			once = true
			// As a direct write does, once it has the store's answer.
			r.st.files["facts/context/file003.md"] = "Written directly."
			r.m.remote.remember(gitloom.NewMemory{Path: "facts/context/file003.md", Content: "Written directly."}, time.Time{}, r.clock.now())
		}
		return false
	}
	r.settle()
	r.all(20)
	if r.stored("Written directly") != 1 {
		t.Error("the direct write is lost")
	}
}
