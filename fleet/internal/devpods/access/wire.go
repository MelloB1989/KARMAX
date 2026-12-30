package access

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

// Up is a line from the devpod's program to fleetd: a request, that it is asked
// no more, or, without an ID, that a wipe is done, or that a chat uses what
// another chat of the person was given. Chat is known by the user that asks.
type Up struct {
	ID     uint64 `json:"id"`
	Chat   string `json:"chat,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Name   string `json:"name,omitempty"`
	Cancel bool   `json:"cancel,omitempty"`
	Wiped  uint64 `json:"wiped,omitempty"`
	Shared bool   `json:"shared,omitempty"`
}

// Down is a line from fleetd to the devpod's program: the state, whenever it
// changes, or what became of the request ID.
type Down struct {
	State *State `json:"state,omitempty"`
	ID    uint64 `json:"id,omitempty"`
	Reply
}

// State is what the program knows of the person's chats. Now is fleetd's clock, by which
// the program reads all other times: a devpod's machine may have another. Away
// is since when no client is connected. Wipe is the number of a wipe that is not confirmed yet: it is in
// every State until it is, and is done once on each pipe.
type State struct {
	Client bool              `json:"client"`
	Offer  []devpods.Offered `json:"offer,omitempty"` // to any chat of the person
	Chats  []string          `json:"chats,omitempty"` // all there are: what another one alone was given goes
	Now    time.Time         `json:"now"`
	Away   time.Time         `json:"away,omitzero"`
	Wipe   uint64            `json:"wipe,omitempty"`
	// Each is which of Offer each chat is offered itself, by index: what
	// `devpod-link access` tells that chat. A chat for which nothing was said since
	// a client connected is not in it; one that is offered nothing is.
	Each map[string][]int `json:"each,omitempty"`
}

// Reply has the values, or why there are none.
type Reply struct {
	Values Values    `json:"values,omitempty"`
	Until  time.Time `json:"until,omitzero"`
	Refuse string    `json:"refuse,omitempty"`
	Own    bool      `json:"own,omitempty"` // for the chat that asked alone
	// Set is that of the offer it was asked under, for a kind that is never shared:
	// when the chat's offer has another, the program forgets the values.
	Set map[string]string `json:"set,omitempty"`
}

// MostLine is the longest line of either side.
const MostLine = 256 << 10

// ReplyLine is a Reply as one line, with its values: the caller overwrites it.
// An id of 0 is left out.
func ReplyLine(id uint64, r Reply) []byte {
	refuse, _ := json.Marshal(r.Refuse)
	var set []byte
	if len(r.Set) > 0 {
		set, _ = json.Marshal(r.Set)
	}
	size := 256 + len(refuse) + len(set)
	for k, v := range r.Values {
		size += len(k) + len(v) + 8
	}
	// Made large enough at once: growing would leave a copy behind.
	out := append(make([]byte, 0, size), '{')
	if id != 0 {
		out = append(strconv.AppendUint(append(out, `"id":`...), id, 10), ',')
	}
	if r.Own {
		out = append(out, `"own":true,`...)
	}
	if r.Refuse != "" {
		return append(append(append(out, `"refuse":`...), refuse...), "}\n"...)
	}
	if set != nil {
		out = append(append(append(out, `"set":`...), set...), ',')
	}
	out = r.Until.UTC().AppendFormat(append(out, `"until":"`...), time.RFC3339Nano)
	out = append(out, `","values":{`...)
	first := true
	for k, v := range r.Values {
		if !first {
			out = append(out, ',')
		}
		first = false
		out = append(append(append(out, '"'), k...), `":"`...)
		out = append(append(out, v...), '"')
	}
	return append(out, "}}\n"...)
}

