// Package tui is fleetctl's full-screen terminal UI: the fleet as the PC2
// console shows it, with live screens, tasks, events, quota, hosts and
// access, branded KARMAX ▸ fleetctl, made by MelloB. It reads the fleet only
// through a fleetapi.Client, so it runs the same against fleetd or a Fake.
// docs/superpowers/specs/2026-10-25-fleetctl-tui-access-design.md, section 5.
//
// Files and who owns them (the plan's tasks 5 and 6):
//
//	tui.go      this contract: Options, Ctx, Tab, messages
//	theme.go    colors and styles (the console's palette)
//	widgets.go  bars, sparklines, ages: shared; add, do not change
//	sprite.go   the activity sprites (task 6)
//	splash.go   the opening animations, one at random per launch
//	app.go      the program: frame, boot, tab switching, the watch loop (task 5)
//	tab_*.go    one file per tab (Fleet, Tasks, Events: task 5; Screens,
//	            Quota, Hosts, Access: task 6)
package tui

import (
	"context"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"time"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/clipboard"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tui/motion"
)

// Options start the TUI.
type Options struct {
	Client  fleetapi.Client
	Version string // fleetctl's, shown in the footer
	NoAnim  bool   // --no-anim, or NO_COLOR: no boot animation, sprites frozen
	// Attach runs a terminal session on a worker in this terminal (fleetctl
	// ssh). The TUI suspends while it runs (tea.Exec) and comes back to the
	// same view.
	Attach func(worker string, mode fleetapi.TermMode) tea.ExecCommand
	Now    func() time.Time // the clock; time.Now when nil (tests fix it)
	// Clipboard is this machine's (files, images): what the Sessions tab
	// pastes into a session with Ctrl+V. nil: none here.
	Clipboard clipboard.Clipboard
	// Local: the TUI runs on fleetd's own machine, so a pasted file's path
	// is already a path there.
	Local bool
	// DeskState is where the Sessions tab keeps its choices (the workspace
	// shown, each one's focus, the sidebar); "" keeps none.
	DeskState string
	// FilesState is where the Files tab keeps its own (the folders shown,
	// where downloads go); "" keeps none.
	FilesState string
	// NoSplash opens straight on the fleet, with the sprites still moving.
	NoSplash bool
	// SplashState is where the last opening animation is kept, so the next
	// launch shows another; "" keeps none.
	SplashState string
	Rand        func(n int) int // picks the animation; math/rand's IntN when nil (tests fix it)
	// Fleet is the fleet in the header ("<tailnet> · <host> · <path>"), ""
	// for none; FleetNotice a line to show once, "" when there is none.
	Fleet       func() string
	FleetNotice func() string
	Fleets      Fleets // the followed fleet and the others; nil when it follows none
	// Hosts is the saved hosts, for the desk over several of them; Client is
	// the one of Hosts.Current(). nil, or one host: the desk names no host.
	Hosts Hosts
	// HostPlace is what of a host lies on this machine; asked when the desk
	// goes to another host.
	HostPlace func(id string) HostPlace
	// DeskOnly shows the desk and nothing else, on hosts that have no fleet:
	// no snapshot is waited for, and there are no tabs.
	DeskOnly bool
	// Program is what the screens call this program; fleetctl when "".
	Program string
	// Name is the followed fleet's own name, as custom.CleanName leaves it,
	// asked at the start and at each change of fleet; nil: KARMAX.
	Name func() string
	// RefreshName asks the followed fleet for its name and is what it is now;
	// run in the background, once a fleet, when it has answered. nil: never.
	RefreshName func(ctx context.Context) string
	// Screens are the extensions' that this fleetctl has, and Ext the
	// followed fleet's extensions; nil: none are asked for.
	Screens []screen.Spec
	Ext     ExtClient
}

// FleetChoice is a saved fleet, as the picker lists it.
type FleetChoice struct {
	Tailnet string
	Label   string    // fleetctl fleets name's; "" none
	Host    string    // fleetd's peer
	Reached time.Time // when its fleetd last answered; zero never
	Current bool      // the one followed now
}

// Fleets is the followed fleet and the saved others; nil when the TUI
// follows none (a fleet host, FLEETD_URL, the demo).
type Fleets interface {
	Changed() <-chan struct{}    // closed when the followed fleet changes; a new one each change
	State() (desk, files string) // the followed fleet's own state files
	List() []FleetChoice         // nil where switching is not allowed; read on each use
	// Switch returns once tailnet's fleet answers whoami, or why not (with the command to run).
	Switch(ctx context.Context, tailnet string) error
	// Held is the tailnet this machine went to while the followed fleet, of
	// another, is still shown; "" when none is. The channel closes when that
	// changes. Nothing is sent meanwhile.
	Held() (tailnet string, turned <-chan struct{})
	// Follow leaves the shown fleet for that of the held tailnet.
	Follow(ctx context.Context, tailnet string)
	// Alone: the last change of fleet was no person's wish.
	Alone() bool
}

