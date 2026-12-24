package circle

import (
	"context"
	"sync"
	"time"
)

// Pool keeps the sessions of other circles few: at most Max alive, each closed
// after Idle without a turn, and resumed by its id when its circle speaks
// again. A turn that finds Max alive and every one of them busy waits for one
// to finish; it is never dropped.
type Pool struct {
	Max   int
	Idle  time.Duration
	Now   func() time.Time
	Close func(key string) // ends a session's process; its record is kept

	mu   sync.Mutex
	live map[string]*pooled
	free chan struct{} // signalled whenever a turn ends or a session closes
}

type pooled struct {
	last time.Time
	busy int
}

// DefaultMax and DefaultIdle are the pool's defaults.
const (
	DefaultMax  = 4
	DefaultIdle = 30 * time.Minute
)

func (p *Pool) init() {
	if p.live == nil {
		p.live, p.free = map[string]*pooled{}, make(chan struct{}, 1)
	}
	if p.Max <= 0 {
		p.Max = DefaultMax
	}
	if p.Idle <= 0 {
		p.Idle = DefaultIdle
	}
	if p.Now == nil {
		p.Now = time.Now
	}
}

// Take is a turn's place in key's session. The session is alive, or there is
// room for it, before Take returns; it waits while every session alive is in
// a turn, and gives up only when ctx does. done ends the turn.
func (p *Pool) Take(ctx context.Context, key string) (done func(), err error) {
	for {
		p.mu.Lock()
		p.init()
		if e, ok := p.live[key]; ok || len(p.live) < p.Max {
			if !ok {
				e = &pooled{}
				p.live[key] = e
			}
			e.busy++
			e.last = p.Now()
			p.mu.Unlock()
			return p.doneFunc(key), nil
		}
		victim := p.longestIdle()
		if victim != "" {
			delete(p.live, victim)
			p.mu.Unlock()
			p.Close(victim)
			continue
		}
		free := p.free
		p.mu.Unlock()
		select {
		case <-free:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (p *Pool) doneFunc(key string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			if e := p.live[key]; e != nil {
				e.busy--
				e.last = p.Now()
			}
			p.mu.Unlock()
			p.signal()
		})
	}
}

func (p *Pool) signal() {
	select {
	case p.free <- struct{}{}:
	default:
	}
}

// longestIdle is the alive session without a turn that has waited longest,
// "" when every one is in a turn. Held under mu.
func (p *Pool) longestIdle() string {
	var key string
	var at time.Time
	for k, e := range p.live {
		if e.busy == 0 && (key == "" || e.last.Before(at)) {
			key, at = k, e.last
		}
	}
	return key
}

// Reap closes every session that has been without a turn for Idle or more.
func (p *Pool) Reap() {
	p.mu.Lock()
	p.init()
	now := p.Now()
	var gone []string
	for k, e := range p.live {
		if e.busy == 0 && now.Sub(e.last) >= p.Idle {
			gone = append(gone, k)
			delete(p.live, k)
		}
	}
	p.mu.Unlock()
	for _, k := range gone {
		p.Close(k)
	}
	if len(gone) > 0 {
		p.signal()
	}
}

// Alive is the number of sessions alive.
func (p *Pool) Alive() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.live)
}
