//go:build unix

package fleetdesk

import (
	"context"
	"errors"
	"os"

	"golang.org/x/term"

	"github.com/MelloB1989/karmax/fleet/internal/clipboard"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/server"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

// onTerminal: a full-screen program can run here.
func onTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// desk opens the desk over the saved hosts.
func desk(ctx context.Context) error {
	b, err := hosts.Open("")
	if err != nil {
		return err
	}
	ctx, end := context.WithCancel(ctx)
	defer end()
	opts, err := deskOptions(ctx, b)
	if err != nil {
		return err
	}
	hosts.TokenNote = func(string) {} // the screen is the desk's
	return tui.Run(ctx, opts)
}

// deskOptions is the desk on the current host of b, or on its first.
func deskOptions(ctx context.Context, b *hosts.Book) (tui.Options, error) {
	all := b.List()
	if len(all) == 0 {
		return tui.Options{}, errors.New("no host is saved yet: fleetdesk hosts add <host>, and fleetdesk host on a machine that is to serve its sessions")
	}
	cur, err := b.Current()
	if err != nil {
		cur = all[0]
	}
	cl, err := b.Client(cur.ID)
	if err != nil {
		return tui.Options{}, err
	}
	place := tui.PlaceOf(b)
	at := place(cur.ID)
	return tui.Options{
		Client: cl, Version: server.Version, DeskOnly: true, Program: "fleetdesk", NoSplash: true, NoAnim: os.Getenv("NO_COLOR") != "",
		Clipboard: clipboard.Bridge(), DeskState: at.DeskState, FilesState: at.FilesState, Local: at.Local,
		Hosts: tui.BookHosts(b, b.Watch(ctx), cur.ID), HostPlace: place,
	}, nil
}
