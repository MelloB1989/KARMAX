package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

func init() {
	queueLook, queueQuick, queueHeld, queueProof, queueGrace = 10*time.Millisecond, 200*time.Millisecond, 10*time.Second, 300*time.Millisecond, 300*time.Millisecond
	queueSettle, queueFiles, queueAway, queueStands, queueOuts = 10*time.Millisecond, 4*time.Second, 2*time.Second, 2*time.Second, 10*time.Millisecond
}

// queueDesk is a desk with an input box: Say puts what it is given into the transcript.
type queueDesk struct {
	*chatFake
	mu       sync.Mutex
	box      string           // why it takes nothing now, "" when it does
	in       []string         // what went in, in order
	typing   int              // how many type at this moment
	twice    bool             // two did at once
	dies     string           // where the next Say is cut off, as when fleetd is killed: "before" or "after" its Enter
	typed    desk.Typed       // Typed's answer
	watched  bool             // somebody is at the terminal
	part     bool             // the box shows only its end
	mayOut   func()           // right before the first key of TakeOut
	takenOut []string         // by TakeOut
	stuck    bool             // the text stands in the box: Enter does nothing
	died     chan struct{}    // closed when Say was cut off
	hold     context.Context  // a Say that was cut off returns when it ends
	mayAt    func(who string) // right before the paste
	goes     func()           // when Say may paste, and has not yet
	unsure   string           // the next Enter's outcome is not known: "lost", or it "went" all the same

	answering sync.Mutex
}

func (d *queueDesk) Taking(context.Context, string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.box, nil
}

func (d *queueDesk) Typed(context.Context, string, string) (desk.Typed, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.typed, nil
}

// Enter sends what is stuck, unless somebody at the terminal did.
func (d *queueDesk) Enter(ctx context.Context, name, text string, may func() error) error {
	d.mu.Lock()
	mayAt := d.mayAt
	d.mu.Unlock()
	if mayAt != nil {
		mayAt(text)
	}
	if err := may(); err != nil {
		return err
	}
	d.mu.Lock()
	stands, stuck := d.typed == desk.TypedStands, d.stuck
	d.mu.Unlock()
	if !stands || stuck {
		return desk.ErrDoubt
	}
	return d.Say(ctx, name, text, func() error { return nil })
}

func (d *queueDesk) CanTakeOut(context.Context, string, string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case d.typed != desk.TypedStands:
		return fmt.Errorf("%w: it is not there", desk.ErrNotTaking)
	case d.part:
		return desk.ErrPartShown
	case d.watched:
		return desk.ErrWatched
	}
	return nil
}

// TakeOut empties the box, unless it is refused.
func (d *queueDesk) TakeOut(ctx context.Context, name, text string, may func() error) error {
	if err := d.CanTakeOut(ctx, name, text); err != nil {
		return err
	}
	d.mu.Lock()
	mayOut := d.mayOut
	d.mu.Unlock()
	if mayOut != nil {
		mayOut()
	}
	if err := may(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.typed, d.stuck, d.box = desk.TypedNot, false, ""
	d.takenOut = append(d.takenOut, text)
	return nil
}

func (d *queueDesk) blocks(why string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.box = why
}

func (d *queueDesk) got() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.in)
}

func (d *queueDesk) Say(ctx context.Context, name, text string, may func() error) (err error) {
	d.mu.Lock()
	d.typing++
	d.twice = d.twice || d.typing > 1
	mayAt := d.mayAt
	d.mu.Unlock()
	defer func() { d.mu.Lock(); d.typing--; d.mu.Unlock() }()
	if mayAt != nil {
		mayAt(text)
	}
	if err := may(); err != nil {
		return err
	}
	d.mu.Lock()
	goes := d.goes
	d.mu.Unlock()
	if goes != nil {
		goes()
	}
	time.Sleep(time.Millisecond)
	d.mu.Lock()
	dies, unsure := d.dies, d.unsure
	d.dies, d.unsure = "", ""
	d.mu.Unlock()
	if unsure == "lost" {
		return fmt.Errorf("%w (made up)", desk.ErrUnsure)
	}
	if unsure == "went" {
		defer func() { err = fmt.Errorf("%w (made up)", desk.ErrUnsure) }()
	}
	if dies != "before" {
		d.mu.Lock()
		if d.stuck {
			d.typed = desk.TypedStands
			d.mu.Unlock()
			return fmt.Errorf("%w: the text stands in its input box, not sent", desk.ErrNotTaking)
		}
		d.typed = desk.TypedNot
		d.in = append(d.in, text)
		n := len(d.in)
		d.mu.Unlock()
		d.chatFake.mu.Lock()
		if d.sent == nil {
			d.sent = map[string]bool{}
		}
		d.sent[text] = true
		d.chatFake.mu.Unlock()
		line, _ := json.Marshal(map[string]any{"type": "user", "uuid": fmt.Sprintf("u%d", n), "timestamp": time.Now().UTC(), "message": map[string]any{"content": text}})
		d.write("claude-"+strings.TrimPrefix(name, "chat-"), string(line)+"\n")
	}
	if dies != "" {
		close(d.died)
		<-d.hold.Done()
		return errors.New("killed")
	}
	return nil
}

