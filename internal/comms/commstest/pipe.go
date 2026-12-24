package commstest

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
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
	fail    *atomic.Bool
	appends *appendCount
}

// appendCount counts what was handed to the journal, by event id: the bus
// keeps one row per id, so only this shows an event published twice.
type appendCount struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *appendCount) add(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n[id]++
}

func (c *appendCount) get(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n[id]
}

func (j failingJournal) AppendLogEvent(e store.LogEvent) (int64, error) {
	if j.fail.Load() {
		return 0, errFailed
	}
	j.appends.add(e.ID)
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
	appends     appendCount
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
	r := &rig{t: t, path: filepath.Join(t.TempDir(), "karmax.db"), kv: map[string]string{},
		appends: appendCount{n: map[string]int{}}}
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
	r.bus = bus.NewLog(failingJournal{Journal: st, fail: &r.failPublish, appends: &r.appends}, store.DefaultWorkspace, zap.NewNop())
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

// SourcePoller is a polling source's harness that runs the source's own
// poll over one item, with the seen list given and publish as its way out,
// so the suite checks the source's code, not a copy of it.
type SourcePoller interface {
	Poll(t *testing.T, seen sources.Seen, it Item, publish func(sources.Event) error) error
}

// poll is one run of the source's own poll over the item. It returns how
// many times the source called publish.
func (r *rig) poll(t *testing.T, p SourcePoller, it Item) (int, error) {
	calls := 0
	err := p.Poll(t, r.seen(), it, func(e sources.Event) error {
		calls++
		return r.bus.Publish(e.BusEvent("agent"))
	})
	return calls, err
}

func poller(t *testing.T, h Harness) SourcePoller {
	t.Helper()
	p, ok := h.(SourcePoller)
	if !ok {
		t.Fatal("declared supported, but the harness cannot run the source's own poll (SourcePoller)")
	}
	return p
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

// The same item twice, and again after a restart: one event, the same bus id,
// handed to the bus once. A message published before the durable switch was
// turned on is not published again when it is redelivered after.
func checkRedelivery(t *testing.T, h Harness) {
	c, _ := pipes(t, h)
	r := newRig(t)
	if c != nil {
		t.Setenv("KARMAX_COMMS_DURABLE_ACK", "0")
		r.startChat()
		before := plain
		before.ID = "before-switch"
		old := chatMessage(t, c, before)
		if err := r.push(old); err != nil {
			t.Fatal(err)
		}
		t.Setenv("KARMAX_COMMS_DURABLE_ACK", "1")
		r.restartChat()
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
		if err := r.push(old); err != nil {
			t.Fatalf("redelivery of a message from before the switch: %v", err)
		}
		id := comms.InboundEventID("suite", m.ID)
		if n := r.count(comms.EventCommsMessage, id); n != 1 {
			t.Fatalf("%d events with id %s, want 1", n, id)
		}
		if n := r.appends.get(id); n != 1 {
			t.Errorf("a redelivery was published again (%d times), though the bus kept one", n)
		}
		if n := r.appends.get(comms.InboundEventID("suite", old.ID)); n != 1 {
			t.Errorf("a message from before the switch was published %d times, want once", n)
		}
		return
	}
	t.Setenv("KARMAX_COMMS_DURABLE_ACK", "1")
	p := poller(t, h)
	// A group's and a public channel's talk too: a source may publish it by another route (in a
	// batch, say), which must mark it seen as well.
	group := plain
	group.ID, group.Chat, group.Audience = "r1-group", "chat-2", comms.AudienceGroup
	public := plain
	public.ID, public.Chat, public.Audience = "r1-public", "chat-3", comms.AudiencePublic
	for _, it := range []Item{plain, group, public} {
		total := 0
		for i := 0; i < 2; i++ {
			n, err := r.poll(t, p, it)
			if err != nil {
				t.Fatal(err)
			}
			total += n
		}
		r.restartSource()
		n, err := r.poll(t, p, it)
		if err != nil {
			t.Fatal(err)
		}
		if total+n != 1 {
			t.Errorf("%s: the item was published %d times over three polls, want once", it.Audience, total+n)
		}
	}
	if evs := r.events(bus.EventWebhookFired); len(evs) != 3 {
		t.Fatalf("%d events %+v, want three", len(evs), evs)
	}
}

// The store fails, the publish fails, or a crash falls between them: not
// acknowledged, nothing published before it is stored, and handled once on
// redelivery.
func checkDurableAck(t *testing.T, h Harness) {
	t.Setenv("KARMAX_COMMS_DURABLE_ACK", "1")
	c, _ := pipes(t, h)
	r := newRig(t)
	item := func(id string) Item { it := plain; it.ID = id; return it }
	if c != nil {
		r.startChat()
		// The message cannot be stored, though the rest of the database
		// works: nothing may be published before it is stored.
		m0 := chatMessage(t, c, item("save-fails"))
		if _, err := r.st.DB().Exec(`CREATE TRIGGER suite_save_fails BEFORE INSERT ON channel_messages
			BEGIN SELECT RAISE(FAIL, 'suite: the message store is failing'); END`); err != nil {
			t.Fatal(err)
		}
		if err := r.push(m0); err == nil {
			t.Error("message not stored: acknowledged anyway")
		}
		if n := r.appends.get(comms.InboundEventID("suite", m0.ID)); n != 0 {
			t.Error("message not stored: published anyway")
		}
		if _, err := r.st.DB().Exec(`DROP TRIGGER suite_save_fails`); err != nil {
			t.Fatal(err)
		}
		if err := r.push(m0); err != nil {
			t.Fatalf("message not stored, redelivered: %v", err)
		}
		// The store is lost.
		m := chatMessage(t, c, item("store-fails"))
		_ = r.st.Close()
		if err := r.push(m); err == nil {
			t.Error("store failed: acknowledged anyway")
		}
		if n := r.appends.get(comms.InboundEventID("suite", m.ID)); n != 0 {
			t.Error("store failed: published anyway")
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
		for _, m := range []comms.Message{m0, m, m2, m3} {
			if n := r.count(comms.EventCommsMessage, comms.InboundEventID("suite", m.ID)); n != 1 {
				t.Errorf("message %s: %d events, want 1", m.ID, n)
			}
		}
		checkAcknowledgement(t, h)
		return
	}
	p := poller(t, h)
	// The publish fails: not marked seen, published by the next poll.
	r.failPublish.Store(true)
	if _, err := r.poll(t, p, item("publish-fails")); err == nil {
		t.Error("publish failed: the poll said nothing")
	}
	r.failPublish.Store(false)
	if n, err := r.poll(t, p, item("publish-fails")); err != nil || n != 1 {
		t.Errorf("publish failed, next poll: published %d times (%v), want once", n, err)
	}
	// Published, then the seen mark fails: the next poll publishes it again
	// under the same id, and the bus keeps one.
	r.failSet.Store(true)
	_, _ = r.poll(t, p, item("crash-between"))
	r.restartSource()
	if _, err := r.poll(t, p, item("crash-between")); err != nil {
		t.Fatal(err)
	}
	if evs := r.events(bus.EventWebhookFired); len(evs) != 2 {
		t.Errorf("%d events for two items, want 2: %+v", len(evs), evs)
	}
}

// AckProbe is a chat harness that posts an item to the adapter's own
// entry point (webhook, socket) while handle answers for the manager: it
// calls Done, or never does. accepted is whether the provider was told the
// item was taken.
type AckProbe interface {
	Post(t *testing.T, it Item, handle func(comms.Message)) (accepted bool)
}

// The adapter tells the provider an item was taken only once the manager
// says it is stored and published: not when handling failed, and not when
// it never answered.
func checkAcknowledgement(t *testing.T, h Harness) {
	p, ok := h.(AckProbe)
	if !ok {
		t.Fatal("declared supported, but the harness cannot post to the adapter (AckProbe)")
	}
	it := plain
	it.ID = "ack-1"
	if !p.Post(t, it, func(m comms.Message) { m.Done(nil) }) {
		t.Error("handled: not acknowledged")
	}
	it.ID = "ack-2"
	if p.Post(t, it, func(m comms.Message) { m.Done(errFailed) }) {
		t.Error("handling failed: acknowledged anyway")
	}
	it.ID = "ack-3"
	if p.Post(t, it, func(comms.Message) {}) {
		t.Error("never handled: acknowledged anyway")
	}
}

// Order holds within a conversation, and two conversations interleave
// without one holding up the other.
func checkOrdering(t *testing.T, h Harness) {
	c, _ := pipes(t, h)
	r := newRig(t)
	its := []Item{
		{Account: "acct-a", Chat: "chat-a", ID: "o1", Sender: "p1", Text: "one", Audience: comms.AudienceDM},
		{Account: "acct-a", Chat: "chat-b", ID: "o2", Sender: "p2", Text: "two", Audience: comms.AudienceDM},
		{Account: "acct-a", Chat: "chat-a", ID: "o3", Sender: "p1", Text: "three", Audience: comms.AudienceDM},
		{Account: "acct-a", Chat: "chat-b", ID: "o4", Sender: "p2", Text: "four", Audience: comms.AudienceDM},
	}
	var got, want []string
	if c != nil {
		r.startChat()
		for _, it := range its {
			m := chatMessage(t, c, it)
			want = append(want, m.Content)
			if err := r.push(m); err != nil {
				t.Fatal(err)
			}
		}
		for _, e := range r.events(comms.EventCommsMessage) {
			got = append(got, fmt.Sprint(e.Payload["content"]))
		}
	} else {
		t.Setenv("KARMAX_COMMS_DURABLE_ACK", "1")
		p := poller(t, h)
		for _, it := range its {
			want = append(want, it.Text)
			if _, err := r.poll(t, p, it); err != nil {
				t.Fatal(err)
			}
		}
		for _, e := range r.events(bus.EventWebhookFired) {
			got = append(got, fmt.Sprint(e.Payload["summary"]))
		}
	}
	if len(got) != len(want) {
		t.Fatalf("events %q, want %q", got, want)
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Fatalf("events %q, want them in the order %q", got, want)
		}
	}
}

// KARMAX's own message starts no turn.
func checkNoSelfTurn(t *testing.T, h Harness) {
	c, _ := pipes(t, h)
	own := plain
	own.ID, own.FromUs, own.Sender = "own-1", true, "us"
	r := newRig(t)
	if c != nil {
		m, ok := c.Message(t, own)
		if !ok {
			return // the adapter drops it
		}
		r.startChat()
		if err := r.push(m); err != nil {
			t.Fatal(err)
		}
		if evs := r.events(comms.EventCommsMessage); len(evs) != 0 {
			t.Fatalf("KARMAX's own message was published: %+v", evs)
		}
		return
	}
	n, err := r.poll(t, poller(t, h), own)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("KARMAX's own item was published %d times", n)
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
