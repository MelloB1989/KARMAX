package lan

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// AskEvery is how often Tailscale is asked about a device at most.
const AskEvery = 30 * time.Second

// ProofLasts is how long a device's last proof lets it in while Tailscale
// does not answer.
const ProofLasts = 7 * 24 * time.Hour

// ErrNoDevice is Ask's answer when Tailscale says there is no such device.
var ErrNoDevice = errors.New("Tailscale has no such device")

// ErrRefused is Check's error for a device that may not come in.
var ErrRefused = errors.New("this device's key is not good")

// Said is what Tailscale said about a device.
type Said int

const (
	// Still is that the device is still its login's, untagged.
	Still Said = iota
	// Gone is that the device is gone, tagged or another login's.
	Gone
	// Unknown is that Tailscale did not answer.
	Unknown
)

// Prover checks with Tailscale that a device whose key is given in is still
// the same person's untagged device.
type Prover struct {
	// Store is the keys given in; a device found gone loses its key here.
	Store *Store
	// Ask asks Tailscale about device: its login and whether it is tagged.
	// ErrNoDevice is that there is no such device; any other error is that
	// Tailscale did not answer.
	Ask func(ctx context.Context, device string) (login string, tagged bool, err error)
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu   sync.Mutex
	asks map[string]*answer
}

// answer is Tailscale's answer about a device, at the time it was asked.
type answer struct {
	done   chan struct{}
	at     time.Time
	login  string
	tagged bool
	err    error
}

// maxAsks is how many answers the prover keeps before it forgets old ones.
// clockSlack is how far ahead of now a proof may be and still count: a
// proof later than that was written by a clock that was wrong, and is stale.
const clockSlack = time.Minute

const maxAsks = 1024

// Check tells whether d may come in: nil, or an error that wraps
// ErrRefused (or the context's error). Tailscale is asked about d at most
// every AskEvery; while it does not answer, d's last proof counts for
// ProofLasts. A device that is gone, tagged or another login's loses its
// key at once.
func (p *Prover) Check(ctx context.Context, d Device) error {
	cur, ok := p.Store.Get(d.ID)
	if !ok || cur.Key != d.Key {
		return fmt.Errorf("%w: it is no longer given in", ErrRefused)
	}
	a, fresh, err := p.answer(ctx, d.ID)
	if err != nil {
		return err
	}
	if fresh && a.err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	switch said, why := judge(d, a); said {
	case Still:
		if fresh {
			_ = p.Store.Proved(d.ID, a.at)
		}
		return nil
	case Gone:
		_ = p.Store.drop(d.ID, d.Key)
		return fmt.Errorf("%w: %s", ErrRefused, why)
	}
	if cur.Proved.After(d.Proved) {
		d.Proved = cur.Proved
	}
	if d.Proved.After(p.now().Add(clockSlack)) { // written while the clock was ahead: no proof at all
		return fmt.Errorf("%w: the device's last proof is later than now", ErrRefused)
	}
	if p.now().Sub(d.Proved) < ProofLasts {
		return nil
	}
	return fmt.Errorf("%w: Tailscale does not answer and the device's last proof is older than %v", ErrRefused, ProofLasts)
}

// judge is what an answer says about d, and why when it is not Still.
func judge(d Device, a *answer) (Said, string) {
	switch {
	case errors.Is(a.err, ErrNoDevice):
		return Gone, "the device is gone from the tailnet"
	case a.err != nil:
		return Unknown, ""
	case a.tagged:
		return Gone, "the device is tagged"
	case a.login != d.Login:
		return Gone, "the device is another person's now"
	}
	return Still, ""
}

// answer is Tailscale's answer about device: the last one when it is less
// than AskEvery old, else a new one, shared by every caller that waits for
// it. fresh tells that this call asked.
func (p *Prover) answer(ctx context.Context, device string) (a *answer, fresh bool, err error) {
	now := p.now()
	p.mu.Lock()
	if p.asks == nil {
		p.asks = map[string]*answer{}
	}
	if a = p.asks[device]; a != nil {
		select {
		case <-a.done:
			if now.Sub(a.at) < AskEvery && !now.Before(a.at) {
				p.mu.Unlock()
				return a, false, nil
			}
		default:
			p.mu.Unlock()
			select {
			case <-a.done:
				return a, false, nil
			case <-ctx.Done():
				return nil, false, ctx.Err()
			}
		}
	}
	if len(p.asks) >= maxAsks {
		p.forget(now)
	}
	a = &answer{done: make(chan struct{}), at: now}
	p.asks[device] = a
	p.mu.Unlock()

	a.login, a.tagged, a.err = p.Ask(ctx, device)
	if a.err != nil && ctx.Err() != nil {
		// A caller that gave up is not Tailscale's silence: ask again next time.
		p.mu.Lock()
		if p.asks[device] == a {
			delete(p.asks, device)
		}
		p.mu.Unlock()
	}
	close(a.done)
	return a, true, nil
}

// forget drops answers older than AskEvery; p.mu is held.
func (p *Prover) forget(now time.Time) {
	for dev, a := range p.asks {
		select {
		case <-a.done:
			if now.Sub(a.at) >= AskEvery {
				delete(p.asks, dev)
			}
		default:
		}
	}
}

func (p *Prover) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}