// queueRig is a chatRig whose messages wait in a queue; five writers, w1 to w5, may write to chat-mate.
type queueRig struct {
	*chatRig
	desk *queueDesk
	db   *ledger.DB
	path string
	q    *ChatQueue
	stop func()
	dev  *flakyDevices
	att  *attachRig  // nil: nothing can be attached
	at   WhoIs       // nil: chatRig's who
	mem  *DeskMemory // nil: the sessions have no memory
}

// whoNow is tailscaled, with somebody else, or nobody, at ip.
type whoNow struct {
	fakeWho
	ip  string
	now atomic.Pointer[tailnet.Who]
}

func (w *whoNow) set(now *tailnet.Who) { w.now.Store(now) }

func (w *whoNow) WhoIs(ctx context.Context, addr string) (tailnet.Who, error) {
	if now := w.now.Load(); now != nil && strings.HasPrefix(addr, w.ip+":") {
		if now.Login == "" {
			return *now, tailnet.ErrNotPeer
		}
		return *now, nil
	}
	return w.fakeWho.WhoIs(ctx, addr)
}

// flakyDevices is an access list that cannot be read at times.
type flakyDevices struct {
	Devices
	fails atomic.Bool
}

func (d *flakyDevices) ResolveDevice(w tailnet.Who, now time.Time) (fleetapi.Device, error) {
	if d.fails.Load() {
		return fleetapi.Device{}, errors.New("database is locked")
	}
	return d.Devices.ResolveDevice(w, now)
}

const queueChat = chats + "/chat-mate"

func writerIP(n int) string { return fmt.Sprintf("100.64.0.%d", 100+n) }

func (c *queueRig) writers(names ...string) {
	c.yaml(strings.Replace(c.groups(), "mate@example.com]", "mate@example.com, "+strings.Join(names, ", ")+"]", 1))
}

func newQueueRig(t *testing.T) *queueRig {
	t.Helper()
	c := &queueRig{chatRig: newChatRig(t), path: filepath.Join(t.TempDir(), "fleet.db")}
	c.desk = &queueDesk{chatFake: c.f}
	c.dev = &flakyDevices{Devices: c.d}
	c.f.transcript["claude-mate"] = ""
	for n := range 5 {
		c.who[writerIP(n+1)] = tailnet.Who{Login: fmt.Sprintf("w%d@example.com", n+1), Name: fmt.Sprintf("Writer %d", n+1), Node: "phone.tail1234.ts.net", StableID: fmt.Sprintf("nW%d", n+1)}
	}
	c.writers("w1@example.com", "w2@example.com", "w3@example.com", "w4@example.com", "w5@example.com")
	c.start()
	t.Cleanup(func() { c.stop() })
	return c
}

func (c *queueRig) whoIs() WhoIs { // fakeWho is a map: not to be compared
	if c.at != nil {
		return c.at
	}
	return c.who
}

// start is a fleetd on the rig's ledger.
func (c *queueRig) start() {
	c.t.Helper()
	db, err := ledger.Open(c.path)
	if err != nil {
		c.t.Fatal(err)
	}
	c.db, c.q = db, &ChatQueue{DB: db}
	ops := WithDesk(&fake{}, struct {
		DeskOps
		*queueDesk
	}{c.f, c.desk})
	if c.att != nil {
		ops = WithChatFiles(ops, c.att.Manager)
		c.att.Over = ChatFilesOver(ops)
	}
	if c.mem != nil {
		ops = WithDeskMemory(ops, c.mem)
	}
	c.api = Handler(WithChatQueue(ops, c.q), Tokens{Full: "full"}, nil)
	c.cfg = &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: c.t.TempDir()}
	c.h = Tailnet(c.api, c.whoIs(), c.dev, c.cfg, WithGroups(c.g), WithHost(c.self), WithQueue(c.q))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.q.Run(ctx) }()
	c.stop = func() { cancel(); <-done; db.Close() }
	c.until("it runs", func() bool { c.q.mu.Lock(); defer c.q.mu.Unlock(); return c.q.ctx != nil })
}

