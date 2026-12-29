package fleetctl

import (
	"context"
	"os"
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/clipboard"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

// severalHosts is the saved hosts where there are two or more to choose from;
// nil else, and where this machine has a fleetd of its own to talk to.
func severalHosts() *hosts.Book {
	if hosts.FleetHost() != "" {
		return nil
	}
	b, err := hosts.Open("")
	if err != nil || len(b.List()) < 2 {
		return nil
	}
	return b
}

// tuiHosts puts opts on the current one of several saved hosts. Everything
// that asks a fleetd asks the live host's, whichever that is at the time.
func tuiHosts(ctx context.Context, opts *tui.Options, b *hosts.Book) error {
	b.As(sessionName())
	cur, err := b.Current()
	if err != nil { // none is chosen, or none is on this tailnet: F has the others
		cur = b.List()[0]
	}
	cl, err := b.Client(cur.ID)
	if err != nil {
		return err
	}
	live := tui.BookHosts(b, b.Watch(ctx), cur.ID)
	conn := func() (*hosts.Conn, error) { return b.Conn(live.Current()) }
	name := func(of func(c *hosts.Conn) string) string {
		c, err := conn()
		if err != nil {
			return ""
		}
		return of(c)
	}
	place := tui.PlaceOf(b)
	opts.HostPlace = func(id string) tui.HostPlace {
		p := place(id)
		p.Local = p.Local && os.Getenv("FLEET_DESK_UPLOAD") != "1"
		return p
	}
	at := opts.HostPlace(cur.ID)
	opts.Client, opts.Hosts = cl, live
	opts.DeskState, opts.FilesState, opts.Local = at.DeskState, at.FilesState, at.Local
	opts.Attach = func(worker string, mode fleetapi.TermMode) tea.ExecCommand {
		id := live.Current() // the host on the screen as the key is pressed
		return attachOn(func() (*hosts.Conn, error) { return b.Conn(id) })(worker, mode)
	}
	opts.Screens, opts.Ext = screen.All(), tuiExts{func() *hosts.API {
		if a, ok := live.Client(live.Current()).(*hosts.API); ok {
			return a
		}
		return &hosts.API{C: &hosts.Conn{}} // no way to it: nothing is sent
	}}
	opts.Name = func() string { return name(shownName) }
	opts.RefreshName = func(ctx context.Context) string {
		id := live.Current()
		return name(func(c *hosts.Conn) string {
			if !slices.ContainsFunc(hosts.LoadFleets(), func(f hosts.Fleet) bool { return f.ID == id }) {
				return shownName(c) // the name is kept per tailnet, and is that of its first host
			}
			return refreshName(ctx, c)
		})
	}
	opts.Clipboard = clipboard.Bridge()
	hosts.TokenNote = func(string) {} // the screen is the TUI's
	return nil
}

// deskAlone is `fleetctl desk`: the desk and nothing else.
func deskAlone() error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := tuiOptions(false)
	opts.DeskOnly, opts.NoSplash = true, true
	if err := tuiLive(ctx, &opts); err != nil {
		return err
	}
	return tui.Run(ctx, opts)
}
