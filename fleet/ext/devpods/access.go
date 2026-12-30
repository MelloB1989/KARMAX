package devpods

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Offer changes what the person allows for this chat, from now on. What was
// handed over before stays in the devpod for its time (see Wipe), but for
// google: when its Set is another, or it is gone, the devpod forgets this chat's
// token at once.
func (h *Chat) Offer(ctx context.Context, access []Offered) error {
	h.mu.Lock()
	h.offer = cloneOffer(access)
	for t := range h.yes {
		if _, ok := h.offered(t); !ok {
			delete(h.yes, t)
		}
	}
	live := h.live
	h.mu.Unlock()
	if !live {
		return nil // the next stream begins with it
	}
	return h.putOffer(ctx, false)
}

// cloneOffer is a copy that the caller's later changes do not reach.
func cloneOffer(access []Offered) []Offered {
	out := slices.Clone(access)
	for i := range out {
		out[i].Set = maps.Clone(out[i].Set)
	}
	return out
}

// offered is the entry for a thing, if there is one. The caller holds mu.
func (h *Chat) offered(t thing) (Offered, bool) {
	for _, o := range h.offer {
		if o.Kind == t.kind && o.Name == t.name {
			return o, true
		}
	}
	return Offered{}, false
}

// putOffer tells fleetd what may be asked for. At a stream's start it goes on
// until fleetd has it: fleetd may not have counted the stream yet, which is a 409.
func (h *Chat) putOffer(ctx context.Context, start bool) error {
	h.offering.Lock()
	defer h.offering.Unlock()
	for n := 0; ; n++ {
		h.mu.Lock()
		o := Offer{Access: append([]Offered{}, h.offer...)}
		var before []string
		for id, cancel := range h.asks {
			if cancel != nil { // an answered one stays, so that it is not answered again
				before = append(before, id)
			}
		}
		h.mu.Unlock()
		var now Access
		err := h.c.call(ctx, "PUT", h.path(PathAccess), o, &now)
		if err == nil {
			for _, id := range before { // those that ended while there was no connection
				if !slices.ContainsFunc(now.Open, func(a Ask) bool { return a.ID == id }) && h.missed(id) {
					h.tell(EventAccessOver, Over{ID: id, How: Gone})
				}
			}
			return nil
		}
		if !start && is(err, http.StatusConflict) {
			return nil // the stream was cut; the next one begins with it
		}
		if !again(err) && !is(err, http.StatusConflict) && !is(err, http.StatusTooManyRequests) {
			return err
		}
		if pause(ctx, n) != nil {
			return err
		}
	}
}

// over takes a request away.
func (h *Chat) over(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cancel := h.asks[id]
	delete(h.asks, id)
	if cancel != nil {
		cancel()
	}
}

// missed takes away a request that fleetd has no more, and says whether the
// client is to be told. One that came on this stream has its end there too,
// with how it ended; the answer to an offer may only have overtaken it.
func (h *Chat) missed(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	cancel := h.asks[id]
	if h.here[id] || cancel == nil {
		return false
	}
	delete(h.asks, id)
	cancel()
	h.here[id] = false
	return true
}

// stale says that an event is about a request that was told as over already,
// and notes the requests that come on this stream.
func (h *Chat) stale(e Event) bool {
	if e.Name != EventAccess && e.Name != EventAccessOver {
		return false
	}
	var o Over // an Ask has its id in the same place
	if json.Unmarshal(e.Data, &o) != nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	came, known := h.here[o.ID]
	if !known && e.Name == EventAccess {
		h.here[o.ID] = true
	}
	return known && !came
}

// asked begins to answer a request, unless it is being answered already: after
// a reconnect fleetd sends the open ones again.
func (h *Chat) asked(ctx context.Context, beside *sync.WaitGroup, a Ask) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.asks[a.ID]; ok || !chatID.MatchString(a.ID) {
		return
	}
	// By this machine's own clock: the two may differ, and fleetd takes no answer that is late.
	ctx, cancel := context.WithTimeout(ctx, AskWait)
	h.asks[a.ID] = cancel
	beside.Go(func() {
		defer cancel()
		done := h.answer(ctx, a)
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.asks[a.ID]; !ok {
			return
		}
		if done {
			h.asks[a.ID] = nil // until fleetd says that it is over: it may be sent once more before
		} else {
			delete(h.asks, a.ID)
		}
	})
}

const (
	notShared = "the person does not share this with the chat"
	changed   = "the person changed what they share meanwhile: ask again"
	saidNo    = "the person said no"
	nobody    = "this needs the person's yes at their keyboard, and nobody can be asked there"
	notHad    = "it could not be had on the person's machine; they were told why"
)

