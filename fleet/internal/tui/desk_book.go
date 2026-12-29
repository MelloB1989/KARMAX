package tui

import (
	"context"
	"sync"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	hostbook "github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// bookHosts is Hosts over the saved hosts. The current one is the one this
// program went to: that another program goes elsewhere does not move it.
type bookHosts struct {
	b *hostbook.Book
	m *hostbook.Many

	mu  sync.Mutex
	cur string
}

// BookHosts is the hosts of b, as m follows them, with current the live one.
func BookHosts(b *hostbook.Book, m *hostbook.Many, current string) Hosts {
	return &bookHosts{b: b, m: m, cur: current}
}

func (h *bookHosts) List() []hostbook.HostDesk { return h.m.Hosts() }
func (h *bookHosts) Changed() <-chan struct{}  { return h.m.Changed() }

func (h *bookHosts) Current() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cur
}

func (h *bookHosts) Client(id string) fleetapi.Client {
	c, err := h.b.Client(id)
	if err != nil {
		return nil
	}
	return c
}

func (h *bookHosts) Use(ctx context.Context, id string) error {
	if err := h.b.Use(ctx, id); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cur = id
	return nil
}

// PlaceOf is Options.HostPlace over the saved hosts.
func PlaceOf(b *hostbook.Book) func(id string) HostPlace {
	return func(id string) HostPlace {
		var p HostPlace
		if c, err := b.Conn(id); err == nil {
			p.DeskState, p.FilesState = c.StatePaths()
			p.Local = c.OnThisMachine()
		}
		return p
	}
}
