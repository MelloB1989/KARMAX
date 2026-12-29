package fleetctl

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"time"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/term"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/clipboard"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/server"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

// tuiCmd is `fleetctl tui [--demo [--guest]] [--no-anim] [--project [id]]`:
// the full-screen TUI on fleetd, or on a made-up fleet with --demo;
// --project opens the project view.
func tuiCmd(args []string) error {
	var demo, guest, noAnim bool
	var project projectFlag
	_, pos, err := flags("tui", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&demo, "demo", false, "")
		fs.BoolVar(&guest, "guest", false, "")
		fs.BoolVar(&noAnim, "no-anim", false, "")
		fs.Var(&project, "project", "")
	})
	if err != nil {
		return err
	}
	if project.set && project.id == "" && len(pos) == 1 {
		project.id, pos = pos[0], nil
	}
	if len(pos) > 0 {
		return errors.New("usage: fleetctl tui [--demo [--guest]] [--no-anim] [--project [id]]")
	}
	if guest && !demo {
		return errors.New("--guest shows the demo as a guest sees it: add --demo")
	}
	if !stdioIsTerminal() {
		return errors.New("fleetctl tui needs a terminal")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := tuiOptions(noAnim)
	if demo {
		role := fleetapi.RoleAdmin
		if guest {
			role = fleetapi.RoleGuest
		}
		f := fleetapi.NewFake(role, time.Now)
		go stepEvery(ctx, f, 2*time.Second)
		opts.Client, opts.Attach = f, demoAttach // its agents are made up: no session to join
	} else if err := tuiLive(ctx, &opts); err != nil {
		return err
	}
	if project.set {
		return tui.RunProject(ctx, opts, project.id)
	}
	return tui.Run(ctx, opts)
}

func tuiOptions(noAnim bool) tui.Options {
	opts := tui.Options{Version: server.Version, NoAnim: noAnim || os.Getenv("NO_COLOR") != "",
		NoSplash: os.Getenv("FLEETCTL_NO_SPLASH") != "", Attach: AttachCommand}
	if dir, err := os.UserConfigDir(); err == nil {
		opts.SplashState = filepath.Join(dir, "fleetctl", "splash")
	}
	return opts
}

// tuiLive puts opts on the saved hosts where there are several, else on the
// fleetd that every command talks to.
func tuiLive(ctx context.Context, opts *tui.Options) error {
	if b := severalHosts(); b != nil {
		return tuiHosts(ctx, opts, b)
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	ac := &hosts.API{C: c, From: sessionName()}
	hosts.TokenNote = func(string) {} // the screen is the TUI's
	if c.Tailnet != "" {
		if ts, err := hosts.Tailscaled(); err == nil {
			sf, _ := hosts.FleetOn(c.Tailnet)
			ac.F = hosts.NewFollower(ts, c, sf.Host)
			ac.F.AskFirst = true
			fl := tuiFleets{ac.F}
			opts.Fleet, opts.FleetNotice, opts.Fleets, opts.Attach = ac.F.Header, ac.F.TakeNotice, fl, fl.attach
			hosts.TokenNote = ac.F.Tell
			go ac.F.Run(ctx)
		}
	}
	opts.Client = ac
	now := func() *hosts.Conn {
		if ac.F != nil {
			return ac.F.Client()
		}
		return c
	}
	opts.Screens, opts.Ext = screen.All(), tuiExts{func() *hosts.API { return ac }}
	opts.Name = func() string { return shownName(now()) }
	opts.RefreshName = func(ctx context.Context) string { return refreshName(ctx, now()) }
	opts.DeskState, opts.FilesState = c.StatePaths()
	opts.Clipboard = clipboard.Bridge()
	opts.Local = c.OnThisMachine() && os.Getenv("FLEET_DESK_UPLOAD") != "1"
	return nil
}

// projectFlag is --project, alone (pick one) or with a project's id.
type projectFlag struct {
	set bool
	id  string
}

func (p *projectFlag) String() string   { return p.id }
func (p *projectFlag) IsBoolFlag() bool { return true }
func (p *projectFlag) Set(v string) error {
	p.set = true
	if v != "true" {
		p.id = v
	}
	return nil
}

// stepEvery moves the demo fleet on until ctx ends.
func stepEvery(ctx context.Context, f *fleetapi.Fake, d time.Duration) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.Step()
		}
	}
}

// stdioIsTerminal: both stdin and stdout are a terminal, so plain
// `fleetctl` may open the TUI.
func stdioIsTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// demoAttach is ssh in the demo, whose agents have no sessions.
func demoAttach(worker string, mode fleetapi.TermMode) tea.ExecCommand {
	return demoSSH{}
}

type demoSSH struct{}

func (demoSSH) Run() error {
	return errors.New("the demo's agents are made up: run fleetctl tui to ssh into real ones")
}
func (demoSSH) SetStdin(io.Reader)  {}
func (demoSSH) SetStdout(io.Writer) {}
func (demoSSH) SetStderr(io.Writer) {}
