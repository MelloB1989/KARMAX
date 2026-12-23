package workroute

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/work"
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
			r.fault(ctx, "answering again")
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
		r.fault(ctx, "")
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

// SelfAccount is the arrival of KARMAX's own faults, for the boundary map.
var SelfAccount = work.AccountKey("karmax", "self")

// fault keeps one item for the model refusing the account, however often and
// for however long it does. outcome says that it is over.
func (r *Router) fault(ctx context.Context, outcome string) {
	now := r.o.Now()
	var err error
	if outcome == "" {
		err = r.st.KVSet(refusedGroup, refusedKey, "1", 0)
	} else {
		err = r.st.KVDelete(refusedGroup, refusedKey)
	}
	if err != nil {
		r.log.Warn("work: could not note the state of the decision model", zap.Error(err))
	}
	ev := work.Event{ID: "fault:decision-model:" + strconv.FormatInt(now.UnixMilli(), 10), At: now, Kind: work.KindFault,
		Title: "The decision model refuses the account: no credits, or the key is not accepted", What: "decision model refused",
		Severity: "urgent", Outcome: outcome, Arrival: work.Arrival{Accounts: []string{SelfAccount}},
		Refs: []work.Ref{{Kind: work.RefAlarm, Key: "karmax/decision-model/refused"}}}
	if outcome != "" {
		ev.ID, ev.What = ev.ID+":over", "decision model "+outcome
	}
	p, err := r.svc.Attach(ctx, ev)
	if err == nil && p.How == work.Unmatched && outcome == "" {
		_, err = r.svc.Create(ctx, ev, nil)
	}
	if err != nil {
		r.log.Warn("work: could not record the fault", zap.Error(err))
	}
}