func (c *queueRig) until(what string, is func() bool) {
	c.t.Helper()
	for end := time.Now().Add(20 * time.Second); !is(); time.Sleep(3 * time.Millisecond) {
		if time.Now().After(end) {
			c.t.Fatalf("not in 20 s: %s; in: %q", what, c.desk.got())
		}
	}
}

// send writes text under id as a client that knows the queue, or as one that does not.
func (c *queueRig) send(ip, id, text string, knows bool) (*httptest.ResponseRecorder, fleetapi.ChatSent) {
	c.t.Helper()
	b, _ := json.Marshal(fleetapi.ChatSend{Text: text, ID: id, Queue: knows})
	rec := c.do(ip, "POST", queueChat+"/messages", string(b))
	var out fleetapi.ChatSent
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func (c *queueRig) read(ip string) fleetapi.ChatMessages {
	c.t.Helper()
	rec := c.do(ip, "GET", queueChat+"/messages", "")
	var out fleetapi.ChatMessages
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
		c.t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return out
}

func words(ms []string) (out []string) {
	for _, m := range ms {
		_, w, _ := strings.Cut(m, "\n")
		out = append(out, strings.TrimSpace(w))
	}
	return out
}

// Two and five write at once, while the box is busy, with a restart in
// between: each message goes in once, alone, with its writer, in the order in
// which everybody saw them wait.
func TestQueueManyWriters(t *testing.T) {
	t.Parallel()
	for _, writers := range []int{2, 5} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d writers, restart %v", writers, restart), func(t *testing.T) {
				t.Parallel()
				c := newQueueRig(t)
				c.desk.blocks(fleetapi.WhyBox)
				const each = 4
				var wg sync.WaitGroup
				for n := range writers {
					wg.Go(func() {
						for i := range each {
							rec, out := c.send(writerIP(n+1), fmt.Sprintf("message-%d-%d", n, i), fmt.Sprintf("w%d says %d", n+1, i), true)
							if rec.Code != 200 || !out.Queued || out.Message == "" {
								t.Errorf("%d %s", rec.Code, rec.Body)
							}
						}
					})
				}
				wg.Wait()
				seen := c.read(writerIP(1)).Queue
				other := c.read(writerIP(2)).Queue
				var order []string
				for i, m := range seen {
					order = append(order, m.Text)
					if m.ID != other[i].ID || m.Place != i+1 || m.By == nil || !strings.HasPrefix(m.Text, "w"+strings.TrimPrefix(m.By.Name, "Writer ")+" ") {
						t.Errorf("%d: %+v", i, m)
					}
				}
				if len(order) != writers*each {
					t.Fatalf("%d wait", len(order))
				}
				if restart {
					c.stop()
					c.start()
				}
				c.desk.blocks("")
				if restart {
					c.until("some are in", func() bool { return len(c.desk.got()) >= 3 })
					c.stop()
					c.start()
				}
				c.until("all are in", func() bool { return len(c.desk.got()) >= len(order) && len(c.read(writerIP(1)).Queue) == 0 })
				time.Sleep(50 * time.Millisecond)
				in := c.desk.got()
				if got := words(in); !slices.Equal(got, order) {
					t.Errorf("in: %q\nwant %q", got, order)
				}
				for _, m := range in {
					if n := m[strings.Index(m, "\nw")+2:][:1]; !strings.HasPrefix(m, "From: Writer "+n+" <w"+n+"@example.com> (group watchers") {
						t.Errorf("%q", m)
					}
				}
				if c.desk.twice {
					t.Error("two were typed at once")
				}
				ms := c.read(writerIP(2)).Messages
				if len(ms) != len(seen) {
					t.Fatalf("%d messages, want %d", len(ms), len(seen))
				}
				for i, m := range ms {
					if m.ID != seen[i].ID || m.By == nil || m.By.Name != seen[i].By.Name || m.Text != seen[i].Text {
						t.Errorf("message %d is %+v, and waited as %+v", i, m, seen[i])
					}
				}
			})
		}
	}
}

