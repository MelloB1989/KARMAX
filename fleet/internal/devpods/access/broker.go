// Package access hands a person's own short-lived access from their machine to
// their devpod, and nowhere else (docs/DEVPODS.md, section Access). The Broker
// is fleetd's side; package link has the program in the devpod.
package access

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

const (
	mostRecord = 200
	mostOpen   = 20  // requests of one chat at once
	mostOfAll  = 500 // things offered to all chats of a person: they must fit into one line (MostLine)
	nobody     = "the person's own program is not connected to this chat, so nobody can be asked"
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
	// Over, and EventAccessShared with an InUse, for the owner's streams with access=1 alone.
	Notify func(chat, event string, data any)

	now    func() time.Time
	record func(chat string, r devpods.Record)

	mu     sync.Mutex
	chats  map[string]*chat
	people map[string]*person // by login, in lower case
}

// person is who has a devpod, with all of their chats in it.
type person struct {
	owner string
	chats map[string]*chat
	links map[chan struct{}]bool
	given []given   // what all chats may use, since the last wipe
	away  time.Time // since when no client is connected on any chat, zero while one is
	// Wipes that were ordered, and those that the devpod has confirmed. The first
	// is ordered for everybody: fleetd may have been restarted before the devpod
	// had the last one.
	wipes, wiped uint64
	confirmed    chan struct{} // closed, and another made, when wiped rises
}

// given is an answer that all chats of a person may use.
type given struct {
	chat string // that asked
	devpods.Record
}

type chat struct {
	of      *person
	clients map[*client]bool
	offer   []devpods.Offered
	open    map[string]*ask
	record  []devpods.Record // the oldest first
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
	own    bool              // the values are for this chat alone
	set    map[string]string // the offer's, when it was asked
	wipes  uint64            // the person's, when it was answered
}

// New makes a Broker. record is called for each request that is over and each
// wipe, for the caller to keep; it may be nil.
func New(now func() time.Time, record func(chat string, r devpods.Record)) *Broker {
	return &Broker{now: now, record: record, chats: map[string]*chat{}, people: map[string]*person{}}
}

// person gives the state of a login, in lower case. b.mu is held.
func (b *Broker) person(owner string) *person {
	p := b.people[owner]
	if p == nil {
		p = &person{owner: owner, chats: map[string]*chat{}, links: map[chan struct{}]bool{},
			away: b.now(), wipes: 1, confirmed: make(chan struct{})}
		b.people[owner] = p
	}
	return p
}

// forget drops a person without a chat and without a devpod. b.mu is held.
func (b *Broker) forget(p *person) {
	if len(p.chats) == 0 && len(p.links) == 0 && b.people[p.owner] == p {
		delete(b.people, p.owner)
	}
}

// chat gives a chat's state. b.mu is held.
func (b *Broker) chat(id, owner string) *chat {
	c := b.chats[id]
	if c == nil {
		c = &chat{of: b.person(owner), clients: map[*client]bool{}, open: map[string]*ask{}}
		b.chats[id], c.of.chats[id] = c, c
	}
	return c
}

func (b *Broker) owner(id string) string {
	if b.Owner == nil {
		return ""
	}
	return strings.ToLower(b.Owner(id))
}

func (b *Broker) owns(id, login string) bool {
	return login != "" && strings.ToLower(login) == b.owner(id)
}

// changed has the person's links send their state. b.mu is held.
func (p *person) changed(now time.Time) {
	here := false
	for _, c := range p.chats {
		here = here || len(c.clients) > 0
	}
	if !p.away.IsZero() && now.Sub(p.away) >= devpods.WipeAfter {
		p.given = nil // the devpod has wiped it by itself
	}
	if here {
		p.away = time.Time{}
	} else if p.away.IsZero() {
		p.away = now
	}
	for l := range p.links {
		select {
		case l <- struct{}{}:
		default:
		}
	}
}

// offers is what the chats of a person are offered, each thing once, in the
// order of the chats' names. If one chat's offer says that a person must be
// asked for it, all of them do. A kind that is never shared is there once for
// each Set. b.mu is held.
func (p *person) offers() []devpods.Offered {
	var all []devpods.Offered
	at := map[[3]string]int{}
	for _, id := range slices.Sorted(maps.Keys(p.chats)) {
		for _, o := range p.chats[id].offer {
			k := entry(o)
			if i, ok := at[k]; ok {
				all[i].Ask = all[i].Ask || o.Ask
			} else if len(all) < mostOfAll {
				at[k] = len(all)
				all = append(all, o)
			}
		}
	}
	return all
}

