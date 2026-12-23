package commstest

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// ChatPipe is a chat adapter's harness that hands the suite the message the
// adapter puts in its inbox, so the suite runs it through comms.Manager over
// a real store. ok is false when the adapter drops the item.
type ChatPipe interface {
	Harness
	Message(t *testing.T, it Item) (msg comms.Message, ok bool)
}

// SourcePipe is a polling source's harness that hands the suite the event the
// source makes of an item, so the suite runs it through the source's seen
// list and the bus. ok is false when the source makes no event of it.
type SourcePipe interface {
	Harness
	Event(t *testing.T, it Item) (e sources.Event, ok bool)
}

// InboxProbe is a harness whose adapter has an inbox the suite can fill.
// Fill fills it and returns a function that empties it again. Offer hands
// the adapter one item and reports whether the provider was told it was
// accepted; refused means the provider keeps it and delivers it again.
type InboxProbe interface {
	Fill(t *testing.T) (drain func())
	Offer(t *testing.T, it Item) (accepted bool, in comms.Message)
}

// errFailed is the failure the suite injects.
var errFailed = errors.New("commstest: injected failure")

// failingJournal is the store's journal with a switch that makes every
// append fail, as a full disk or a lost database would.
type failingJournal struct {
	bus.Journal
	fail *atomic.Bool
}

func (j failingJournal) AppendLogEvent(e store.LogEvent) (int64, error) {
	if j.fail.Load() {
		return 0, errFailed
	}
	return j.Journal.AppendLogEvent(e)
}

// rig is a store, a bus and, for a chat channel, a manager, that can be
// failed and restarted over the same database file.
type rig struct {
	t           *testing.T
	path        string
	st          *store.Store
	bus         *bus.Log
	failPublish atomic.Bool
	// chat
	ch     *Channel
	cancel context.CancelFunc
	// source
	kvMu    sync.Mutex
	kv      map[string]string
	failSet atomic.Bool
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, path: filepath.Join(t.TempDir(), "karmax.db"), kv: map[string]string{}}
	r.open()
	t.Cleanup(r.close)
	return r
}

func (r *rig) open() {
	st, err := store.New(r.path, zap.NewNop())
	if err != nil {
		r.t.Fatal(err)
	}
	r.st = st
	r.bus = bus.NewLog(failingJournal{Journal: st, fail: &r.failPublish}, store.DefaultWorkspace, zap.NewNop())
}

func (r *rig) close() {
	if r.cancel != nil {
		r.cancel()
		r.cancel = nil
	}
	if r.st != nil {
		_ = r.st.Close()
		r.st = nil
	}
}

// startChat runs a manager with one channel over the rig's store.
func (r *rig) startChat() {
	mgr := comms.NewManager(r.bus, r.st, zap.NewNop())
	r.ch = New("suite", "suite")
	if err := mgr.Register(r.ch, "agent"); err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	if err := mgr.StartAll(ctx); err != nil {
		r.t.Fatal(err)
	}
}

// restartChat is a process restart: the manager and the store go, the
// database file stays.
func (r *rig) restartChat() {
	r.close()
	r.failPublish.Store(false)
	r.open()
	r.startChat()
}

// push hands the manager a message and waits for its answer: nil when it is
// handled, an error when the provider must deliver it again.
func (r *rig) push(m comms.Message) error {
	r.t.Helper()
	ack := make(chan error, 1)
	m.Done = func(err error) { ack <- err }
	r.ch.Deliver(m)
	select {
	case err := <-ack:
		return err
	case <-time.After(30 * time.Second): // generous: a loaded machine is slow, not wrong
		r.t.Fatalf("message %s was never answered", m.ID)
		return nil
	}
}

// events is every event of kind published so far, oldest first.
func (r *rig) events(kind bus.EventKind) []store.LogEvent {
	r.t.Helper()
	st, err := store.New(r.path, zap.NewNop())
	if err != nil {
		r.t.Fatal(err)
	}
	defer st.Close()
	evs, err := st.RecentLogEvents(store.DefaultWorkspace, string(kind), 1000)
	if err != nil {
		r.t.Fatal(err)
	}
	sort.Slice(evs, func(i, j int) bool { return evs[i].Seq < evs[j].Seq })
	return evs
}

func (r *rig) count(kind bus.EventKind, id string) int {
	n := 0
	for _, e := range r.events(kind) {
		if e.ID == id {
			n++
		}
	}
	return n
}

