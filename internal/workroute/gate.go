package workroute

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// gate stops calls to a model that is not answering, and lets one through now
// and then to see whether it is back.
type gate struct {
	now func() time.Time

	mu       sync.Mutex
	until    time.Time // no calls before this
	failures int       // in a row
	denied   bool      // no credits, or the key was refused
}

func (g *gate) broken() bool { return g.denied || g.failures >= failTrip }

func (g *gate) pause() time.Duration {
	if g.denied {
		return pauseDenied
	}
	return pauseFailing
}

// open reports whether a call would be let through, without taking the turn.
func (g *gate) open() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.now().Before(g.until)
}

// enter lets a call through. While the model is down the one that gets
// through is the probe, and it keeps the others out until it is back.
func (g *gate) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.now().Before(g.until) {
		return false
	}
	if g.broken() {
		g.until = g.now().Add(g.pause())
	}
	return true
}

// failed notes a failure, and whether it is the first refusal of this outage.
func (g *gate) failed(denied bool) (refused bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	refused = denied && !g.denied
	g.denied = g.denied || denied
	g.failures++
	if g.broken() {
		g.until = g.now().Add(g.pause())
	}
	return refused
}

// answered notes a success, and whether it ended a refusal.
func (g *gate) answered() (restored bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	restored = g.denied
	g.denied, g.failures, g.until = false, 0, time.Time{}
	return restored
}

// refusal: the account has no credits or the key is not accepted. Waiting does
// not mend that, unlike a timeout.
func refusal(err error) bool {
	var api *jev.APIError
	if errors.As(err, &api) {
		switch api.StatusCode {
		case http.StatusPaymentRequired, http.StatusUnauthorized, http.StatusForbidden:
			return true
		}
	}
	return errors.Is(err, jev.ErrUnauthorized)
}

// What an outage says of itself.
const (
	NoCredits = "the account has no credits left"
	BadKey    = "the key is not accepted"
)

// whyRefused is said to a person, so it is not the provider's raw answer.
func whyRefused(err error) string {
	var api *jev.APIError
	if errors.As(err, &api) && api.StatusCode == http.StatusPaymentRequired {
		return NoCredits
	}
	return BadKey
}

// consult asks once if the gate and the day's limit allow it. A non-empty
// reason is why there is no answer.
func (r *Router) consult(ctx context.Context, st askState, qs loopkit.Questions, n, limit int) (answer, string) {
	if r.o.Decide == nil || !r.gate.open() {
		return answer{}, ReasonNoAnswer
	}
	if !r.spend(limit) {
		return answer{}, ReasonLimit
	}
	if !r.gate.enter() {
		return answer{}, ReasonNoAnswer
	}
	a, err := r.ask(ctx, st, qs, n)
	switch {
	case err == nil:
		if r.gate.answered() {
			r.changed(ctx, "")
		}
		return a, ""
	case ctx.Err() != nil:
		return answer{}, ReasonNoAnswer
	case errors.Is(err, errUnusable), errors.Is(err, jev.ErrInvalidRequest), errors.Is(err, jev.ErrInvalidQuestion):
		r.log.Warn("work: the model could not answer the question", zap.Error(err))
		return answer{}, ReasonUnusable
	}
	denied := refusal(err)
	if r.gate.failed(denied) {
		r.log.Error("work: the decision model refuses the account; routing goes by facts until it is mended", zap.Error(err))
		r.changed(ctx, whyRefused(err))
	} else {
		r.log.Debug("work: no answer from the decision model", zap.Error(err))
	}
	return answer{}, ReasonNoAnswer
}

const (
	callsGroup   = "workroute.calls"
	refusedGroup = "workroute"
	refusedKey   = "refused" // set while the account is refused
)

// spend counts one call against the day's limit. The count outlives a restart.
// If it cannot be kept, no call is made: the limit protects a shared account.
func (r *Router) spend(limit int) bool {
	r.spending.Lock()
	defer r.spending.Unlock()
	day := r.o.Now().UTC().Format("2006-01-02")
	v, _, err := r.st.KVGet(callsGroup, day)
	n, _ := strconv.Atoi(v)
	if err == nil && n < limit {
		err = r.st.KVSet(callsGroup, day, strconv.Itoa(n+1), 72*time.Hour)
		if n+1 == CallsPerDay {
			r.log.Warn("work: the day's calls are used up; routing goes by facts until midnight UTC", zap.Int("calls", n+1))
		}
		return err == nil
	}
	return false
}

// Outage is the model refusing the account: no credits, or a key it does not
// accept. Only a person can mend that. Until is zero while it lasts.
type Outage struct {
	Since, Until time.Time
	Reason       string
}

// refused is an outage as stored, with whether its start was told.
type refused struct {
	Outage
	Told bool
}

// changed notes that an outage began (reason) or ended (""), and tells.
func (r *Router) changed(ctx context.Context, reason string) {
	r.outage.Lock()
	defer r.outage.Unlock()
	o, err := r.refused()
	if err == nil {
		switch now := r.o.Now(); {
		case reason == "" && (o.Since.IsZero() || !o.Told):
			// Nobody heard of it, so nobody waits to hear that it is over.
			err = r.st.KVDelete(refusedGroup, refusedKey)
		case reason == "":
			o.Until = now
			err = r.keepRefused(o)
		case o.Since.IsZero():
			err = r.keepRefused(refused{Outage: Outage{Since: now, Reason: reason}})
		default:
			o.Until, o.Reason = time.Time{}, reason // back before its end was told
			err = r.keepRefused(o)
		}
	}
	if err == nil {
		err = r.tell(ctx)
	}
	if err != nil {
		r.log.Warn("work: the outage of the decision model could not be told yet", zap.Error(err))
	}
}

// Notify tells of an outage what could not be told before. Cheap when there is
// nothing to tell.
func (r *Router) Notify(ctx context.Context) error {
	r.outage.Lock()
	defer r.outage.Unlock()
	return r.tell(ctx)
}

func (r *Router) tell(ctx context.Context) error {
	o, err := r.refused()
	if err != nil || o.Since.IsZero() || o.Told && o.Until.IsZero() {
		return err
	}
	if r.o.Tell != nil {
		if err := r.o.Tell(ctx, o.Outage); err != nil {
			return err
		}
	}
	if !o.Until.IsZero() {
		return r.st.KVDelete(refusedGroup, refusedKey)
	}
	o.Told = true
	return r.keepRefused(o)
}

func (r *Router) refused() (o refused, err error) {
	v, found, err := r.st.KVGet(refusedGroup, refusedKey)
	if err == nil && found {
		err = json.Unmarshal([]byte(v), &o)
	}
	return o, err
}

func (r *Router) keepRefused(o refused) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return r.st.KVSet(refusedGroup, refusedKey, string(b), 0)
}
