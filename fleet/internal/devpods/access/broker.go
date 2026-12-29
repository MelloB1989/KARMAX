// Package access hands a person's own short-lived access from their machine to
// their devpod, and nowhere else (docs/DEVPODS.md, section Access). The Broker
// is fleetd's side; package link has the program in the devpod.
package access

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

const (
	mostRecord = 200
	mostOpen   = 20 // requests of one devpod at once
	wipeWait   = 2 * time.Second
)

// Broker asks a chat's owner for access and passes the answer on. The values
// are in it from the answer until the hand-over, and are overwritten then.
type Broker struct {
	// Owner gives the login that owns a chat, "" for none. Without it nobody is
	// asked. Set it and Notify before the first use; both are called without a
	// lock held.
	Owner func(chat string) string
	// Notify has devpods.EventAccess with an Ask and EventAccessOver with an
	// Over, for the owner's streams with access=1 alone.
	Notify func(chat, event string, data any)

	now    func() time.Time
	record func(chat string, r devpods.Record)

	mu    sync.Mutex
	chats map[string]*chat
}

type chat struct {
	clients map[*client]bool
	offer   []devpods.Offered
	open    map[string]*ask
	record  []devpods.Record // the oldest first
	links   map[chan struct{}]bool
	away    time.Time // since when no client is connected, zero while one is
	// Wipes that were ordered, and those that the devpod has confirmed. The first
	// is ordered for every chat: fleetd may have been restarted before the devpod
	// had the last one.
	wipes, wiped uint64
	confirmed    chan struct{} // closed, and another made, when wiped rises
}

type client struct{ device string }

// ask is one open request. done is closed when it is over; what follows it is
// written before that.
type ask struct {
	devpods.Ask
	done   chan struct{}
	how    string
	reason string
	values Values
	until  time.Time
	wipes  uint64 // the chat's, when it was answered
}

// New makes a Broker. record is called for each request that is over and each
// wipe, for the caller to keep; it may be nil.
func New(now func() time.Time, record func(chat string, r devpods.Record)) *Broker {
	return &Broker{now: now, record: record, chats: map[string]*chat{}}
}

// chat gives a chat's state. b.mu is held.
func (b *Broker) chat(id string) *chat {
	c := b.chats[id]
	if c == nil {
		c = &chat{clients: map[*client]bool{}, open: map[string]*ask{}, links: map[chan struct{}]bool{},
			away: b.now(), wipes: 1, confirmed: make(chan struct{})}
		b.chats[id] = c
	}
	return c
}

func (b *Broker) owner(id string) string {
	if b.Owner == nil {
		return ""
	}
	return b.Owner(id)
}

func (b *Broker) owns(id, login string) bool { return login != "" && login == b.owner(id) }

// changed tells the chat's links to send its state. b.mu is held.
func (c *chat) changed() {
	for l := range c.links {
		select {
		case l <- struct{}{}:
		default:
		}
	}
}

// Connect says that a stream with access=1 is open, until close is called. The
// stream of a login that does not own the chat counts for nothing.
func (b *Broker) Connect(id, login, device string) (close func()) {
	if !b.owns(id, login) {
		return func() {}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c, cl := b.chat(id), &client{device}
	c.clients[cl] = true
	c.away = time.Time{}
	c.changed()
	return sync.OnceFunc(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(c.clients, cl)
		if len(c.clients) == 0 && c.away.IsZero() {
			c.offer, c.away = nil, b.now()
		}
		c.changed()
	})
}

// Offer replaces what the devpod may ask for. It holds until the last client is
// gone. An open request for what is not offered any more is refused.
func (b *Broker) Offer(id, login string, offer []devpods.Offered) error {
	if !b.owns(id, login) {
		return ErrNoClient
	}
	if err := checkOffer(offer); err != nil {
		return err
	}
	b.mu.Lock()
	c := b.chat(id)
	if len(c.clients) == 0 {
		b.mu.Unlock()
		return ErrNoClient
	}
	c.offer = slices.Clone(offer)
	var over []*ask
	for _, a := range c.open {
		if c.offered(a.Kind, a.Name) == nil {
			a.reason = notOffered(a.Kind, a.Name)
			c.finish(a, devpods.Refused)
			over = append(over, a)
		}
	}
	c.changed()
	b.mu.Unlock()
	for _, a := range over {
		b.over(id, a, login, "", nil)
	}
	return nil
}

