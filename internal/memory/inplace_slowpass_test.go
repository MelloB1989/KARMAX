package memory

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// The store answers each read late (well inside its timeout) while a pass goes
// over queued documents. How long does the operator's forget take, and does it
// mind its caller's deadline?
func TestInPlaceForgettingDoesNotWaitForASlowPass(t *testing.T) {
	live(t)
	r := inPlaceRig(t)
	r.st.set(func() { r.st.refuse = refusing("ten from March") })
	r.inPlaceOfOld(newFact)
	for i := range 12 {
		r.save(fmt.Sprintf("subject%d", i), fmt.Sprintf("Crate number %d is in row %d.", i, i))
	}
	const late = 300 * time.Millisecond
	reads := make(chan struct{}, 100)
	r.st.set(func() {
		r.st.extra = func(w http.ResponseWriter, q *http.Request) bool {
			if q.Method == http.MethodGet && q.Context().Value(afterKey{}) == nil {
				select {
				case reads <- struct{}{}:
				default:
				}
				r.st.mu.Unlock()
				time.Sleep(late)
				r.st.mu.Lock()
			}
			return false
		}
	})
	done := make(chan time.Duration, 1)
	t0 := time.Now()
	go func() { r.pass(); done <- time.Since(t0) }()
	<-reads
	ctx, cancel := context.WithTimeout(own(), 1500*time.Millisecond)
	defer cancel()
	t1 := time.Now()
	ok, err := r.m.ForgetFact(WithEveryMemory(ctx), oldPath)
	took := time.Since(t1)
	t.Logf("forget %v %v took %v; the pass took %v with %v a read", ok, err, took, <-done, late)
	if took > 1700*time.Millisecond {
		t.Errorf("the forget waited for the whole pass, past its caller's deadline")
	}
	r.st.set(func() { r.st.extra = nil })
	r.runFor(12 * time.Hour)
	if r.holds(oldFact) {
		t.Errorf("forgotten and back")
	}
}
