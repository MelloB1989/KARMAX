// Package jevgate is the one way to the decision model's paid API.
//
// The account is shared by everything KARMAX asks it. One use that asks too
// often, or goes on asking an account that is empty, takes the model away from
// all the others. So every call of the process passes here: it is counted by
// day and by use, it is stopped when the account refuses or the model is down,
// and, once KARMAX_JEV_DAILY is set, when the day's share of its use is gone.
//
// The counts are in the database, so a restart does not start them again and a
// second process is counted with the first.
package jevgate

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Use is what a call is for.
type Use string

const (
	// Approval: is a proposal on the operator's hard floor?
	Approval Use = "approvals"
	// Screening: what to do with an event, before a turn is spent on it.
	Screening Use = "screening"
	// Decision: a loop, a task or a call asks something. The default.
	Decision Use = "decisions"
	// Routing: which piece of work an event belongs to.
	Routing Use = "routing"
	// Capture: is something worth remembering?
	Capture Use = "capture"
)

// share is how much of the day a use may have. It stops at own of the limit,
// and also once everything together has come to all of it. The second is what
// ranks them: the later a use stops, the more is left for it whatever the
// others do. The last tenth is there for approvals alone.
type share struct{ own, all float64 }

var shares = map[Use]share{
	Approval:  {1, 1},
	Screening: {.90, .90},
	Decision:  {.50, .80},
	Routing:   {.25, .60},
	Capture:   {.15, .50},
}

// Limits are what a day (UTC) may come to; 0 is no limit.
type Limits struct {
	None   bool  `json:"none,omitempty"` // no call at all
	Calls  int64 `json:"calls,omitempty"`
	Tokens int64 `json:"tokens,omitempty"`
}

func (l Limits) set() bool { return l.None || l.Calls > 0 || l.Tokens > 0 }

// LimitsFromEnv reads KARMAX_JEV_DAILY: "5000" calls, "5000,20000000" calls and
// tokens, or ",20000000" tokens only. Unset is no limit, and 0 allows no call.
// What cannot be read is an error, and allows none either: whoever wrote it
// wanted a limit.
func LimitsFromEnv() (l Limits, err error) {
	v := strings.TrimSpace(os.Getenv("KARMAX_JEV_DAILY"))
	if v == "" {
		return l, nil
	}
	bad := fmt.Errorf("KARMAX_JEV_DAILY is %q; write how many calls a day, or calls,tokens (0 for none), or leave it unset for no limit", v)
	calls, tokens, both := strings.Cut(v, ",")
	if both && strings.TrimSpace(calls+tokens) == "" {
		return Limits{None: true}, bad
	}
	for _, f := range []struct {
		s  string
		to *int64
	}{{calls, &l.Calls}, {tokens, &l.Tokens}} {
		if f.s = strings.TrimSpace(f.s); f.s == "" {
			continue
		}
		n, err := strconv.ParseInt(strings.ReplaceAll(f.s, "_", ""), 10, 64)
		if err != nil || n < 0 {
			return Limits{None: true}, bad
		}
		*f.to, l.None = n, l.None || n == 0
	}
	return l, nil
}

// Why a call was not made. None of them was paid for.
var (
	ErrPaused = errors.New("jevgate: the decision model is down; not asked again yet")
	ErrLimit  = errors.New("jevgate: this use has had its share of the day's calls")
	// ErrUncounted: the count could not be kept, and a limit that is not
	// counted is no limit.
	ErrUncounted = errors.New("jevgate: the call could not be counted")
)

const (
	tripAfter    = 3                // failures in a row that count as down
	pauseFirst   = 30 * time.Second // then doubled with each probe that fails
	pauseLongest = 5 * time.Minute
	pauseRefused = 5 * time.Minute
)

type Options struct {
	Limits Limits
	// Tell is told once when the account is refused, or the model has not
	// answered for an hour, and once when it is over. An error makes it be
	// told again later. It must not need the model.
	Tell func(ctx context.Context, o Outage) error
	// Heard gets the result of every call that was made.
	Heard func(err error)
	Now   func() time.Time
	Log   *zap.Logger
}