// At once and with nothing in the way: all are taken, each once, though each is asked twice at the same moment.
func TestQueueAtOnce(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	var wg sync.WaitGroup
	for n := range 5 {
		for range 2 {
			wg.Go(func() {
				for i := range 6 {
					if rec, out := c.send(writerIP(n+1), fmt.Sprintf("message-%d-%d", n, i), fmt.Sprintf("w%d says %d", n+1, i), i%2 == 0); rec.Code != 200 || !out.OK {
						t.Errorf("%d %s", rec.Code, rec.Body)
					}
				}
			})
		}
	}
	wg.Wait()
	c.until("all are in", func() bool { return len(c.read(opIP).Queue) == 0 })
	got := words(c.desk.got())
	if len(got) != 30 || c.desk.twice {
		t.Fatalf("%d in, two at once: %v", len(got), c.desk.twice)
	}
	for n := range 5 { // each one's own in the order they wrote them
		var own []string
		for _, w := range got {
			if strings.HasPrefix(w, fmt.Sprintf("w%d ", n+1)) {
				own = append(own, w)
			}
		}
		if !slices.IsSorted(own) || len(slices.Compact(own)) != 6 {
			t.Errorf("%q", own)
		}
	}
}

// fleetd is killed between the paste and the ledger's note of it.
func TestQueueKilledWhileTyping(t *testing.T) {
	t.Parallel()
	for _, k := range []struct {
		name, dies string
		typed      desk.Typed
		state      string // of the message then
		in         int    // how often it is in at the end
	}{
		{"it had arrived", "after", desk.TypedNot, "", 1},
		{"it stands in the box", "before", desk.TypedStands, "", 1},
		{"nobody knows", "before", desk.TypedGone, fleetapi.QueueUnsure, 0},
		{"nobody knows, no mark", "before", desk.TypedNot, fleetapi.QueueUnsure, 0},
	} {
		t.Run(k.name, func(t *testing.T) {
			t.Parallel()
			c := newQueueRig(t)
			hold, release := context.WithCancel(context.Background())
			defer release()
			c.desk.dies, c.desk.died, c.desk.hold = k.dies, make(chan struct{}), hold
			go c.send(writerIP(1), "message-one", "the first", true)
			<-c.desk.died
			c.desk.mu.Lock()
			c.desk.typed = k.typed
			c.desk.mu.Unlock()
			// The old one is gone at once: its ledger is shut under it, and it can note nothing more.
			c.db.Close()
			stop := c.stop
			c.start()
			c.send(writerIP(2), "message-two", "the second", true)
			c.until("the second is in", func() bool { return slices.Contains(words(c.desk.got()), "the second") })
			n := 0
			for _, w := range words(c.desk.got()) {
				if w == "the first" {
					n++
				}
			}
			if got := words(c.desk.got()); n != k.in || got[len(got)-1] != "the second" {
				t.Errorf("in: %q", got)
			}
			own := c.read(writerIP(1)).Queue
			if k.state == "" && len(own) != 0 || k.state != "" && (len(own) != 1 || own[0].State != k.state || !own[0].Mine) {
				t.Errorf("its writer sees %+v", own)
			}
			if k.state != "" {
				if q := c.read(writerIP(2)).Queue; len(q) != 0 {
					t.Errorf("another sees %+v", q)
				}
				// The client's own retry must not send it again.
				if rec, _ := c.send(writerIP(1), "message-one", "the first", true); rec.Code != 409 {
					t.Errorf("asked again: %d %s", rec.Code, rec.Body)
				}
			}
			release()
			stop()
		})
	}
}

