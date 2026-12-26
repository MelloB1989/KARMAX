// Package screen is how an extension adds a full-screen tab to fleetctl's
// terminal UI. An extension implements Screen, registers it (registry.go),
// and is given a Ctx: the size, the time, the colors, the motion, who is
// looking, and calls to its own routes on fleetd. Package kit has the parts
// most screens are made of.
package screen

import (
	"context"
	"net/http"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// Screen is one tab. All its methods run on the UI's goroutine: work that
// can take time goes through a tea.Cmd (Ctx has the usual ones).
type Screen interface {
	Title() string
	// Update handles a key while the screen is shown, and at any time the
	// messages that its own commands return.
	Update(msg tea.Msg, c *Ctx) tea.Cmd
	// View draws the screen in at most w×h cells; what is missing is padded.
	View(c *Ctx, w, h int) string
	// Help is the keys for the footer and for ?.
	Help() []key.Binding
	// Capturing reports that a text field is focused, so that the program
	// leaves every key to the screen.
	Capturing() bool
}

// What a Screen may be besides a Screen.
type (
	// Limited is a screen that not everybody sees.
	Limited interface{ Visible(me Me) bool }
	// Claimer takes keys that the program would take itself (a digit, tab,
	// ?), while Claims says so.
	Claimer interface{ Claims(key string) bool }
	// Starter is told once, before the first View, that it may begin.
	Starter interface{ Start(c *Ctx) tea.Cmd }
)

// Me is the person who looks at the screen, as fleetd knows them.
type Me struct {
	Login string
	Name  string
	Admin bool
}

// Transport carries a request to the routes of the screen's extension. The
// path is relative to the extension ("board?wait=50s"). The caller closes the
// body and ends the request through ctx.
type Transport interface {
	Do(ctx context.Context, method, path string, header http.Header, body []byte) (*http.Response, error)
}
