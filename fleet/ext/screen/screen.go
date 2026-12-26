// Package screen is how an extension adds a full-screen tab to fleetctl's
// terminal UI: it implements Screen and registers it (registry.go).
package screen

import (
	"context"
	"net/http"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// Screen is one tab. All its methods run on the UI's goroutine.
type Screen interface {
	Title() string
	Update(msg tea.Msg, c *Ctx) tea.Cmd
	View(c *Ctx, w, h int) string
	Help() []key.Binding
	// Capturing reports that a text field is focused.
	Capturing() bool
}

// Ctx is what the program tells a screen.
type Ctx struct {
	Life      context.Context // ends when the fleet is switched
	Transport Transport
}

// Transport carries a request to the routes of the screen's extension. The
// path is relative to the extension ("board?wait=50s"). The caller closes the
// body and ends the request through ctx.
type Transport interface {
	Do(ctx context.Context, method, path string, header http.Header, body []byte) (*http.Response, error)
}
