// Package commstest has a fake comms.Channel for tests in other packages: it
// records what was sent and lets a test deliver inbound messages. It never
// reaches a real chat.
package commstest

import (
	"context"
	"strconv"
	"sync"

	"github.com/MelloB1989/karmax/internal/comms"
)

// Sent is one message a fake channel was asked to send.
type Sent struct {
	Target, Thread, Content string
}

// Channel is a fake chat channel that posts plainly, the way WhatsApp does.
type Channel struct {
	id, typ string
	in      chan comms.Message
	mu      sync.Mutex
	sent    []Sent
	n       int
}

// New makes a fake channel of the given type ("whatsapp", "webhook:googlechat").
func New(id, typ string) *Channel {
	return &Channel{id: id, typ: typ, in: make(chan comms.Message, 64)}
}

func (c *Channel) ID() string                                             { return c.id }
func (c *Channel) Type() string                                           { return c.typ }
func (c *Channel) Start(context.Context) error                            { return nil }
func (c *Channel) Stop() error                                            { return nil }
func (c *Channel) IncomingMessages() <-chan comms.Message                 { return c.in }
func (c *Channel) SendFile(context.Context, string, string, []byte) error { return nil }

func (c *Channel) Send(_ context.Context, target, content string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, Sent{Target: target, Content: content})
	return nil
}

func (c *Channel) SendEmbed(ctx context.Context, target string, e comms.Embed) error {
	return c.Send(ctx, target, e.Title+"\n"+e.Description)
}

// Deliver puts an inbound message on the channel, as if a person wrote it.
func (c *Channel) Deliver(m comms.Message) { c.in <- m }

// Sent is every message sent so far.
func (c *Channel) Sent() []Sent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Sent(nil), c.sent...)
}

// Threaded is a fake channel that threads its posts, the way Google Chat does.
type Threaded struct{ *Channel }

// NewThreaded makes a fake threaded channel.
func NewThreaded(id, typ string) *Threaded { return &Threaded{New(id, typ)} }

// PostThread posts into thread, starting a new one with an id of its own when
// thread is empty.
func (t *Threaded) PostThread(_ context.Context, target, thread, text string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if thread == "" {
		t.n++
		thread = t.id + "-thread-" + strconv.Itoa(t.n)
	}
	t.sent = append(t.sent, Sent{Target: target, Thread: thread, Content: text})
	return thread, nil
}