// entry tells the entries of State.Offer apart.
func entry(o devpods.Offered) [3]string {
	k := [3]string{o.Kind, o.Name}
	if Kinds[o.Kind].Own {
		set, _ := json.Marshal(o.Set) // its keys are sorted
		k[2] = string(set)
	}
	return k
}

// alone says that a thing is given to one chat and not to the person's others. b.mu is held.
func (p *person) alone(kind, name string) bool {
	if Kinds[kind].Own {
		return true
	}
	for _, c := range p.chats {
		if o := c.offered(kind, name); o != nil && o.Ask {
			return true
		}
	}
	return false
}

// Connect says that a stream with access=1 is open, until close is called. The
// stream of a login that does not own the chat counts for nothing.
func (b *Broker) Connect(id, login, device string) (close func()) {
	if !b.owns(id, login) {
		return func() {}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c, cl := b.chat(id, strings.ToLower(login)), &client{device}
	c.clients[cl] = true
	c.of.changed(b.now())
	return sync.OnceFunc(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(c.clients, cl)
		if len(c.clients) == 0 {
			c.offer = nil
		}
		c.of.changed(b.now())
	})
}

// Offer replaces what the devpod may ask for. It holds until the last client is
// gone. An open request for what is not offered any more, or with another Set, is
// refused.
func (b *Broker) Offer(id, login string, offer []devpods.Offered) error {
	if !b.owns(id, login) {
		return ErrNoClient
	}
	if err := checkOffer(offer); err != nil {
		return err
	}
	b.mu.Lock()
	c := b.chat(id, strings.ToLower(login))
	if len(c.clients) == 0 {
		b.mu.Unlock()
		return ErrNoClient
	}
	c.offer = make([]devpods.Offered, len(offer)) // not nil, even when it is empty: see State.Each
	for i, o := range offer {
		o.Set = maps.Clone(o.Set)
		c.offer[i] = o
	}
	var over []*ask
	for _, a := range c.open {
		if o := c.offered(a.Kind, a.Name); o == nil || !maps.Equal(o.Set, a.set) {
			a.reason = "the person changed what they offer of " + a.Kind + " meanwhile: ask again"
			if o == nil {
				a.reason = notOffered(a.Kind, a.Name)
			}
			c.finish(a, devpods.Refused)
			over = append(over, a)
		}
	}
	c.of.changed(b.now())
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

// outdated says that a value of a kind that is never shared was made for another
// offer than the chat has now. Without a client there is no offer to compare. b.mu is held.
func (c *chat) outdated(a *ask) bool {
	if !Kinds[a.Kind].Own || c.offer == nil {
		return false
	}
	o := c.offered(a.Kind, a.Name)
	return o == nil || !maps.Equal(o.Set, a.set)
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
	if owner == "" {
		return nil, &Refusal{nobody}
	}
	b.mu.Lock()
	c := b.chat(id, owner)
	o := c.offered(kind, name)
	var reason string
	switch {
	case len(c.clients) == 0:
		reason = nobody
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
	a := &ask{done: make(chan struct{}), own: c.of.alone(kind, name), set: o.Set, Ask: devpods.Ask{
		ID: newID(), Kind: kind, Name: name, Ask: o.Ask, Time: now, Until: now.Add(devpods.AskWait), Set: maps.Clone(o.Set),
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
	a.how, a.wipes = how, c.of.wipes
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
	c := b.chats[id]
	if c == nil || len(c.clients) == 0 {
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
	if !a.own {
		c.of.given = slices.DeleteFunc(c.of.given, func(g given) bool { return g.Kind == a.Kind && g.Name == a.Name })
		c.of.given = append(c.of.given, given{id, a.entry(c.of.owner, *device, &until)})
	}
	return a, &until, nil
}

// Wipe takes back all that was handed over to any chat of the person whose chat
// this is, also what is on its way: they are in one devpod. It gives
// devpods.Wiped when the devpod has confirmed it, and devpods.Ordered if it has
// not within wipeWait: then the order is the first thing that the next Link says.
func (b *Broker) Wipe(id string) (how string) {
	owner := b.owner(id)
	if owner == "" {
		return devpods.Ordered
	}
	b.mu.Lock()
	b.chat(id, owner)
	b.mu.Unlock()
	return b.WipeOf(owner)
}

// WipeOf is Wipe by the person's login, also when all their chats have ended.
func (b *Broker) WipeOf(login string) (how string) {
	b.mu.Lock()
	p := b.people[strings.ToLower(login)]
	if p == nil { // nothing was handed over, and the first Link says a wipe anyway
		b.mu.Unlock()
		return devpods.Ordered
	}
	p.wipes++
	p.given = nil
	mine := p.wipes
	tell := b.noteAll(p, devpods.Ordered)
	p.changed(b.now())
	b.mu.Unlock()
	tell()

	late := time.NewTimer(wipeWait)
	defer late.Stop()
	for {
		b.mu.Lock()
		done, next, reachable := p.wiped >= mine, p.confirmed, len(p.links) > 0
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
func (b *Broker) confirm(p *person, n uint64) {
	b.mu.Lock()
	news := n > p.wiped && n <= p.wipes
	tell := func() {}
	if news && n > 1 { // the first is nobody's order
		tell = b.noteAll(p, devpods.Wiped) // before Wipe says so
	}
	if news {
		p.wiped = n
		close(p.confirmed)
		p.confirmed = make(chan struct{})
	}
	b.mu.Unlock()
	tell()
}

// noteAll puts a wipe into the record of every chat of a person, and gives what
// is to be called without the lock. b.mu is held.
func (b *Broker) noteAll(p *person, how string) (tell func()) {
	r := devpods.Record{Time: b.now(), Login: p.owner, How: how}
	chats := slices.Sorted(maps.Keys(p.chats))
	for _, id := range chats {
		p.chats[id].note(r)
	}
	return func() {
		for _, id := range chats {
			if b.record != nil {
				b.record(id, r)
			}
		}
	}
}

// note adds to a chat's record. b.mu is held.
func (c *chat) note(r devpods.Record) {
	c.record = append(c.record, r)
	if len(c.record) > mostRecord {
		c.record = slices.Delete(c.record, 0, len(c.record)-mostRecord)
	}
}

// shared is the devpod's word that a chat uses for the first time what another
// chat of the person was given.
func (b *Broker) shared(p *person, id, kind, name string) {
	if b.owner(id) != p.owner || !CanBe(kind, name) {
		return
	}
	b.mu.Lock()
	b.chat(id, p.owner)
	b.mu.Unlock()
	b.notify(id, devpods.EventAccessShared, devpods.InUse{Kind: kind, Name: name})
	b.keep(id, devpods.Record{Time: b.now(), Login: p.owner, Kind: kind, Name: name, How: devpods.Shared})
}

// End forgets a chat that has ended, and has the devpod forget what that chat
// alone was given. With their last chat, the person is forgotten. A chat whose
// devpod alone is gone keeps its clients and its offer for the next devpod.
func (b *Broker) End(id string) {
	b.mu.Lock()
	c := b.chats[id]
	if c == nil {
		b.mu.Unlock()
		return
	}
	delete(b.chats, id)
	delete(c.of.chats, id)
	var over []*ask
	for _, a := range c.open {
		a.reason = "the chat has ended"
		c.finish(a, devpods.Gone)
		over = append(over, a)
	}
	c.of.changed(b.now())
	b.forget(c.of)
	b.mu.Unlock()
	for _, a := range over {
		b.over(id, a, c.of.owner, "", nil)
	}
}

// Access is what a chat may have, is asking for and had since fleetd started,
// and what other chats of the person were given that it may use now.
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
	for _, g := range c.of.given {
		if g.chat != id && g.Until.After(b.now()) {
			out.Record = append(out.Record, g.Record)
		}
	}
	out.Record = append(out.Record, c.record...)
	slices.SortStableFunc(out.Record, func(x, y devpods.Record) int { return x.Time.Compare(y.Time) })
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
	if c := b.chats[id]; c != nil { // else it has ended
		c.note(r)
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
