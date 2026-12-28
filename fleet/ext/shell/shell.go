// Package shell is a terminal program made of screens: the frame of
// fleetctl's own UI (its name, tabs, footer, help, notices and colors) for a
// program of another module. The screens are ext/screen's, so one that is
// written for fleetctl runs here, and the other way round. Here every screen
// that has started also gets tea.FocusMsg and tea.BlurMsg, open or not.
package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

// Tab is one screen of the program. Its name on the bar is the screen's
// Title.
type Tab struct {
	// Key opens the tab from every other one: a capital letter of its own.
	// Without one the tab has its number.
	Key string
	// Needs is what a person must have (Seen.Has) to see the tab, such as an
	// extension's name. "" is a tab for everybody, shown even while the fleet
	// cannot be reached. A screen may hide itself too: screen.Limited.
	Needs string
	// Transport carries the screen's requests: usually an HTTP.
	Transport screen.Transport
	// New makes the screen. It is called again when another person signs in,
	// so that nothing of the one before stays.
	New func() screen.Screen
}

// Counter is a screen with a count on its tab, such as what is unread; 0
// shows none. A screen is started before it is opened, so it can keep the
// count current in the background.
type Counter interface{ Count() int }

// Open is a message that a screen's command answers with to open another tab:
// the one with this Title, at Ref if the screen there is an Opener. It counts
// only while the screen that sends it is the open one. When the person has no
// such tab, a notice says so and nothing else happens.
type Open struct{ Tab, Ref string }

// Opener is a screen that can go to one of its things, such as an entry of
// its list. It has been started before, and the Ctx it was started with is
// still the one to use.
type Opener interface{ Open(ref string) tea.Cmd }

// Seen is the fleet's answer about the person who looks.
type Seen struct {
	Me  screen.Me
	Has []string // what they may see: the tabs that need it show
}

// Options are what a program is made of.
type Options struct {
	Name    string // the program's: "fleetctl"
	Version string // in the footer; may be empty
	Fleet   string // what the lines about the connection call it; "": "the fleet"
	Tabs    []Tab
	// Ask asks the fleet who looks and what they may see: at the start, every
	// minute, and when a request of a tab fails. An error that is no
	// *screen.StatusError means that the fleet cannot be reached.
	Ask    func(ctx context.Context) (Seen, error)
	NoAnim bool             // nothing moves
	Now    func() time.Time // nil: time.Now

	in  io.Reader // tests
	out io.Writer
}

func (o Options) check() error {
	if o.Name == "" || o.Ask == nil || len(o.Tabs) == 0 {
		return errors.New("shell: want a name, Ask and a tab")
	}
	var keys []string
	for i, t := range o.Tabs {
		if t.New == nil {
			return fmt.Errorf("shell: tab %d has no New", i+1)
		}
		if t.Key == "" {
			continue
		}
		if len(t.Key) != 1 || t.Key < "A" || t.Key > "Z" || slices.Contains(keys, t.Key) {
			return fmt.Errorf("shell: the key %q of tab %d is not a free capital letter", t.Key, i+1)
		}
		keys = append(keys, t.Key)
	}
	return nil
}

// Run shows the program in this terminal until the person quits or ctx ends.
func Run(ctx context.Context, o Options) error {
	if err := o.check(); err != nil {
		return err
	}
	if os.Getenv("NO_COLOR") != "" {
		o.NoAnim = true
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	with := []tea.ProgramOption{tea.WithContext(ctx)}
	if o.in != nil {
		with = append(with, tea.WithInput(o.in), tea.WithOutput(o.out), tea.WithWindowSize(80, 24))
	}
	_, err := tea.NewProgram(newApp(ctx, o), with...).Run()
	return err
}
