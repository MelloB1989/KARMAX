package access

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

// Up is a line from the devpod's program to fleetd: a request, that it is asked
// no more, or, without an ID, that a wipe is done.
type Up struct {
	ID     uint64 `json:"id"`
	Kind   string `json:"kind,omitempty"`
	Name   string `json:"name,omitempty"`
	Cancel bool   `json:"cancel,omitempty"`
	Wiped  uint64 `json:"wiped,omitempty"`
}

// Down is a line from fleetd to the devpod's program: the state, whenever it
// changes, or what became of the request ID.
type Down struct {
	State *State `json:"state,omitempty"`
	ID    uint64 `json:"id,omitempty"`
	Reply
}

// State is what the program knows of the chat. Now is fleetd's clock, by which
// the program reads all other times: a devpod's machine may have another. Away
// is since when no client is connected. Wipe is the number of a wipe that is not confirmed yet: it is in
// every State until it is, and is done once on each pipe.
type State struct {
	Client bool              `json:"client"`
	Offer  []devpods.Offered `json:"offer,omitempty"`
	Now    time.Time         `json:"now"`
	Away   time.Time         `json:"away,omitzero"`
	Wipe   uint64            `json:"wipe,omitempty"`
}

// Reply has the values, or why there are none.
type Reply struct {
	Values Values    `json:"values,omitempty"`
	Until  time.Time `json:"until,omitzero"`
	Refuse string    `json:"refuse,omitempty"`
}

// MostLine is the longest line of either side.
const MostLine = 256 << 10

// ReplyLine is a Reply as one line, with its values: the caller overwrites it.
// An id of 0 is left out.
func ReplyLine(id uint64, r Reply) []byte {
	refuse, _ := json.Marshal(r.Refuse)
	size := 256 + len(refuse)
	for k, v := range r.Values {
		size += len(k) + len(v) + 8
	}
	// Made large enough at once: growing would leave a copy behind.
	out := append(make([]byte, 0, size), '{')
	if id != 0 {
		out = append(strconv.AppendUint(append(out, `"id":`...), id, 10), ',')
	}
	if r.Refuse != "" {
		return append(append(append(out, `"refuse":`...), refuse...), "}\n"...)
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

// Link is fleetd's end of one `devpod-link attach` in the chat's devpod: its
// standard input and output. Whatever is asked there is asked for this chat, and
// answers go nowhere else. It returns when the pipe breaks or ctx ends, and
// closes both.
func (b *Broker) Link(ctx context.Context, id string, stdin io.WriteCloser, stdout io.ReadCloser) error {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() { _, _ = stdin.Close(), stdout.Close() })
	defer stop()
	dirty := make(chan struct{}, 1)
	dirty <- struct{}{}
	b.mu.Lock()
	c := b.chat(id)
	c.links[dirty] = true
	b.mu.Unlock()

	var wg sync.WaitGroup
	defer func() {
		cancel()
		_, _ = stdin.Close(), stdout.Close()
		wg.Wait()
		b.mu.Lock()
		delete(c.links, dirty)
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
			state := &State{Client: len(c.clients) > 0, Offer: slices.Clone(c.offer), Now: b.now(), Away: c.away}
			if c.wiped < c.wipes {
				state.Wipe = c.wipes
			}
			line, _ := json.Marshal(Down{State: state})
			b.mu.Unlock()
			write(append(line, '\n'))
			writing.Unlock()
		}
	})
	answer := func(ctx context.Context, up Up) {
		a, err := b.ask(ctx, id, up.Kind, up.Name)
		writing.Lock()
		defer writing.Unlock()
		var reply Reply
		if err == nil {
			defer a.values.Wipe()
			b.mu.Lock()
			reply = Reply{Values: a.values, Until: a.until}
			if a.wipes != c.wipes {
				reply = Reply{Refuse: "the person took the access back"}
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
		if err := json.Unmarshal(lines.Bytes(), &up); err != nil || (up.ID == 0) == (up.Wiped == 0) {
			return errors.New("the devpod's program sent a line that is none of ours")
		}
		if up.Wiped != 0 {
			b.confirm(id, c, up.Wiped)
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
