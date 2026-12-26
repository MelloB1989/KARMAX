package memory

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// quickRig queues one write to a store that holds every write back, and runs
// the sender a minute at a time until the row is failing. It gives the row's
// id and the times the store was sent to.
func quickRig(t *testing.T) (r *outRig, id string, sends []time.Time) {
	r = newOutRig(t)
	r.st.set(func() { r.st.held = true })
	saved := r.save("harbour", "The harbour desk opens at ten.")
	id = saved.ID
	for range 60 {
		before := r.st.sent()
		r.pass()
		if r.st.sent() > before {
			sends = append(sends, r.clock.now())
		}
		if rowOf(t, r, id).Failing != 0 {
			return r, id, sends
		}
		r.clock.advance(time.Minute)
	}
	t.Fatalf("the row never failed: %+v", rowOf(t, r, id))
	return
}

// A slow store applied the write 42 seconds after it was looked at: the row is
// not failing for half an hour, and is not sent again.
func TestASlowStoreIsLookedAtAgainSoon(t *testing.T) {
	r, id, sends := quickRig(t)
	failedAt := r.clock.now()
	r.clock.advance(time.Minute)
	r.pass()
	r.clock.advance(42 * time.Second)
	r.st.set(func() { r.st.held = false })
	r.st.apply()
	posts := r.st.sent()
	for range 10 {
		r.clock.advance(time.Minute)
		r.pass()
	}
	x := rowOf(t, r, id)
	if x.Failing != 0 || x.Status != store.OutboxSaved {
		t.Errorf("10 minutes after it failed and 8 after it arrived the row is %s, failing since %v", x.Status, time.UnixMilli(x.Failing).Sub(failedAt))
	}
	if r.st.sent() != posts {
		t.Errorf("sent %d more times after it failed (sent at %v)", r.st.sent()-posts, sends)
	}
}

// A write that never arrives stays failing, and is not sent more often than
// before: never twice in 5 minutes.
func TestAWriteThatNeverArrivesStaysFailing(t *testing.T) {
	r, id, sends := quickRig(t)
	for range 3 * 60 {
		r.clock.advance(time.Minute)
		before := r.st.sent()
		r.pass()
		if r.st.sent() > before {
			sends = append(sends, r.clock.now())
		}
	}
	if x := rowOf(t, r, id); x.Failing == 0 {
		t.Errorf("a write that never arrived is not failing: %+v", x)
	}
	for i := 1; i < len(sends); i++ {
		if d := sends[i].Sub(sends[i-1]); d < tries(2) {
			t.Errorf("sent again %v after the last time: %v", d, sends)
		}
	}
	// As before: at the start, after the look, then tries(3) and tries(4) on.
	if len(sends) > 5 {
		t.Errorf("sent %d times in 3 hours: %v", len(sends), sends)
	}
}