// Enter was pressed and nobody knows what came of it: the message is never typed in again, and its files stay its own.
func TestQueueEnterNotKnown(t *testing.T) {
	t.Parallel()
	for how, k := range map[string]struct {
		typed desk.Typed
		state string
	}{
		"went": {desk.TypedNot, ledger.QueueSent},
		"lost": {desk.TypedGone, ledger.QueueUnsure},
		// The pane has no mark of it any more: that is no sign that it was not pasted.
		"lost, no mark": {desk.TypedNot, ledger.QueueUnsure},
	} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			c := newQueueRig(t)
			c.stop()
			c.att = newAttachRig(t, c.do)
			c.start()
			id := c.att.attach(writerIP(1), "chat-mate", "the notes")
			c.desk.mu.Lock()
			c.desk.unsure, _, _ = strings.Cut(how, ",")
			c.desk.typed = k.typed
			c.desk.mu.Unlock()
			b, _ := json.Marshal(fleetapi.ChatSend{Text: "one", Files: []string{id}, ID: "message-one", Queue: true})
			var sent fleetapi.ChatSent
			if rec := c.do(writerIP(1), "POST", queueChat+"/messages", string(b)); json.Unmarshal(rec.Body.Bytes(), &sent) != nil || sent.Message == "" {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			c.send(writerIP(2), "message-two", "two", true)
			c.until("the second is in", func() bool { return slices.Contains(words(c.desk.got()), "two") })
			if x, err := c.db.QueuedByID(sent.Message); err != nil || x.State != k.state {
				t.Errorf("%s %s, %v", x.State, x.Why, err)
			}
			want := 1
			if k.state == ledger.QueueSent {
				want = 2
			}
			if got := c.desk.got(); len(got) != want {
				t.Errorf("in: %q", got)
			}
			if f, err := c.att.DB.File(id); err != nil || !f.Sent {
				t.Errorf("its file is not its own any more: %+v %v", f, err)
			}
		})
	}
}

// A client that knows of no queue is never told "queued": it is held, and then its message is out.
func TestQueueOldClient(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.blocks(fleetapi.WhyBox)
	rec, _ := c.send(writerIP(1), "message-one", "hello", false)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "input box at the terminal") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if q := c.read(writerIP(1)).Queue; len(q) != 0 {
		t.Errorf("%+v", q)
	}
	c.desk.blocks("")
	time.Sleep(50 * time.Millisecond)
	if in := c.desk.got(); len(in) != 0 {
		t.Fatalf("it went, though its writer was told it did not: %q", in)
	}
	// The person presses again: the same id goes.
	if rec, out := c.send(writerIP(1), "message-one", "hello", false); rec.Code != 200 || out.Queued || len(c.desk.got()) != 1 {
		t.Errorf("%d %s %q", rec.Code, rec.Body, c.desk.got())
	}
	if rec, _ := c.send(writerIP(1), "message-one", "hello", false); rec.Code != 200 || len(c.desk.got()) != 1 {
		t.Errorf("once more: %d %q", rec.Code, c.desk.got())
	}
	if rec, _ := c.send(writerIP(1), "message-one", "other words", false); rec.Code != 409 {
		t.Errorf("other words under its id: %d", rec.Code)
	}
}

// What such a client left waiting when fleetd stopped is out: nobody would tell it.
func TestQueueOldClientRestart(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.blocks(fleetapi.WhyBox)
	old := ledger.Queued{ID: "w-old", Session: "chat-mate", Of: deskAt(c.f.sessions[4]).Of, Login: "w1@example.com", Client: "message-one", Who: c.who[writerIP(1)], Asked: "x", Text: "x", At: time.Now()}
	if _, err := c.db.Enqueue(old, 5, 20); err != nil {
		t.Fatal(err)
	}
	c.stop()
	c.desk.blocks("")
	c.start()
	time.Sleep(50 * time.Millisecond)
	if x, err := c.db.QueuedByID("w-old"); err != nil || x.State != ledger.QueueBack || len(c.desk.got()) != 0 {
		t.Errorf("%+v %v %q", x, err, c.desk.got())
	}
}

// Only the writer takes a message back, and only while it waits.
func TestQueueTakeBack(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.blocks(fleetapi.WhyAsks)
	_, one := c.send(writerIP(1), "message-one", "one", true)
	_, two := c.send(writerIP(2), "message-two", "two", true)
	if one.Why != fleetapi.WhyAsks || one.Place != 1 || two.Place != 2 {
		t.Errorf("%+v %+v", one, two)
	}
	for _, ip := range []string{writerIP(2), opIP, outIP} { // another writer, an admin, one who does not see it
		if rec := c.do(ip, "DELETE", queueChat+"/messages/"+one.Message, ""); rec.Code != 404 {
			t.Errorf("%s: %d %s", ip, rec.Code, rec.Body)
		}
	}
	if rec := c.do(writerIP(1), "DELETE", queueChat+"/messages/"+one.Message, ""); rec.Code != 200 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if q := c.read(writerIP(1)).Queue; len(q) != 1 || q[0].ID != two.Message || q[0].Mine || q[0].Client != "" || q[0].Place != 1 {
		t.Errorf("%+v", q)
	}
	c.desk.blocks("")
	c.until("two is in", func() bool { return len(c.desk.got()) == 1 })
	c.until("it is sent", func() bool { x, _ := c.db.QueuedByID(two.Message); return x.State == ledger.QueueSent })
	if got := words(c.desk.got()); got[0] != "two" {
		t.Errorf("%q", got)
	}
	if rec := c.do(writerIP(2), "DELETE", queueChat+"/messages/"+two.Message, ""); rec.Code != 409 {
		t.Errorf("one that is in: %d %s", rec.Code, rec.Body)
	}
}