func (c *chat) offered(kind, name string) *devpods.Offered {
	for i := range c.offer {
		if c.offer[i].Kind == kind && c.offer[i].Name == name {
			return &c.offer[i]
		}
	}
	return nil
}

func notOffered(kind, name string) string {
	if name != "" {
		kind += " " + name
	}
	return "the person does not offer " + kind + " to this chat"
}

// Ask asks the owner's clients and waits for the first answer, for
// devpods.AskWait at most. A *Refusal is what the model may read. The devpod's
// program asks through Link, which overwrites the values; the strings that Ask
// gives cannot be.
func (b *Broker) Ask(ctx context.Context, id, kind, name string) (map[string]string, time.Time, error) {
	a, err := b.ask(ctx, id, kind, name)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer a.values.Wipe()
	values := map[string]string{}
	for k, v := range a.values {
		values[k] = string([]byte(v))
	}
	return values, a.until, nil
}

// ask gives an answered request; the caller wipes its values.
func (b *Broker) ask(ctx context.Context, id, kind, name string) (*ask, error) {
	owner := b.owner(id)
	b.mu.Lock()
	c := b.chat(id)
	o := c.offered(kind, name)
	var reason string
	switch {
	case owner == "" || len(c.clients) == 0:
		reason = "the person's own program is not connected to this chat, so nobody can be asked"
	case o == nil:
		if !CanBe(kind, name) {
			reason = "there is no such access"
		} else {
			reason = notOffered(kind, name)
		}
	case len(c.open) >= mostOpen:
		reason = "too many requests are open"
	}
	if reason != "" {
		b.mu.Unlock()
		return nil, &Refusal{reason}
	}
	now := b.now()
	a := &ask{done: make(chan struct{}), Ask: devpods.Ask{
		ID: newID(), Kind: kind, Name: name, Ask: o.Ask, Time: now, Until: now.Add(devpods.AskWait),
	}}
	c.open[a.ID] = a
	b.mu.Unlock()
	b.notify(id, devpods.EventAccess, a.Ask)

	timer := time.NewTimer(devpods.AskWait)
	defer timer.Stop()
	how := devpods.Late
	select {
	case <-a.done:
	case <-timer.C:
	case <-ctx.Done():
		how = devpods.Gone
	}
	b.mu.Lock()
	mine := c.open[a.ID] == a // nobody answered: it ends here
	if mine {
		c.finish(a, how)
	}
	b.mu.Unlock()
	if mine {
		b.over(id, a, owner, "", nil)
	}
	switch {
	case ctx.Err() != nil:
		a.values.Wipe()
		return nil, ctx.Err()
	case a.how == devpods.Answered:
		return a, nil
	case a.how == devpods.Late:
		return nil, &Refusal{"the person did not answer in time"}
	default:
		return nil, &Refusal{a.reason}
	}
}

func newID() string {
	id := make([]byte, 16)
	_, _ = rand.Read(id) // never fails
	return hex.EncodeToString(id)
}

// finish ends an open request. b.mu is held.
func (c *chat) finish(a *ask, how string) {
	a.how, a.wipes = how, c.wipes
	delete(c.open, a.ID)
	close(a.done)
}

// Answer gives the first answer to a request to the devpod that asked. It is
// ErrNoClient, ErrOver or ErrBad; after the last the request is still open.
func (b *Broker) Answer(id, login, askID string, answer devpods.Answer) error {
	return b.AnswerFrom(id, login, "", askID, answer)
}

// AnswerFrom is Answer with the device it came from, for the record. Without
// one, the record has the device of the client if only one is connected.
func (b *Broker) AnswerFrom(id, login, device, askID string, answer devpods.Answer) error {
	if !b.owns(id, login) {
		return ErrNoClient
	}
	a, until, err := b.answer(id, &device, askID, answer)
	if err != nil {
		return err
	}
	b.over(id, a, login, device, until)
	return nil
}

func (b *Broker) answer(id string, device *string, askID string, answer devpods.Answer) (*ask, *time.Time, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.chat(id)
	if len(c.clients) == 0 {
		return nil, nil, ErrNoClient
	}
	now := b.now()
	a := c.open[askID]
	if a == nil || now.After(a.Until) {
		return nil, nil, ErrOver
	}
	if *device == "" && len(c.clients) == 1 {
		for cl := range c.clients {
			*device = cl.device
		}
	}
	if answer.Refuse != "" {
		if err := checkRefusal(answer); err != nil {
			return nil, nil, err
		}
		a.reason = "the person refused: " + answer.Refuse
		c.finish(a, devpods.Refused)
		return a, nil, nil
	}
	values, until, err := checkAnswer(a.Kind, answer, now)
	if err != nil {
		return nil, nil, err
	}
	a.values, a.until = values, until
	c.finish(a, devpods.Answered)
	return a, &until, nil
}

