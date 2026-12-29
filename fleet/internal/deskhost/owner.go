//go:build unix

package deskhost

import (
	"context"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// How often this machine's own login is read, and how long the last answer
// counts while tailscaled gives none.
const (
	selfEvery = 30 * time.Second
	selfKeeps = 90 * time.Second
)

// owner is the rule that lets the owner's own devices in without being
// allowed one by one: a device whose login is the one that this machine is
// signed in with. On any doubt it says no.
type owner struct {
	moved func() // called when the login is another than it was

	mu    sync.Mutex
	login string // "" while nobody owns this machine by Tailscale
	read  time.Time
}

// ownerOf is the login that owns a machine: none when tailscaled is down or
// signed out, nor when the machine has a tag, for that is no person's.
func ownerOf(s *tailnet.Status) string {
	if s == nil || !s.Running || len(s.Self.Tags) > 0 {
		return ""
	}
	return s.Self.Login
}

// saw takes what tailscaled says now; s is nil when it did not answer.
func (o *owner) saw(s *tailnet.Status, now time.Time) {
	o.mu.Lock()
	was := o.login
	switch {
	case s != nil:
		o.login, o.read = ownerOf(s), now
	case now.Sub(o.read) > selfKeeps:
		o.login = ""
	}
	changed := o.login != was
	o.mu.Unlock()
	if changed && o.moved != nil {
		o.moved()
	}
}

// name is the login that counts now, "" for none.
func (o *owner) name(now time.Time) string {
	if o == nil { // the rule is off
		return ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if now.Sub(o.read) > selfKeeps {
		return ""
	}
	return o.login
}

// owns says that the caller is the person this machine is signed in as. A
// tagged device has no login, and neither has a tagged machine: two empty
// ones are not the same person. A device shared from another tailnet is not
// theirs, whatever its login says. Both logins come from Tailscale, letter
// for letter, so no other spelling is taken for the same.
func (o *owner) owns(w tailnet.Who, now time.Time) bool {
	self := o.name(now)
	return self != "" && w.Login != "" && w.StableID != "" && !w.Shared && w.Login == self
}

// follow reads the login again and again until ctx ends.
func (o *owner) follow(ctx context.Context, every time.Duration, status func(context.Context) (*tailnet.Status, error)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			o.look(ctx, status)
		}
	}
}

func (o *owner) look(ctx context.Context, status func(context.Context) (*tailnet.Status, error)) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s, err := status(ctx)
	if err != nil {
		s = nil
	}
	o.saw(s, time.Now())
}