// Taken back in the very moment before the paste: it does not go.
func TestQueueTakenBackAtThePaste(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.blocks(fleetapi.WhyBox)
	_, one := c.send(writerIP(1), "message-one", "one", true)
	c.desk.mu.Lock()
	c.desk.mayAt = func(string) { c.do(writerIP(1), "DELETE", queueChat+"/messages/"+one.Message, "") }
	c.desk.box = ""
	c.desk.mu.Unlock()
	c.until("it is out", func() bool { x, _ := c.db.QueuedByID(one.Message); return x.State == ledger.QueueBack })
	time.Sleep(50 * time.Millisecond)
	if got := c.desk.got(); len(got) != 0 {
		t.Errorf("%q", got)
	}
}

// Who lost the right while a message waited: it does not go, and they are told; the next one goes. Over a restart too.
func TestQueueRightLost(t *testing.T) {
	t.Parallel()
	for _, k := range []struct {
		name    string
		restart bool
		at      bool // at the paste itself
	}{{"while it waits", false, false}, {"while fleetd is away", true, false}, {"at the paste", false, true}} {
		t.Run(k.name, func(t *testing.T) {
			t.Parallel()
			c := newQueueRig(t)
			c.desk.blocks(fleetapi.WhyBox)
			_, one := c.send(writerIP(1), "message-one", "one", true)
			c.send(writerIP(2), "message-two", "two", true)
			lose := func() { c.writers("w2@example.com") }
			if k.restart {
				c.stop()
			}
			if k.at {
				var once sync.Once
				c.desk.mu.Lock()
				c.desk.mayAt = func(string) { once.Do(lose) }
				c.desk.mu.Unlock()
			} else {
				lose()
			}
			if k.restart {
				c.start()
			}
			c.desk.blocks("")
			c.until("two is in", func() bool { return slices.Contains(words(c.desk.got()), "two") })
			if got := words(c.desk.got()); len(got) != 1 {
				t.Errorf("%q", got)
			}
			if x, _ := c.db.QueuedByID(one.Message); x.State != ledger.QueueRefused || x.Why != fleetapi.WhyRights {
				t.Errorf("%+v", x)
			}
		})
	}
}