// seen is the source's seen list over the rig's key-value store.
func (r *rig) seen() sources.Seen {
	return sources.Seen{Group: "commstest", Get: func(g, k string) (string, bool, error) {
		r.kvMu.Lock()
		defer r.kvMu.Unlock()
		v, ok := r.kv[g+"/"+k]
		return v, ok, nil
	}, Set: func(g, k, v string, _ time.Duration) error {
		if r.failSet.Load() {
			return errFailed
		}
		r.kvMu.Lock()
		defer r.kvMu.Unlock()
		r.kv[g+"/"+k] = v
		return nil
	}}
}

// offer is one poll finding the event: published unless already seen.
func (r *rig) offer(e sources.Event) error {
	_, err := r.seen().Offer(e.Key, func() error { return r.bus.Publish(e.BusEvent("agent")) })
	return err
}

func (r *rig) restartSource() {
	r.close()
	r.failPublish.Store(false)
	r.failSet.Store(false)
	r.open()
}

func chatMessage(t *testing.T, p ChatPipe, it Item) comms.Message {
	t.Helper()
	m, ok := p.Message(t, it)
	if !ok {
		t.Fatalf("item %+v was dropped", it)
	}
	return m
}

func sourceEvent(t *testing.T, p SourcePipe, it Item) sources.Event {
	t.Helper()
	e, ok := p.Event(t, it)
	if !ok {
		t.Fatalf("item %+v made no event", it)
	}
	return e
}

func pipes(t *testing.T, h Harness) (ChatPipe, SourcePipe) {
	t.Helper()
	c, _ := h.(ChatPipe)
	s, _ := h.(SourcePipe)
	if c == nil && s == nil {
		t.Fatal("declared supported, but the harness runs no item to the bus (ChatPipe or SourcePipe)")
	}
	return c, s
}

var plain = Item{Account: "acct-a", Chat: "chat-1", ID: "r1", Sender: "p1", Text: "hello", Audience: comms.AudienceDM}

// The same item twice, and again after a restart: one event, the same bus id.
func checkRedelivery(t *testing.T, h Harness) {
	t.Setenv("KARMAX_COMMS_DURABLE_ACK", "1")
	c, s := pipes(t, h)
	r := newRig(t)
	if c != nil {
		r.startChat()
		m := chatMessage(t, c, plain)
		for i := 0; i < 2; i++ {
			if err := r.push(m); err != nil {
				t.Fatalf("delivery %d: %v", i+1, err)
			}
		}
		r.restartChat()
		if err := r.push(chatMessage(t, c, plain)); err != nil {
			t.Fatalf("delivery after a restart: %v", err)
		}
		if evs := r.events(comms.EventCommsMessage); len(evs) != 1 || evs[0].ID != comms.InboundEventID("suite", m.ID) {
			t.Fatalf("%d events %+v, want one with id %s", len(evs), evs, comms.InboundEventID("suite", m.ID))
		}
		return
	}
	e := sourceEvent(t, s, plain)
	for i := 0; i < 2; i++ {
		if err := r.offer(e); err != nil {
			t.Fatal(err)
		}
	}
	r.restartSource()
	if err := r.offer(sourceEvent(t, s, plain)); err != nil {
		t.Fatal(err)
	}
	if evs := r.events(bus.EventWebhookFired); len(evs) != 1 || evs[0].ID != sources.EventID(e) {
		t.Fatalf("%d events %+v, want one with id %s", len(evs), evs, sources.EventID(e))
	}
}