// Gate is safe for concurrent use. A nil Gate lets everything through.
type Gate struct {
	st *store.Store // nil: nothing is counted or remembered
	o  Options

	mu       sync.Mutex
	until    time.Time        // no calls before this
	failures int              // in a row
	since    time.Time        // of the first of them
	denied   bool             // no credits, or the key was refused
	pauses   int              // begun or made longer so far
	missed   []store.JevSpend // calls that could not be counted yet

	outage sync.Mutex // guards what is stored of an outage
}

func New(st *store.Store, o Options) *Gate {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = zap.NewNop()
	}
	g := &Gate{st: st, o: o}
	// An outage that began before a restart goes on after it.
	if was, err := g.stored(); err == nil && !was.Since.IsZero() && was.Until.IsZero() {
		g.since, g.denied = was.Since, was.Reason != NoAnswers
		if !g.denied {
			g.failures = tripAfter
		}
	}
	return g
}

type ctxKey struct{}

type purpose struct {
	use     Use
	ceiling int64
}

// For marks what the calls made under ctx are for. ceiling is how many calls
// of that use a day may have come to for this one still to be made, 0 for no
// more than its share; it holds without KARMAX_JEV_DAILY too.
func For(ctx context.Context, use Use, ceiling int64) context.Context {
	return context.WithValue(ctx, ctxKey{}, purpose{use, ceiling})
}

func purposeOf(ctx context.Context) purpose {
	if p, ok := ctx.Value(ctxKey{}).(purpose); ok {
		return p
	}
	return purpose{use: Decision}
}

// Pass is one call that may be made. Done must follow it.
type Pass struct {
	g      *Gate
	day    string
	use    Use
	tokens int64 // set aside for it
	booked bool  // how it went is counted
	pauses int   // of the gate, when it was let through
}

// Enter lets one HTTP request through, or says why not. tokens is about what
// it will cost; the answer corrects it.
func (g *Gate) Enter(ctx context.Context, tokens int64) (*Pass, error) {
	if g == nil {
		return nil, nil
	}
	// While the model is down, the call that gets through is the probe, and it
	// keeps the others out until its answer is known.
	g.mu.Lock()
	was := g.until
	if g.o.Now().Before(was) {
		g.mu.Unlock()
		return nil, ErrPaused
	}
	if g.broken() {
		g.until = g.o.Now().Add(g.pause())
	}
	pauses := g.pauses
	g.mu.Unlock()

	p := purposeOf(ctx)
	pass := &Pass{g: g, pauses: pauses, day: day(g.o.Now()), use: p.use, tokens: tokens}
	if err := g.spend(pass, p); err != nil {
		g.mu.Lock()
		if g.broken() {
			g.until = was // it was no probe
		}
		g.mu.Unlock()
		return nil, err
	}
	return pass, nil
}

func day(t time.Time) string { return t.UTC().Format("2006-01-02") }

