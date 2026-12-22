package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// Following the tailnet: how often tailscaled is asked, how long a switch's
// notice shows, how often a tailnet with no fleetd is searched again, and how
// long a watch waits for one before it says so again.
var (
	followEvery  = 2 * time.Second
	noticeFor    = 10 * time.Second
	researchNone = 15 * time.Second
	noneWait     = 20 * time.Second
)

// follower keeps the TUI on the fleet of the tailnet this machine is on:
// when the tailnet changes, it moves to that tailnet's fleetd, and every
// watch in flight starts over there.
type follower struct {
	ts  tailnet.Statuser
	say io.Writer // where discovery speaks; nil in the TUI

	mu       sync.Mutex
	c        *client
	host     string        // fleetd's peer
	path     string        // how traffic flows to fleetd
	none     error         // the tailnet has no fleetd
	looked   time.Time     // when discovery last ran for none
	gen      chan struct{} // closed when the fleet changes
	watched  chan struct{} // the gen the last watch answered from
	told     chan struct{} // the gen whose none a watch has said
	notice   string
	noticeAt time.Time
}

func newFollower(ts tailnet.Statuser, c *client, host string) *follower {
	f := &follower{ts: ts, c: c, host: host, gen: make(chan struct{})}
	f.watched = f.gen
	return f
}

// run polls tailscaled until ctx ends.
func (f *follower) run(ctx context.Context) {
	t := time.NewTicker(followEvery)
	defer t.Stop()
	for {
		f.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// poll reads the tailnet once, and moves to its fleet when it changed.
func (f *follower) poll(ctx context.Context) {
	pctx, cancel := context.WithTimeout(ctx, followEvery)
	st, err := upStatus(pctx, f.ts, true)
	cancel()
	if err != nil {
		return // Tailscale down or switching: requests fail, and say so
	}
	f.mu.Lock()
	cur, none, looked := f.c, f.none, f.looked
	f.mu.Unlock()
	if st.Tailnet == cur.tailnet && (none == nil || time.Since(looked) < researchNone) {
		f.mu.Lock()
		f.path = pathTo(st, cur.base, f.host)
		f.mu.Unlock()
		return
	}
	nf, err := fleetFor(st, f.say)
	next := *cur
	next.tailnet, next.looked = st.Tailnet, false
	f.mu.Lock()
	defer f.mu.Unlock()
	f.looked = time.Now()
	if err != nil {
		if f.none == nil || f.c.tailnet != st.Tailnet {
			f.notice, f.noticeAt = fmt.Sprintf("now on tailnet %s, which has no fleetd that knows this device", st.Tailnet), time.Now()
			f.c, f.none = &next, err
			f.changed()
		}
		return
	}
	next.base, next.reached = nf.URL, nf.Reached
	f.c, f.none, f.host, f.path = &next, nil, nf.Host, pathTo(st, nf.URL, nf.Host)
	f.notice, f.noticeAt = fmt.Sprintf("now on tailnet %s: fleetd %s", st.Tailnet, nf.Host), time.Now()
	f.changed()
}

// changed ends the current gen; the caller holds mu.
func (f *follower) changed() {
	close(f.gen)
	f.gen = make(chan struct{})
}

// pathTo is how traffic flows to the peer base is on (or, by name, host).
func pathTo(st *tailnet.Status, base, host string) string {
	if u, err := url.Parse(base); err == nil {
		if p, ok := st.Find(u.Hostname()); ok {
			return p.Path()
		}
	}
	if p, ok := st.Find(host); ok && host != "" {
		return p.Path()
	}
	return ""
}

func (f *follower) client() *client {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.c
}

// header is the fleet line over the TUI: its tailnet, host and path.
func (f *follower) header() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := "fleet on " + f.c.tailnet
	if f.none != nil {
		return s + ": no fleetd"
	}
	s += " · " + f.host
	if f.path != "" {
		s += " · " + f.path
	}
	return s
}

// watch is a.Watch on the followed fleet: a watch in flight when the fleet
// changes starts over on the new one from nothing, so every view reloads.
func (f *follower) watch(ctx context.Context, since uint64, w func(context.Context, uint64) (*fleetapi.Snapshot, error)) (*fleetapi.Snapshot, error) {
	for {
		f.mu.Lock()
		gen, none := f.gen, f.none
		if gen != f.watched {
			since = 0
		}
		said := f.told == gen
		f.told = gen
		f.mu.Unlock()
		if none != nil {
			if !said {
				return nil, none
			}
			select {
			case <-gen:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(noneWait):
				return nil, none
			}
		}
		wctx, cancel := context.WithCancel(ctx)
		go func() {
			select {
			case <-gen:
				cancel()
			case <-wctx.Done():
			}
		}()
		s, err := w(wctx, since)
		cancel()
		select {
		case <-gen:
			continue
		default:
		}
		if err != nil {
			return nil, err
		}
		f.mu.Lock()
		f.watched = gen
		notice := ""
		if time.Since(f.noticeAt) < noticeFor {
			notice = f.notice
		}
		f.mu.Unlock()
		lines := []string{f.header()}
		if notice != "" {
			lines = append(lines, notice)
		}
		s.Fleetd.Warnings = append(lines, s.Fleetd.Warnings...)
		return s, nil
	}
}