// The store fails, the publish fails, or a crash falls between them: not
// acknowledged, and handled once on redelivery.
func checkDurableAck(t *testing.T, h Harness) {
	t.Setenv("KARMAX_COMMS_DURABLE_ACK", "1")
	c, s := pipes(t, h)
	r := newRig(t)
	item := func(id string) Item { it := plain; it.ID = id; return it }
	if c != nil {
		r.startChat()
		// The store is lost.
		m := chatMessage(t, c, item("store-fails"))
		_ = r.st.Close()
		if err := r.push(m); err == nil {
			t.Error("store failed: acknowledged anyway")
		}
		r.restartChat()
		if err := r.push(m); err != nil {
			t.Fatalf("store failed, redelivered: %v", err)
		}
		// The publish fails, the process lives on.
		m2 := chatMessage(t, c, item("publish-fails"))
		r.failPublish.Store(true)
		if err := r.push(m2); err == nil {
			t.Error("publish failed: acknowledged anyway")
		}
		r.failPublish.Store(false)
		if err := r.push(m2); err != nil {
			t.Fatalf("publish failed, redelivered: %v", err)
		}
		// Stored, then the process dies before publishing.
		m3 := chatMessage(t, c, item("crash-between"))
		r.failPublish.Store(true)
		if err := r.push(m3); err == nil {
			t.Error("crash between store and publish: acknowledged anyway")
		}
		r.restartChat()
		if err := r.push(m3); err != nil {
			t.Fatalf("crash between, redelivered: %v", err)
		}
		for _, m := range []comms.Message{m, m2, m3} {
			if n := r.count(comms.EventCommsMessage, comms.InboundEventID("suite", m.ID)); n != 1 {
				t.Errorf("message %s: %d events, want 1", m.ID, n)
			}
		}
		return
	}
	// The publish fails: not marked seen, published by the next poll.
	e := sourceEvent(t, s, item("publish-fails"))
	r.failPublish.Store(true)
	if err := r.offer(e); err == nil {
		t.Error("publish failed: marked seen anyway")
	}
	r.failPublish.Store(false)
	if err := r.offer(e); err != nil {
		t.Fatal(err)
	}
	// Published, then the process dies before marking it seen.
	e2 := sourceEvent(t, s, item("crash-between"))
	r.failSet.Store(true)
	_ = r.offer(e2)
	r.restartSource()
	if err := r.offer(e2); err != nil {
		t.Fatal(err)
	}
	for _, e := range []sources.Event{e, e2} {
		if n := r.count(bus.EventWebhookFired, sources.EventID(e)); n != 1 {
			t.Errorf("item %s: %d events, want 1", e.Key, n)
		}
	}
}

// Order holds within a conversation, and two conversations interleave
// without one holding up the other.
func checkOrdering(t *testing.T, h Harness) {
	c, s := pipes(t, h)
	r := newRig(t)
	var want []string
	its := []Item{
		{Account: "acct-a", Chat: "chat-a", ID: "o1", Sender: "p1", Text: "one", Audience: comms.AudienceDM},
		{Account: "acct-a", Chat: "chat-b", ID: "o2", Sender: "p2", Text: "two", Audience: comms.AudienceDM},
		{Account: "acct-a", Chat: "chat-a", ID: "o3", Sender: "p1", Text: "three", Audience: comms.AudienceDM},
		{Account: "acct-a", Chat: "chat-b", ID: "o4", Sender: "p2", Text: "four", Audience: comms.AudienceDM},
	}
	kind := comms.EventCommsMessage
	if c != nil {
		r.startChat()
		for _, it := range its {
			m := chatMessage(t, c, it)
			want = append(want, comms.InboundEventID("suite", m.ID))
			if err := r.push(m); err != nil {
				t.Fatal(err)
			}
		}
	} else {
		kind = bus.EventWebhookFired
		t.Setenv("KARMAX_COMMS_DURABLE_ACK", "1")
		for _, it := range its {
			e := sourceEvent(t, s, it)
			want = append(want, sources.EventID(e))
			if err := r.offer(e); err != nil {
				t.Fatal(err)
			}
		}
	}
	var got []string
	for _, e := range r.events(kind) {
		got = append(got, e.ID)
	}
	if len(got) != len(want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events %v, want %v", got, want)
		}
	}
}

// KARMAX's own message starts no turn.
func checkNoSelfTurn(t *testing.T, h Harness) {
	c, s := pipes(t, h)
	own := plain
	own.ID, own.FromUs, own.Sender = "own-1", true, "us"
	if c != nil {
		m, ok := c.Message(t, own)
		if !ok {
			return // the adapter drops it
		}
		r := newRig(t)
		r.startChat()
		if err := r.push(m); err != nil {
			t.Fatal(err)
		}
		if evs := r.events(comms.EventCommsMessage); len(evs) != 0 {
			t.Fatalf("KARMAX's own message was published: %+v", evs)
		}
		return
	}
	if e, ok := s.Event(t, own); ok {
		t.Fatalf("KARMAX's own item made an event: %+v", e)
	}
}

// A full inbox refuses, so the provider delivers again, and drops nothing.
func checkFullInbox(t *testing.T, h Harness) {
	t.Setenv("KARMAX_COMMS_DURABLE_ACK", "1")
	p, ok := h.(InboxProbe)
	if !ok {
		t.Fatal("declared supported, but the harness cannot fill the inbox (InboxProbe)")
	}
	drain := p.Fill(t)
	it := plain
	it.ID = "overflow"
	if accepted, _ := p.Offer(t, it); accepted {
		t.Fatal("a full inbox accepted an item it had no room for")
	}
	drain()
	accepted, m := p.Offer(t, it)
	if !accepted || m.Content == "" {
		t.Fatalf("after draining: accepted %v, message %+v", accepted, m)
	}
}