// Link is fleetd's end of one `devpod-link attach` in a person's devpod: its
// standard input and output. owner is their login. Whatever is asked there is
// asked for a chat of theirs, and answers go nowhere else. It returns when the
// pipe breaks or ctx ends, and closes both.
func (b *Broker) Link(ctx context.Context, owner string, stdin io.WriteCloser, stdout io.ReadCloser) error {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() { _, _ = stdin.Close(), stdout.Close() })
	defer stop()
	dirty := make(chan struct{}, 1)
	dirty <- struct{}{}
	b.mu.Lock()
	p := b.person(strings.ToLower(owner))
	p.links[dirty] = true
	b.mu.Unlock()

	var wg sync.WaitGroup
	defer func() {
		cancel()
		_, _ = stdin.Close(), stdout.Close()
		wg.Wait()
		b.mu.Lock()
		delete(p.links, dirty)
		b.forget(p)
		b.mu.Unlock()
	}()

	// Writes are one after another, so that what was answered before a wipe is
	// never written after it.
	var writing sync.Mutex
	write := func(line []byte) {
		if _, err := stdin.Write(line); err != nil {
			cancel()
		}
	}
	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-dirty:
			}
			writing.Lock()
			b.mu.Lock()
			offer := p.offers()
			state := &State{Client: p.away.IsZero(), Offer: offer, Chats: slices.Sorted(maps.Keys(p.chats)), Now: b.now(), Away: p.away, Each: p.each(offer)}
			if p.wiped < p.wipes {
				state.Wipe = p.wipes
			}
			line, _ := json.Marshal(Down{State: state})
			b.mu.Unlock()
			write(append(line, '\n'))
			writing.Unlock()
		}
	})
	answer := func(ctx context.Context, up Up) {
		var a *ask
		var err error = &Refusal{"this is no chat of the person whose devpod this is"}
		if b.owner(up.Chat) == p.owner {
			a, err = b.ask(ctx, up.Chat, up.Kind, up.Name)
		}
		writing.Lock()
		defer writing.Unlock()
		var reply Reply
		if err == nil {
			defer a.values.Wipe()
			b.mu.Lock()
			reply = Reply{Values: a.values, Until: a.until, Own: a.own}
			if Kinds[a.Kind].Own {
				reply.Set = a.set
			}
			if a.wipes != p.wipes {
				reply = Reply{Refuse: "the person took the access back"}
			} else if b.chats[up.Chat] == nil {
				reply = Reply{Refuse: "the chat has ended"}
			} else if b.chats[up.Chat].outdated(a) {
				reply = Reply{Refuse: "the person changed what they offer of " + a.Kind + " meanwhile: ask again"}
			}
			b.mu.Unlock()
		} else if r := (*Refusal)(nil); errors.As(err, &r) {
			reply.Refuse = r.Reason
		} else {
			return // it is asked no more
		}
		line := ReplyLine(up.ID, reply)
		write(line)
		clear(line)
	}

	var open sync.Map // the requests that wait: their ID, and how to end each
	lines := bufio.NewScanner(stdout)
	lines.Buffer(nil, 4<<10)
	for lines.Scan() {
		var up Up
		if err := json.Unmarshal(lines.Bytes(), &up); err != nil || (up.ID == 0) == (up.Wiped == 0 && !up.Shared) {
			return errors.New("the devpod's program sent a line that is none of ours")
		}
		if up.Wiped != 0 {
			b.confirm(p, up.Wiped)
			continue
		}
		if up.Shared {
			b.shared(p, up.Chat, up.Kind, up.Name)
			continue
		}
		if up.Cancel {
			if end, ok := open.Load(up.ID); ok {
				end.(context.CancelFunc)()
			}
			continue
		}
		one, end := context.WithCancel(ctx)
		if _, twice := open.LoadOrStore(up.ID, end); twice {
			end()
			return errors.New("the devpod's program used the id of an open request again")
		}
		wg.Go(func() {
			defer func() { open.Delete(up.ID); end() }()
			answer(one, up)
		})
	}
	if err := lines.Err(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("the pipe to the devpod: %w", err)
	}
	return ctx.Err()
}

// each says which of offer each chat of the person is offered itself. b.mu is held.
func (p *person) each(offer []devpods.Offered) map[string][]int {
	at := map[[3]string]int{}
	for i, o := range offer {
		at[entry(o)] = i
	}
	each := map[string][]int{}
	for id, c := range p.chats {
		if c.offer == nil {
			continue
		}
		each[id] = []int{}
		for _, o := range c.offer {
			if i, ok := at[entry(o)]; ok {
				each[id] = append(each[id], i)
			}
		}
	}
	return each
}