// answer answers one request, and says whether fleetd has an answer now.
func (h *Chat) answer(ctx context.Context, a Ask) bool {
	t := thing{a.Kind, a.Name}
	ans, set, yes := h.values(ctx, a)
	if ctx.Err() != nil {
		return false
	}
	h.mu.Lock()
	if o, ok := h.offered(t); !ok && ans.Refuse == "" || o.Ask && ans.Refuse == "" && yes.IsZero() { // it was changed meanwhile
		ans = Answer{Refuse: notShared}
	} else if ans.Refuse == "" && !maps.Equal(o.Set, set) { // it was made for another offer
		ans = Answer{Refuse: changed}
	}
	h.mu.Unlock()
	if !yes.IsZero() && (ans.Expires == nil || ans.Expires.After(yes)) && ans.Refuse == "" {
		ans.Expires = &yes // a yes is for its hour, and so is what came of it
	}
	for n := 0; ; n++ {
		if ans.Refuse != "" {
			ans = Answer{Refuse: oneLine(ans.Refuse)}
		}
		err := h.c.call(ctx, "POST", h.path(PathAccess+"/"+a.ID), ans, nil)
		switch {
		case err == nil, is(err, http.StatusConflict): // or somebody else's was first, or it is too late
			return true
		case is(err, http.StatusBadRequest) && ans.Refuse == "":
			h.problem(a, fmt.Errorf("the fleet did not take it: %w", err))
			ans = Answer{Refuse: notHad}
			continue
		case !again(err) && !is(err, http.StatusForbidden) && !is(err, http.StatusTooManyRequests):
			h.problem(a, err)
			return false
		}
		// 403 is a stream that was cut: it is open again in a moment.
		if pause(ctx, n) != nil {
			return false
		}
	}
}

// values is the answer to a request, the Set that it was made for, and until
// when the person's yes for it holds, if it needed one. What is shared, and what needs a yes, is this
// client's own list alone, whatever the request says.
func (h *Chat) values(ctx context.Context, a Ask) (Answer, map[string]string, time.Time) {
	t := thing{a.Kind, a.Name}
	h.mu.Lock()
	o, ok := h.offered(t)
	h.mu.Unlock()
	if !ok {
		return Answer{Refuse: notShared}, nil, time.Time{}
	}
	own := o.Set
	if a.Kind == Google && a.Set != nil { // an older fleetd does not say it
		o.Set = maps.Clone(own)
		maps.DeleteFunc(o.Set, func(k, v string) bool { return a.Set[k] != v })
		if len(o.Set) == 0 {
			return Answer{Refuse: notShared}, nil, time.Time{}
		}
	}
	var yes time.Time
	if o.Ask {
		var refuse string
		if yes, refuse = h.allowed(ctx, a, t); refuse != "" {
			return Answer{Refuse: refuse}, nil, time.Time{}
		}
	}
	kind := h.opt.Kinds[a.Kind]
	if kind == nil {
		kind = builtIn[a.Kind]
	}
	if kind == nil {
		h.problem(a, errors.New("this program does not know the kind"))
		return Answer{Refuse: notHad}, nil, yes
	}
	ans, err := kind(ctx, o)
	if err != nil {
		if ctx.Err() == nil {
			h.problem(a, err)
		}
		return Answer{Refuse: notHad}, nil, yes
	}
	return ans, own, yes
}

// allowed has the person's yes, from before or by asking now.
func (h *Chat) allowed(ctx context.Context, a Ask, t thing) (until time.Time, refuse string) {
	if h.confirm.enter(ctx) != nil {
		return until, notHad
	}
	defer h.confirm.leave()
	h.mu.Lock()
	until = h.yes[t]
	h.mu.Unlock()
	if time.Until(until) > time.Minute { // less is no use to a command
		return until, ""
	}
	if h.opt.Confirm == nil {
		return until, nobody
	}
	a.Ask = true
	if !h.opt.Confirm(ctx, a) || ctx.Err() != nil {
		return until, saidNo
	}
	until = time.Now().Add(MostHeld)
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.offered(t); !ok {
		return until, notShared
	}
	h.yes[t] = until
	return until, ""
}

// problem tells the person why, and gives a program the error itself.
func (h *Chat) problem(a Ask, why error) {
	what := a.Kind
	if a.Name != "" {
		what += " " + a.Name
	}
	b, _ := json.Marshal(Problem{"the chat asked for " + what + ": " + why.Error()}) // a string: it never fails
	h.pass(Event{Name: EventProblem, Data: b, Err: why})
}

// oneLine is a reason as the model may read it: one line of at most 200 bytes.
func oneLine(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "")
	}
	if s == "" {
		s = notHad
	}
	return s
}
