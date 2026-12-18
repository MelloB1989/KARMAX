package slack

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
	tries int
	byID  map[string]int
	types map[string]int
}

func (b *logBus) publish(e sources.Event) error {
	b.tries++
	if b.fail > 0 {
		b.fail--
		return errors.New("bus down")
	}
	if b.byID == nil {
		b.byID, b.types = map[string]int{}, map[string]int{}
	}
	id := e.BusEvent("").ID
	if b.byID[id] == 0 {
		b.types[e.Type]++
	}
	b.byID[id]++
	return nil
}

// crashKV fails the first write to the seen group: a crash after a publish,
// before the message was marked seen.
type crashKV struct {
	*memKV
	crashed bool
}

func (k *crashKV) KVSet(group, key, value string, ttl time.Duration) error {
	if group == seenGroup && !k.crashed {
		k.crashed = true
		return errors.New("crashed")
	}
	return k.memKV.KVSet(group, key, value, ttl)
}

func tickUntilQuiet(t *testing.T, s *Source, ws []Workspace) {
	t.Helper()
	for i := 0; i < 4; i++ {
		_, _ = s.Tick(context.Background(), ws)
	}
}

// A publish that fails leaves the message unseen and the cursor where it was,
// so a later tick tells it; nothing is lost and nothing is told twice.
func TestAFailedPublishIsToldNextTickExactlyOnce(t *testing.T) {
	f := newFakeSlack(t)
	northwind(f)
	b := &logBus{fail: 1}
	s := New(Config{}, newKV(), b.publish)
	s.API, s.Now = f.srv.URL, func() time.Time { return clock }
	ws := []Workspace{{UserToken: "xoxp-northwind", BotToken: "xoxb-northwind"}}

	tickUntilQuiet(t, s, ws)
	if len(b.byID) != 3 || b.types["message.dm"] != 1 || b.types["message.mention"] != 1 || b.types["message.channel"] != 1 {
		t.Fatalf("delivered %v (%v), want the dm, the mention and the chatter, once each", b.types, b.byID)
	}
	for id, n := range b.byID {
		if n != 1 {
			t.Errorf("event %s published %d times after a retry", id, n)
		}
	}
}

// A crash between publishing and marking seen republishes under the same id,
// which the bus absorbs.
func TestACrashBetweenPublishAndMarkRepublishesUnderTheSameID(t *testing.T) {
	f := newFakeSlack(t)
	northwind(f)
	b := &logBus{}
	s := New(Config{}, &crashKV{memKV: newKV()}, b.publish)
	s.API, s.Now = f.srv.URL, func() time.Time { return clock }
	ws := []Workspace{{UserToken: "xoxp-northwind", BotToken: "xoxb-northwind"}}

	tickUntilQuiet(t, s, ws)
	if len(b.byID) != 3 {
		t.Fatalf("delivered %v, want three distinct events", b.types)
	}
	if b.tries != 4 {
		t.Fatalf("%d publishes, want 4: one republished after the crash", b.tries)
	}
}