// How many may wait, of one person and of all.
func TestQueueLimits(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.blocks(fleetapi.WhyBox)
	var wg sync.WaitGroup
	for n := range 4 {
		wg.Go(func() {
			for i := range fleetapi.ChatQueueMine {
				c.send(writerIP(n+1), fmt.Sprintf("message-%d-%d", n, i), "x", true)
			}
		})
	}
	wg.Wait()
	if rec, _ := c.send(writerIP(1), "message-more", "x", true); rec.Code != 429 || !strings.Contains(rec.Body.String(), "of your messages") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec, _ := c.send(writerIP(5), "message-more", "x", true); rec.Code != 429 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec, out := c.send(writerIP(1), "message-0-0", "x", true); rec.Code != 200 || !out.Queued { // it is there already
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// One that waited too long, and one whose session ended, are over, and their writer is told; the session may be gone.
func TestQueueToldOfTheEnd(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.blocks(fleetapi.WhyBox)
	late := ledger.Queued{ID: "w-late", Session: "chat-mate", Of: deskAt(c.f.sessions[4]).Of, Login: "W1@example.com", Who: c.who[writerIP(1)], Stays: true, Text: "late", At: time.Now().Add(-queueKeeps - time.Minute)}
	if _, err := c.db.Enqueue(late, 5, 20); err != nil {
		t.Fatal(err)
	}
	_, one := c.send(writerIP(2), "message-one", "one", true)
	c.until("the late one is over", func() bool { x, _ := c.db.QueuedByID("w-late"); return x.State == ledger.QueueExpired })
	if q := c.read(writerIP(1)).Queue; len(q) != 2 || q[0].State != fleetapi.QueueExpired || q[1].State != fleetapi.QueueWaiting {
		t.Errorf("%+v", q)
	}
	if rec := c.do(opIP, "DELETE", queueChat, ""); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	c.until("the other is over", func() bool { x, _ := c.db.QueuedByID(one.Message); return x.State == ledger.QueueRefused })
	list := func(ip string) (l fleetapi.ChatList) {
		_ = json.Unmarshal(c.do(ip, "GET", chats, "").Body.Bytes(), &l)
		return l
	}
	if u := list(writerIP(2)).Undone; len(u) != 1 || u[0].ID != one.Message || u[0].Why != fleetapi.WhyOver || u[0].Session != "chat-mate" || u[0].Text != "one" {
		t.Errorf("%+v", u)
	}
	if u := list(writerIP(3)).Undone; len(u) != 0 {
		t.Errorf("another sees %+v", u)
	}
	if rec := c.do(writerIP(2), "DELETE", queueChat+"/messages/"+one.Message, ""); rec.Code != 200 || len(list(writerIP(2)).Undone) != 0 {
		t.Errorf("put away: %d %s", rec.Code, rec.Body)
	}
}

// Claude Code ended and its shell stays: what waits is over after a while.
func TestQueueClaudeEnded(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.blocks(fleetapi.WhyBox)
	_, one := c.send(writerIP(1), "message-one", "one", true)
	c.f.mu.Lock()
	c.f.sessions[4].Status, c.f.sessions[4].Run = "", "bash"
	c.f.mu.Unlock()
	c.until("it is over", func() bool { x, _ := c.db.QueuedByID(one.Message); return x.State == ledger.QueueRefused })
	if rec, _ := c.send(writerIP(1), "message-two", "two", true); rec.Code != 409 && rec.Code != 404 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// It stands in the box and Enter does nothing: it cannot be taken back, nobody passes it, and it goes when Enter works.
func TestQueueStandsInTheBox(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.stuck = true
	_, one := c.send(writerIP(1), "message-one", "one", true)
	c.send(writerIP(2), "message-two", "two", true)
	if one.Why != fleetapi.WhyStands {
		t.Errorf("%+v", one)
	}
	if rec := c.do(writerIP(1), "DELETE", queueChat+"/messages/"+one.Message, ""); rec.Code != 409 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	c.desk.mu.Lock()
	c.desk.stuck = false
	c.desk.mu.Unlock()
	c.until("both are in", func() bool { return len(c.desk.got()) == 2 })
	if got := words(c.desk.got()); !slices.Equal(got, []string{"one", "two"}) {
		t.Errorf("%q", got)
	}
}

// It stands there and cannot be sent: its writer is told soon, and nobody waits behind it any longer than for the box.
func TestQueueDoubtIsTold(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.stuck = true
	_, one := c.send(writerIP(1), "message-one", "one", true)
	_, two := c.send(writerIP(2), "message-two", "two", true)
	holds := func(when string) {
		t.Helper()
		c.until(when, func() bool {
			q := c.read(writerIP(2)).Queue
			i := slices.IndexFunc(q, func(m fleetapi.QueuedMessage) bool { return m.ID == two.Message })
			return i >= 0 && q[i].Why == fleetapi.WhyBox && q[i].Holds != nil && q[i].Holds.Name == "Writer 1"
		})
	}
	holds("the one behind it sees whose it is")
	c.desk.blocks(fleetapi.WhyBox) // before that one is given up, or the next goes in
	c.until("its writer is told", func() bool {
		x, _ := c.db.QueuedByID(one.Message)
		return x.State == ledger.QueueUnsure && x.Why == fleetapi.WhyStands
	})
	c.until("the next waits for the box", func() bool {
		x, _ := c.db.QueuedByID(two.Message)
		return x.State == ledger.QueueWaiting && x.Why == fleetapi.WhyBox
	})
	holds("it still does, once that one is over")
	c.desk.mu.Lock()
	c.desk.typed = desk.TypedGone // somebody took it out, and writes something else
	c.desk.mu.Unlock()
	c.until("nobody is named for another's words", func() bool {
		q := c.read(writerIP(2)).Queue
		return len(q) == 1 && q[0].Why == fleetapi.WhyBox && q[0].Holds == nil
	})
	c.desk.mu.Lock()
	c.desk.stuck = false
	c.desk.mu.Unlock()
	c.desk.blocks("")
	c.until("the next is in", func() bool { return len(c.desk.got()) == 1 })
}

// A client without an id hangs up while its message stands in the box: its app may say that it failed, so its writer is told what came of it.
func TestQueueHungUpWhileItStands(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.stuck = true
	ctx, hangUp := context.WithCancel(context.Background())
	req := httptest.NewRequest("POST", queueChat+"/messages", strings.NewReader(`{"text":"one"}`)).WithContext(ctx)
	req.RemoteAddr, req.Host = writerIP(1)+":40001", "kali.tailnet-example.ts.net:7878"
	done := make(chan struct{})
	go func() { defer close(done); c.h.ServeHTTP(httptest.NewRecorder(), req) }()
	c.until("it stands", func() bool {
		all, _ := c.db.QueueOpen("chat-mate")
		return len(all) == 1 && all[0].Why == fleetapi.WhyStands
	})
	hangUp()
	<-done
	if l, err := c.db.QueueUntold(time.Hour); err != nil || len(l) != 0 {
		t.Errorf("told before it is over: %+v %v", l, err)
	}
	c.desk.mu.Lock()
	c.desk.stuck = false
	c.desk.mu.Unlock()
	c.until("it is in", func() bool { return len(c.desk.got()) == 1 })
	c.until("it is to be told", func() bool {
		l, err := c.db.QueueUntold(time.Hour)
		return err == nil && len(l) == 1 && l[0].State == ledger.QueueSent
	})
}

// A stream shows everybody's waiting messages, and the same id when the transcript has them; who may not see the session sees nothing.
func TestQueueInTheStream(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.blocks(fleetapi.WhyBox)
	c.send(writerIP(1), "message-one", "one", true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest("GET", queueChat+"/stream", nil).WithContext(ctx)
	req.RemoteAddr, req.Host = writerIP(2)+":40001", "kali.tailnet-example.ts.net:7878"
	w := &queueStream{ResponseRecorder: httptest.NewRecorder()}
	done := make(chan struct{})
	go func() { defer close(done); c.h.ServeHTTP(w, req) }()
	c.until("the first waits", func() bool { return strings.Contains(w.text(), `"text":"one"`) })
	_, two := c.send(writerIP(3), "message-two", "two", true)
	c.until("the second waits", func() bool { return strings.Contains(w.text(), `"id":"`+two.Message+`"`) })
	c.desk.blocks("")
	c.until("both are in, and none waits", func() bool {
		s := w.text()
		return strings.Contains(s, "event: message") && strings.HasSuffix(strings.TrimSpace(s[strings.LastIndex(s, "event: queue"):]), `{"messages":[]}`) && strings.Count(s, "event: message") == 2
	})
	s := w.text()
	if i := strings.LastIndex(s, "event: message"); !strings.Contains(s[i:], two.Message) {
		t.Errorf("the message has another id than while it waited:\n%s", s[i:])
	}
	cancel()
	<-done
	if rec := c.do(outIP, "GET", queueChat+"/messages", ""); rec.Code != 404 {
		t.Errorf("who may not see it: %d", rec.Code)
	}
}

type queueStream struct {
	*httptest.ResponseRecorder
	mu sync.Mutex
}

func (w *queueStream) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ResponseRecorder.Write(b)
}

func (w *queueStream) text() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Body.String()
}

// The access list cannot be read: that is no answer about anybody's rights, so the message waits, and goes when it can be.
func TestQueueRightsUnreadable(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.blocks(fleetapi.WhyBox)
	_, one := c.send(writerIP(1), "message-one", "one", true)
	c.dev.fails.Store(true)
	c.desk.blocks("")
	c.until("it waits for that", func() bool {
		x, _ := c.db.QueuedByID(one.Message)
		return x.State == ledger.QueueWaiting && x.Why == fleetapi.WhyRights
	})
	if got := c.desk.got(); len(got) != 0 {
		t.Fatalf("%q", got)
	}
	c.dev.fails.Store(false)
	c.until("it is in", func() bool { return len(c.desk.got()) == 1 })
}
