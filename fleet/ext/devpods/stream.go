package devpods

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// Event is one event of a chat's stream, as fleetd sent it (docs/FLEET-CHAT-API.md,
// docs/DEVPODS.md), or one of the package's own, below.
type Event struct {
	Name string
	Data json.RawMessage
	// Err, for an EventProblem of a request, is why it failed, as the Kind gave
	// it: for errors.Is and errors.As. It is nil in every other event.
	Err error `json:"-"`
}

// The package's own events.
const (
	EventOnline  = "online"  // {}: the stream is open
	EventOffline = "offline" // Problem: it was cut, and is opened again by itself
	EventProblem = "problem" // Problem: something the person should know
)

// Problem is what went wrong, in words for the person. No value is in it.
type Problem struct {
	Text string `json:"text"`
}

// Status is the data of the stream's event "status".
type Status struct {
	Status string `json:"status"`
	Why    string `json:"why,omitempty"`
	Place  int    `json:"place,omitempty"`
	Devpod *State `json:"devpod,omitempty"`
}

var errOver = errors.New("over")

// Stream gives the chat's events to told, one at a time, until ctx ends, fleetd
// refuses it, or the chat has ended, which is nil. When the connection is lost
// it opens another and goes on behind the last event. While it runs it also
// answers requests for access, saves each backup, and resumes the chat from it
// when a message waits for that. told should return soon. One at a time.
func (h *Chat) Stream(ctx context.Context, told func(Event)) error {
	h.mu.Lock()
	if h.told != nil {
		h.mu.Unlock()
		return errors.New("this chat's stream is open already")
	}
	h.told = told
	h.mu.Unlock()
	var beside sync.WaitGroup // what goes on over a lost connection
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		beside.Wait()
		h.mu.Lock()
		h.told = nil
		clear(h.asks)
		h.mu.Unlock()
	}()
	for n, said := 0, false; ; n++ {
		opened, err := h.connect(ctx, &beside)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err == errOver:
			return nil
		case !again(err) && !is(err, http.StatusTooManyRequests) && !is(err, http.StatusConflict):
			return err
		}
		if opened {
			n, said = 0, false
		}
		if !said {
			h.tell(EventOffline, Problem{err.Error()})
			said = true
		}
		if pause(ctx, n) != nil {
			return ctx.Err()
		}
	}
}

// connect opens the stream once and reads it to its end.
func (h *Chat) connect(all context.Context, beside *sync.WaitGroup) (opened bool, err error) {
	ctx, touch, cancel := h.c.stall(all)
	var offer sync.WaitGroup
	defer func() {
		h.mu.Lock()
		h.live = false
		h.mu.Unlock()
		cancel()
		offer.Wait()
	}()
	q := url.Values{"access": {"1"}}
	h.mu.Lock()
	h.here = map[string]bool{}
	if h.cursor != "" {
		q.Set("after", h.cursor)
	}
	h.mu.Unlock()
	res, err := h.c.request(ctx, "GET", h.path("/stream?"+q.Encode()), nil, 0, map[string]string{"Accept": "text/event-stream"})
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	h.mu.Lock()
	h.live = true
	h.mu.Unlock()
	h.tell(EventOnline, struct{}{})
	offer.Go(func() {
		if err := h.putOffer(ctx, true); err != nil && ctx.Err() == nil {
			h.tell(EventProblem, Problem{"what you share could not be told to the fleet: " + err.Error()})
		}
	})
	r := bufio.NewReader(touching{res.Body, touch})
	for {
		id, e, err := readEvent(r)
		if err != nil {
			return true, fmt.Errorf("the connection was lost: %w", err)
		}
		if h.stale(e) {
			continue
		}
		over := h.take(all, beside, e)
		h.pass(e)
		if id != "" { // only now: an event that was cut is sent again
			h.mu.Lock()
			h.cursor = id
			h.mu.Unlock()
		}
		if over {
			return true, errOver
		}
	}
}

// take does what an event asks of the client, and says whether it is the last one.
func (h *Chat) take(ctx context.Context, beside *sync.WaitGroup, e Event) (over bool) {
	switch e.Name {
	case EventAccess:
		var a Ask
		if json.Unmarshal(e.Data, &a) == nil && a.ID != "" {
			h.asked(ctx, beside, a)
		}
	case EventAccessOver:
		var o Over
		if json.Unmarshal(e.Data, &o) == nil {
			h.over(o.ID)
		}
	case EventBackup:
		var b Backup
		if h.opt.Dir != "" && json.Unmarshal(e.Data, &b) == nil {
			beside.Go(func() { h.save(ctx, b) })
		}
	case "status":
		var s Status
		if json.Unmarshal(e.Data, &s) != nil {
			return false
		}
		if s.Status == "ended" {
			return true
		}
		if s.Devpod == nil {
			return false
		}
		h.mu.Lock()
		if s.Devpod.State != Lost {
			h.fresh = false
		}
		waits := s.Devpod.State == Lost && !h.fresh && (s.Status == "queued" || s.Status == "paused" || s.Status == "starting")
		h.mu.Unlock()
		if waits { // the devpod went in the moment in which the message was sent
			beside.Go(func() {
				if err := h.Resume(ctx, false); err != nil && ctx.Err() == nil {
					h.tell(EventProblem, Problem{"a message waits: " + err.Error()})
				}
			})
		}
	}
	return false
}

// readEvent reads one whole event; one without its end is an error.
func readEvent(r *bufio.Reader) (id string, e Event, err error) {
	var data []byte
	size := 0
	for {
		var line []byte
		for {
			part, err := r.ReadSlice('\n')
			line = append(line, part...)
			if size += len(part); size > mostAnswer {
				return "", Event{}, errors.New("an event is too long")
			}
			if err == nil {
				break
			}
			if err != bufio.ErrBufferFull {
				return "", Event{}, err
			}
		}
		line = bytes.TrimRight(line, "\r\n")
		if len(line) == 0 {
			if e.Name == "" && data == nil {
				id, size = "", 0
				continue
			}
			e.Data = data
			return id, e, nil
		}
		name, value, _ := strings.Cut(string(line), ":")
		value = strings.TrimPrefix(value, " ")
		switch name {
		case "id":
			id = value
		case "event":
			e.Name = value
		case "data":
			if data != nil {
				data = append(data, '\n')
			}
			data = append(data, value...)
		}
	}
}
