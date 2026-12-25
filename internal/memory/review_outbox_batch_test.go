package memory

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func isWrite(q *http.Request) bool {
	return q.Method == http.MethodPost && q.URL.Path == "/v1/memories"
}

// An answer whose words are in the store already and whose standing or end is
// new is known to be there only by its post (see document). Noted as accepted
// before a request that never arrives, it must still be sent.
func TestReviewAnAnswerWhoseRequestNeverLeftIsNotSaved(t *testing.T) {
	for name, others := range map[string]int{"alone": 0, "in a batch": 5} {
		t.Run(name, func(t *testing.T) {
			r := newOutRig(t)
			const path = "facts/values/kestrel.md"
			e := fact("kestrel", kestrel)
			e.Tags = []string{"standing-old"}
			queue := func() {
				if _, err := r.o.queue("test-ns", "test", rowAnswer, path, e, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			queue()
			r.settle()
			r.clock.advance(2 * pendingCap)
			e.Tags = []string{"standing-new"}
			queue()
			if others > 0 {
				r.many(others, 50)
			}
			// Killed with the request still here: the rows are as they were then.
			var undo []string
			r.st.extra = func(w http.ResponseWriter, q *http.Request) bool {
				if !isWrite(q) || !strings.Contains(peek(q), path) {
					return false
				}
				r.st.extra = nil
				rows, err := r.db.HeldMemory("test-ns")
				if err != nil {
					t.Error(err)
				}
				for _, x := range rows {
					undo = append(undo, fmt.Sprintf(`UPDATE memory_outbox SET status = '%s', attempts = %d, next_at = %d, done_at = 0, reason = '' WHERE id = '%s'`, x.Status, x.Attempts, x.NextAt, x.ID))
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return true
			}
			for range 10 {
				if r.pass(); undo != nil {
					break
				}
				r.clock.advance(time.Minute)
			}
			for _, q := range undo {
				if _, err := r.db.DB().Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			r.restart(true)
			r.settle()
			var tags []string
			r.st.set(func() { tags = r.st.last[path].Tags })
			if !slices.Contains(tags, "standing-new") {
				t.Errorf("nothing is unsaved, and the store has %q", tags)
			}
		})
	}
}

// Documents wait for their batch locked. With the switch off and rows left,
// writes go straight to the store and must not wait for the whole batch.
func TestReviewADirectWriteIsNotHeldByABatch(t *testing.T) {
	r := newOutRig(t)
	r.many(60, 50)
	r.restart(false)
	r.m.remote.cfg.Timeout = 500 * time.Millisecond
	reading := make(chan struct{}, 1000)
	r.st.extra = func(w http.ResponseWriter, q *http.Request) bool {
		if q.Method == http.MethodGet {
			select {
			case reading <- struct{}{}:
			default:
			}
			time.Sleep(20 * time.Millisecond)
		}
		return false
	}
	done := make(chan struct{})
	go func() { defer close(done); r.pass() }()
	for range 4 {
		<-reading
	}
	start := time.Now()
	got, err := r.m.Save(context.Background(), fact("file000", "Note 000 has more to say."))
	took := time.Since(start)
	<-done
	if err != nil || took > 400*time.Millisecond {
		t.Errorf("the write took %v: %+v, %v", took, got, err)
	}
}

// Some documents the store chokes on do not keep the others for long.
func TestReviewSomeBadDocumentsDoNotHoldTheOthers(t *testing.T) {
	for _, bad := range []int{1, 10} {
		t.Run(fmt.Sprint(bad), func(t *testing.T) {
			r := newOutRig(t)
			r.st.refuse = func(c string) int {
				for i := range bad {
					if strings.Contains(c, fmt.Sprintf("Note %03d ", i*7)) {
						return http.StatusInternalServerError
					}
				}
				return 0
			}
			const n = 300
			r.many(n, 50)
			for hour := 1; hour <= 24; hour++ {
				r.run(60)
				var there int
				r.st.set(func() { there = len(r.st.files) })
				if there == n-bad {
					t.Logf("the others were saved within %d h", hour)
					if hour > 2 {
						t.Errorf("%d bad documents held %d others for %d h", bad, n-bad, hour)
					}
					return
				}
			}
			t.Errorf("after a day only %d of %d are saved", len(r.st.files), n-bad)
		})
	}
}

// A store that hangs is as much an outage as one that answers 500: nothing is
// given up, the operator is told once, and it is no flood when it is back.
func TestReviewAStoreThatHangsIsToldOfOnce(t *testing.T) {
	r := newOutRig(t)
	r.m.remote.cfg.Timeout = 20 * time.Millisecond
	told := 0
	r.o.notify = func(string, string) { told++ }
	hang := true
	r.st.extra = func(w http.ResponseWriter, q *http.Request) bool {
		if hang && isWrite(q) {
			time.Sleep(60 * time.Millisecond)
			return true
		}
		return false
	}
	r.many(100, 50)
	r.run(5 * 60)
	if told != 1 {
		t.Errorf("told %d times in 5 hours", told)
	}
	r.st.set(func() { hang = false })
	r.m.remote.cfg.Timeout = 5 * time.Second
	_, before := r.count()
	r.run(6 * 60)
	r.all(100)
	if _, writes := r.count(); writes-before > 100 {
		t.Errorf("%d writes when it was back", writes-before)
	}
}

// 500 after the store took the request: sent again, and nothing doubled.
func TestReviewAFaultAfterItWasStored(t *testing.T) {
	r := newOutRig(t)
	r.many(20, 50)
	r.save("file003", "Note 003 has more to say.")
	n := 0
	r.st.extra = func(w http.ResponseWriter, q *http.Request) bool {
		if n++; !isWrite(q) || n > 200 {
			return false
		}
		n = 1000
		r.st.files["facts/context/file001.md"] = fileText(1, 50)
		r.st.files["facts/context/file002.md"] = fileText(2, 50)
		w.WriteHeader(http.StatusInternalServerError)
		return true
	}
	r.settle()
	r.all(20)
	if r.stored("more to say") != 1 || strings.Count(r.st.doc("facts/context/file001.md"), "Note 001") != 1 {
		t.Error("lost or doubled")
	}
}
