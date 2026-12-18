package gcal

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/sources"
)

// logBus stands in for the durable bus: it fails the first fail publishes,
// and keeps one entry per event id, as event_log does.
type logBus struct {
	fail  int
	tries int
	byID  map[string]int
}

// jsonStore keeps state as the daemon does, encoded, so a tick that fails
// before saving leaves nothing of its in-memory changes behind.
type jsonStore map[string]string

func (j jsonStore) Load(a string) (State, bool, error) {
	var st State
	v, ok := j[a]
	if !ok {
		return st, false, nil
	}
	return st, true, json.Unmarshal([]byte(v), &st)
}

func (j jsonStore) Save(a string, st State) error {
	b, err := json.Marshal(st)
	j[a] = string(b)
	return err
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
	b.byID[e.BusEvent("").ID]++
	return nil
}

func freshEvent() Event {
	e := ev("new", t0.Add(48*time.Hour), 30)
	e.Created, e.Updated = t0.Add(2*time.Minute), t0.Add(2*time.Minute)
	return e
}

// A publish that fails leaves the event unseen and the sync token unsaved, so
// the next tick tells it, once.
func TestAFailedPublishIsToldNextTickExactlyOnce(t *testing.T) {
	r := newRig()
	js := jsonStore{}
	r.tr.store = js
	r.tick(t, Page{Complete: true, SyncToken: "s1"})
	r.now = t0.Add(5 * time.Minute)
	r.api.pages = []Page{{Complete: true, SyncToken: "s2", Events: []Event{freshEvent()}}}

	b := &logBus{fail: 1}
	if _, err := r.tr.Tick(context.Background(), acct, b.publish); err == nil {
		t.Fatal("a failed publish must fail the tick")
	}
	if st, _, _ := js.Load(acct); st.SyncToken != "s1" {
		t.Fatalf("sync token moved past an unpublished event: %q", st.SyncToken)
	}
	for i := 0; i < 2; i++ {
		if _, err := r.tr.Tick(context.Background(), acct, b.publish); err != nil {
			t.Fatalf("tick: %v", err)
		}
	}
	if len(b.byID) != 1 || b.tries != 2 {
		t.Fatalf("delivered %v in %d tries, want one event after one retry", b.byID, b.tries)
	}
}

// A crash between publishing and marking seen republishes under the same id,
// which the bus absorbs; a later change to the event is a new id.
func TestACrashBetweenPublishAndMarkRepublishesUnderTheSameID(t *testing.T) {
	r := newRig()
	js := jsonStore{}
	r.tr.store = js
	r.tick(t, Page{Complete: true, SyncToken: "s1"})
	r.now = t0.Add(5 * time.Minute)
	r.api.pages = []Page{{Complete: true, SyncToken: "s2", Events: []Event{freshEvent()}}}

	inner := r.tr.seen
	crash := true
	r.tr.seen.Set = func(g, k, v string, ttl time.Duration) error {
		if crash {
			crash = false
			return errors.New("crashed")
		}
		return inner.Set(g, k, v, ttl)
	}
	b := &logBus{}
	if _, err := r.tr.Tick(context.Background(), acct, b.publish); err == nil {
		t.Fatal("want the crashed tick to fail")
	}
	if _, err := r.tr.Tick(context.Background(), acct, b.publish); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if b.tries != 2 || len(b.byID) != 1 {
		t.Fatalf("tries %d ids %v: want one id published twice", b.tries, b.byID)
	}

	r.now = t0.Add(10 * time.Minute)
	moved := freshEvent()
	moved.Start, moved.End = moved.Start.Add(time.Hour), moved.End.Add(time.Hour)
	moved.Updated = t0.Add(9 * time.Minute)
	r.api.pages = []Page{{Complete: true, SyncToken: "s3", Events: []Event{moved}}}
	if _, err := r.tr.Tick(context.Background(), acct, b.publish); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(b.byID) != 2 {
		t.Fatalf("a change to the event must be a new id: %v", b.byID)
	}
}
