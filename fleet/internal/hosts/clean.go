package hosts

import (
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// What a host says of its sessions is another machine's word, and much of it
// is what a program there called itself. It is cleaned here, as it arrives,
// for everything that draws or prints it.

// plain is s without escape sequences, control characters, line breaks, and
// the marks that turn the direction of the text around them.
func plain(s string) string {
	bad := func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Bidi_Control, r)
	}
	if strings.IndexFunc(s, bad) < 0 {
		return s
	}
	return strings.Map(func(r rune) rune {
		if bad(r) {
			return -1
		}
		return r
	}, ansi.Strip(s))
}

func cleanList(l *fleetapi.DeskList) {
	l.Host = plain(l.Host)
	for i := range l.Workspaces {
		cleanWorkspace(&l.Workspaces[i])
	}
	for i := range l.Sessions {
		cleanSession(&l.Sessions[i])
	}
}

func cleanWorkspace(w *fleetapi.DeskWorkspace) {
	for _, s := range []*string{&w.ID, &w.Name, &w.Layout} {
		*s = plain(*s)
	}
}

// cleanSession leaves Text: it is a screen, with its colours and lines.
func cleanSession(x *fleetapi.DeskSession) {
	for _, s := range []*string{&x.Name, &x.Dir, &x.Command, &x.Claude, &x.Workspace, &x.Label, &x.Title, &x.Status,
		&x.Cwd, &x.Branch, &x.Peer, &x.User, &x.Owner, &x.Run, &x.Error} {
		*s = plain(*s)
	}
	if x.Note != nil {
		x.Note.Kind, x.Note.Text = plain(x.Note.Kind), plain(x.Note.Text)
	}
}