// FleetBinder is a Client that follows the tailnet: OnFleet is one for the
// fleet followed now alone, whose calls fail with ErrFleetChanged once it changes.
type FleetBinder interface{ OnFleet() fleetapi.Client }

// ErrFleetChanged is a call cut off by a change of fleet.
var ErrFleetChanged = fleetapi.ErrFleetChanged

// FleetChangedMsg: the followed fleet is another one now.
type FleetChangedMsg struct{}

// Ctx is what every tab draws from and acts through. The app owns it; a
// tab never keeps its own copy of the snapshot.
type Ctx struct {
	Snap   *fleetapi.Snapshot // nil until the first watch answers
	Client fleetapi.Client
	Theme  *Theme
	Now    time.Time
	Frame  int // the animation frame: +1 about six times a second; fixed under NoAnim
	NoAnim bool
	Motion *motion.Set // the project view's; nil or off: everything is drawn at rest
	Attach func(worker string, mode fleetapi.TermMode) tea.Cmd
	// Working is the working count of every snapshot the TUI has seen,
	// for the Fleet tab's pulse.
	Working *Samples
	// Selected is the worker the user last selected, shared by tabs so
	// Fleet → Screens keeps the same agent in view.
	Selected string
	// Clipboard, Local and DeskState are the Options' (the Sessions tab's).
	Clipboard  clipboard.Clipboard
	Local      bool
	DeskState  string
	FilesState string
	// Leads is each project lead's desk session → its project; nil while fleetd has told none.
	Leads map[string]string
	// FleetCtx ends when the fleet changes (nil in a Ctx built by hand), and FleetGen is +1 each change.
	FleetCtx context.Context
	FleetGen int
	Name     string // the followed fleet's own name; "" is KARMAX
	// Hosts is the saved hosts; nil without them.
	Hosts *deskHosts
	// DeskOnly: there is the desk and nothing else, for the Options say so or
	// the live host has no fleet.
	DeskOnly bool
	Program  string // the Options'
}

// program is the program's own name.
func (c *Ctx) program() string {
	return cmpStr(c.Program, "fleetctl")
}

// name is what the TUI calls the fleet.
func (c *Ctx) name() string { return cmpStr(c.Name, custom.DefaultName) }

// What a tab may be besides a Tab.
type (
	// fullscreener draws the whole terminal, no frame around it.
	fullscreener interface{ Fullscreen() bool }
	// rawer takes every key while Raw, Ctrl-C and the app's own too.
	rawer interface{ Raw() bool }
	// cursorer puts the terminal's cursor somewhere (nil hides it).
	cursorer interface{ Cursor() *tea.Cursor }
	// mouser wants the mouse.
	mouser interface{ Mouse() bool }
	// titler names the terminal window ("" keeps the app's).
	titler interface{ WindowTitle() string }
	// focuser wants to hear when the terminal window gains or loses focus.
	focuser interface{ ReportFocus() bool }
	// backgrounder takes its own messages while another tab is shown.
	backgrounder interface{ Background(msg tea.Msg) bool }
	// waker starts its work as snapshots come, shown or not.
	waker interface{ Wake(c *Ctx) tea.Cmd }
	// claimer takes a key the app would otherwise take (tab), while Claims.
	claimer interface{ Claims(k string) bool }
)

// Tab is one tab of the TUI.
type Tab interface {
	Title() string
	// Visible: Access is for admins; Hosts is not for guests.
	Visible(me fleetapi.Me) bool
	// Update handles a message while the tab is shown (keys, and the
	// messages its own commands return).
	Update(msg tea.Msg, c *Ctx) tea.Cmd
	// View draws the tab's body in exactly w×h cells.
	View(c *Ctx, w, h int) string
	// Help is the tab's keys, for the footer and ?.
	Help() []key.Binding
	// Capturing reports that the tab has a text field focused, so the app
	// does not take its keys (tab switching, q).
	Capturing() bool
}

// Messages the app delivers to every tab.
type (
	// SnapshotMsg is a new snapshot from the watch loop.
	SnapshotMsg struct {
		Snap *fleetapi.Snapshot
		gen  int // the FleetGen of the watch that sent it
	}
	// WatchErrMsg is the watch loop's failure; the app shows a banner and
	// retries, keeping the last snapshot.
	WatchErrMsg struct {
		Err error
		gen int
	}
	// FrameMsg advances the animation.
	FrameMsg struct{ n int } // n: which tick, 0 for a caller's own
	// ToastMsg is a short notice in the footer (an action's result).
	ToastMsg struct {
		Text string
		Err  bool
	}
)