// Wipe takes back all that was handed over, also what is on its way. It gives
// devpods.Wiped when the devpod has confirmed it, and devpods.Ordered if it has
// not within wipeWait: then the order is the first thing that the next Link says.
func (b *Broker) Wipe(id string) (how string) {
	owner := b.owner(id)
	b.mu.Lock()
	c := b.chat(id)
	c.wipes++
	mine := c.wipes
	c.changed()
	b.mu.Unlock()
	b.keep(id, devpods.Record{Time: b.now(), Login: owner, How: devpods.Ordered})

	late := time.NewTimer(wipeWait)
	defer late.Stop()
	for {
		b.mu.Lock()
		done, next, reachable := c.wiped >= mine, c.confirmed, len(c.links) > 0
		b.mu.Unlock()
		switch {
		case done:
			return devpods.Wiped
		case !reachable:
			return devpods.Ordered
		}
		select {
		case <-next:
		case <-late.C:
			return devpods.Ordered
		}
	}
}

// confirm takes the devpod's word that it has done the wipes up to n.
func (b *Broker) confirm(id string, c *chat, n uint64) {
	b.mu.Lock()
	news := n > c.wiped && n <= c.wipes
	asked := news && n > 1 // the first is nobody's order
	if news {
		c.wiped = n
		close(c.confirmed)
		c.confirmed = make(chan struct{})
	}
	b.mu.Unlock()
	if asked {
		b.keep(id, devpods.Record{Time: b.now(), Login: b.owner(id), How: devpods.Wiped})
	}
}

// End forgets a chat that has ended. One whose devpod alone is gone keeps its
// clients and its offer for the next devpod.
func (b *Broker) End(id string) {
	owner := b.owner(id)
	b.mu.Lock()
	c := b.chat(id)
	delete(b.chats, id)
	var over []*ask
	for _, a := range c.open {
		a.reason = "the chat has ended"
		c.finish(a, devpods.Gone)
		over = append(over, a)
	}
	b.mu.Unlock()
	for _, a := range over {
		b.notify(id, devpods.EventAccessOver, devpods.Over{ID: a.ID, How: a.how})
		if b.record != nil {
			b.record(id, a.entry(owner, "", nil))
		}
	}
}

// Access is what a chat may have, is asking for and had since fleetd started.
// The caller checks who may see it.
func (b *Broker) Access(id string) devpods.Access {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := devpods.Access{Offer: devpods.Offer{Access: []devpods.Offered{}}, Open: []devpods.Ask{}, Record: []devpods.Record{}}
	c := b.chats[id]
	if c == nil {
		return out
	}
	out.Client = len(c.clients) > 0
	out.Offer.Access = append(out.Offer.Access, c.offer...)
	for _, a := range c.open {
		out.Open = append(out.Open, a.Ask)
	}
	slices.SortFunc(out.Open, func(x, y devpods.Ask) int { return x.Time.Compare(y.Time) })
	out.Record = append(out.Record, c.record...)
	slices.Reverse(out.Record)
	return out
}

func (a *ask) entry(login, device string, until *time.Time) devpods.Record {
	return devpods.Record{Time: a.Time, Login: login, Device: device, Kind: a.Kind, Name: a.Name, How: a.how, Until: until}
}

// over tells the clients and the record that a request is over.
func (b *Broker) over(id string, a *ask, login, device string, until *time.Time) {
	b.notify(id, devpods.EventAccessOver, devpods.Over{ID: a.ID, How: a.how})
	b.keep(id, a.entry(login, device, until))
}

func (b *Broker) keep(id string, r devpods.Record) {
	b.mu.Lock()
	c := b.chat(id)
	c.record = append(c.record, r)
	if len(c.record) > mostRecord {
		c.record = slices.Delete(c.record, 0, len(c.record)-mostRecord)
	}
	b.mu.Unlock()
	if b.record != nil {
		b.record(id, r)
	}
}

func (b *Broker) notify(id, event string, data any) {
	if b.Notify != nil {
		b.Notify(id, event, data)
	}
}