// spend counts the call if its use may have it: one transaction, which fails
// when another process wrote since it read.
func (g *Gate) spend(p *Pass, why purpose) error {
	if g.st == nil {
		return nil
	}
	one := store.JevSpend{Day: p.day, Use: string(p.use), Calls: 1, Tokens: p.tokens}
	missed := g.takeMissed()
	err := g.tx(func(t *store.WorkTx) error {
		rows, err := t.JevSpend(p.day)
		if err != nil {
			return err
		}
		var own, all store.JevSpend
		for _, r := range rows {
			if r.Day != p.day {
				continue // a clock that went back
			}
			all.Calls, all.Tokens = all.Calls+r.Calls, all.Tokens+r.Tokens
			if r.Use == string(p.use) {
				own = r
			}
		}
		if !g.o.Limits.allows(p, own, all) || why.ceiling > 0 && own.Calls >= why.ceiling {
			return ErrLimit
		}
		for _, m := range append(missed[:len(missed):len(missed)], one) {
			if err := t.AddJevSpend(m); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		g.miss(missed...)
	}
	switch {
	case err == nil, errors.Is(err, ErrLimit):
		return err
	case g.o.Limits.set() || why.ceiling > 0:
		return fmt.Errorf("%w: %w", ErrUncounted, err)
	}
	// Nothing depends on the count but the report, and events must not wait
	// for a database: made up for with the next call that is counted.
	g.miss(one)
	return nil
}

func (l Limits) allows(p *Pass, own, all store.JevSpend) bool {
	if l.None {
		return false
	}
	s, ok := shares[p.use]
	if !ok {
		s = shares[Capture]
	}
	under := func(limit, own, all, more int64) bool {
		return limit <= 0 || float64(own+more) <= s.own*float64(limit) && float64(all+more) <= s.all*float64(limit)
	}
	return under(l.Calls, own.Calls, all.Calls, 1) && under(l.Tokens, own.Tokens, all.Tokens, p.tokens)
}

// tx tries a short transaction a few times: another process may be writing.
func (g *Gate) tx(f func(*store.WorkTx) error) (err error) {
	for try := range 5 {
		if try > 0 {
			time.Sleep(time.Duration(5+rand.IntN(20*try)) * time.Millisecond)
		}
		if err = g.st.WorkTx(f); err == nil || errors.Is(err, ErrLimit) {
			return err
		}
	}
	return err
}

// takeMissed is what is still to be counted, to be given back if it is not.
func (g *Gate) takeMissed() []store.JevSpend {
	g.mu.Lock()
	defer g.mu.Unlock()
	m := g.missed
	g.missed = nil
	return m
}

func (g *Gate) miss(ms ...store.JevSpend) {
	g.mu.Lock()
	defer g.mu.Unlock()
next:
	for _, m := range ms {
		for i := range g.missed {
			if o := &g.missed[i]; o.Day == m.Day && o.Use == m.Use {
				o.Calls, o.Failed, o.Tokens = o.Calls+m.Calls, o.Failed+m.Failed, o.Tokens+m.Tokens
				continue next
			}
		}
		g.missed = append(g.missed, m)
	}
}

// Done says how the call went. usage is nil when there was no answer. cancelled
// is a caller that went away, which says nothing about the model; a caller
// whose time ran out waited for it in vain, and that is a failure.
func (p *Pass) Done(ctx context.Context, usage *jev.Usage, err error, cancelled bool) {
	if p == nil {
		return
	}
	p.book(usage, err)
	g := p.g
	if cancelled {
		return
	}
	// A question the API cannot read is the caller's fault, not an outage.
	if errors.Is(err, jev.ErrInvalidRequest) || errors.Is(err, jev.ErrInvalidQuestion) {
		return
	}
	if g.o.Heard != nil {
		g.o.Heard(err)
	}
	if err == nil {
		if g.answered() {
			g.changed(ctx, "", time.Time{})
		}
		return
	}
	reason, since, news := g.failed(err, p.pauses)
	if news {
		if reason != NoAnswers {
			// A warning: Heard and Tell are what makes a fault of it.
			g.o.Log.Warn("the decision model refuses the account; KARMAX goes on without its judgement", zap.Error(err))
		} else {
			g.o.Log.Warn("the decision model is not answering; asked again now and then", zap.Error(err))
		}
		g.changed(ctx, reason, since)
	}
}

// book corrects the count by how the request went, once.
func (p *Pass) book(usage *jev.Usage, err error) {
	if p.booked {
		return
	}
	p.booked = true
	g := p.g
	fix := store.JevSpend{Day: p.day, Use: string(p.use)}
	var api *jev.APIError
	switch {
	case err == nil && usage != nil:
		fix.Tokens = int64(usage.InputTokens+usage.OutputTokens) - p.tokens
	case errors.As(err, &api):
		fix.Failed, fix.Tokens = 1, -p.tokens // refused, so not billed
	case err != nil:
		fix.Failed = 1 // it may have been answered and billed
	}
	if g.st != nil && (fix.Failed != 0 || fix.Tokens != 0) {
		if err := g.tx(func(t *store.WorkTx) error {
			if _, err := t.JevSpend(p.day); err != nil {
				return err
			}
			return t.AddJevSpend(fix)
		}); err != nil {
			g.miss(fix)
		}
	}
}

// retries is how many more tries a use has at one answer. An event nobody
// screened costs a whole turn, and an approval nobody checked waits for a
// person; routing asks again later, and capture can do without.
var retries = map[Use]int{Approval: 2, Screening: 2, Decision: 2}

// firstRetry is about the pause before the first of them; the next is longer.
const firstRetry = 250 * time.Millisecond

// Retry says whether a request that failed is worth another try, and after what
// pause; tried is how many there were. The try is a request like any other: it
// passes Enter, which counts it. Until Done, a failure is no sign of an outage.
// While there is one, a single probe is enough.
func (p *Pass) Retry(err error, tried int) (time.Duration, bool) {
	if p == nil || err == nil || tried > retries[p.use] {
		return 0, false
	}
	pause := firstRetry << (2 * (tried - 1))
	pause += rand.N(pause / 4)
	var api *jev.APIError
	var net *url.Error
	switch {
	case errors.As(err, &api):
		if s := api.StatusCode; s < 500 && s != http.StatusTooManyRequests && s != http.StatusRequestTimeout {
			return 0, false
		}
		pause = max(pause, api.RetryAfter)
	case !errors.As(err, &net): // there was an answer, and it was no use
		return 0, false
	}
	p.g.mu.Lock()
	broken := p.g.broken()
	p.g.mu.Unlock()
	if broken {
		return 0, false
	}
	p.book(nil, err)
	return pause, true
}

func (g *Gate) broken() bool { return g.denied || g.failures >= tripAfter }

func (g *Gate) pause() time.Duration {
	if g.denied {
		return pauseRefused
	}
	return min(pauseFirst<<min(max(g.failures-tripAfter, 0), 10), pauseLongest)
}

// failed notes a failure, and whether it is news: the first refusal, or the
// failure that makes it an outage. pauses is how many there had been when the
// call was let through: one from before the present pause says nothing new.
func (g *Gate) failed(err error, pauses int) (reason string, since time.Time, news bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	reason = NoAnswers
	if why := refusal(err); why != "" {
		reason, news = why, !g.denied
		if news {
			g.since = g.o.Now()
		}
		g.denied = true
	}
	if g.broken() && pauses != g.pauses && !news {
		return reason, g.since, false
	}
	if g.failures == 0 && !g.denied {
		g.since = g.o.Now()
	}
	g.failures++
	news = news || !g.denied && g.failures == tripAfter
	if g.broken() {
		g.until = g.o.Now().Add(g.pause())
		g.pauses++
	}
	return reason, g.since, news
}

// answered notes a success, and whether it ended an outage.
func (g *Gate) answered() (restored bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	restored = g.broken()
	g.denied, g.failures, g.until, g.since = false, 0, time.Time{}, time.Time{}
	return restored
}

// Open reports whether a call would be let through now, its share apart.
func (g *Gate) Open() bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.o.Now().Before(g.until)
}

// refusal is why the account is refused, "" when the failure is another.
// Waiting does not mend these, unlike a timeout.
func refusal(err error) string {
	var api *jev.APIError
	if errors.As(err, &api) {
		switch api.StatusCode {
		case http.StatusPaymentRequired:
			return NoCredits
		case http.StatusUnauthorized, http.StatusForbidden:
			return BadKey
		}
	}
	if errors.Is(err, jev.ErrUnauthorized) {
		return BadKey
	}
	return ""
}

// Status is what the gate has seen, for doctor and the API.
type Status struct {
	Limits Limits           `json:"limits"`
	Shares map[Use]float64  `json:"shares"` // of the limit, at most
	Outage *Outage          `json:"outage,omitempty"`
	Spend  []store.JevSpend `json:"spend"` // newest day first
	Today  string           `json:"today"`
}

// Status covers the last days, today included.
func (g *Gate) Status(days int) (Status, error) {
	now := g.o.Now()
	s := Status{Limits: g.o.Limits, Shares: map[Use]float64{}, Spend: []store.JevSpend{}, Today: day(now)}
	for u, sh := range shares {
		s.Shares[u] = sh.own
	}
	if o, err := g.stored(); err == nil && !o.Since.IsZero() && o.Until.IsZero() {
		s.Outage = &o.Outage
	}
	err := g.st.WorkRead(func(t *store.WorkTx) error {
		rows, err := t.JevSpend(day(now.AddDate(0, 0, 1-max(days, 1))))
		s.Spend = append(s.Spend, rows...)
		return err
	})
	return s, err
}
