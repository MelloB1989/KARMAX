package gmail

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/sources"
)

// logBus stands in for the durable bus: it fails the first fail publishes,
// and keeps one entry per event id, as event_log does.
type logBus struct {
	fail  int
	ids   []string
	byID  map[string]int
	tries int
}

func (b *logBus) publish(e sources.Event) error {
	b.tries++
	if b.fail > 0 {
		b.fail--
		return errors.New("bus down")
	}
	if b.byID == nil {
		b.byID = map[string]int{}
	}
	id := e.BusEvent("").ID
	if b.byID[id] == 0 {
		b.ids = append(b.ids, id)
	}
	b.byID[id]++
	return nil
}

// A publish that fails leaves the message unseen and the history id held, so
// the next tick tells it, once.
func TestAFailedPublishIsToldNextTickExactlyOnce(t *testing.T) {
	r := watching(Config{})
	r.arrive(mail("m1", t0.Add(-time.Minute)))
	b := &logBus{fail: 1}

	if _, err := r.w.Tick(context.Background(), acct, b.publish); err == nil {
		t.Fatal("a failed publish must fail the tick")
	}
	if st := r.store[acct]; st.HistoryID != "100" {
		t.Fatalf("history id moved past an unpublished message: %+v", st)
	}
	if told, _ := r.w.told(acct, "m1"); told {
		t.Fatal("a message whose publish failed was marked seen")
	}
	for i := 0; i < 2; i++ {
		if _, err := r.w.Tick(context.Background(), acct, b.publish); err != nil {
			t.Fatalf("tick: %v", err)
		}
	}
	if len(b.ids) != 1 || b.tries != 2 {
		t.Fatalf("delivered %v in %d tries, want one event after one retry", b.ids, b.tries)
	}
}

// A crash between publishing and marking seen (here: the mark fails) means
// the message is published again, under the same id, which the bus absorbs.
func TestACrashBetweenPublishAndMarkRepublishesUnderTheSameID(t *testing.T) {
	r := watching(Config{})
	kv := map[string]string{}
	crash := true
	r.w.seen = sources.Seen{Group: "gmail-test",
		Get: func(g, k string) (string, bool, error) { v, ok := kv[g+"/"+k]; return v, ok, nil },
		Set: func(g, k, v string, _ time.Duration) error {
			if crash {
				crash = false
				return errors.New("crashed")
			}
			kv[g+"/"+k] = v
			return nil
		}}
	r.arrive(mail("m1", t0.Add(-time.Minute)))
	b := &logBus{}

	if _, err := r.w.Tick(context.Background(), acct, b.publish); err == nil {
		t.Fatal("want the crashed tick to fail")
	}
	if _, err := r.w.Tick(context.Background(), acct, b.publish); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if b.tries != 2 || len(b.ids) != 1 || b.byID[b.ids[0]] != 2 {
		t.Fatalf("tries %d ids %v: want one id published twice", b.tries, b.byID)
	}
}
