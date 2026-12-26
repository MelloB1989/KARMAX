package server

import (
	"errors"
	"net/http"
	"os"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// WithKarmaxNotes is ops with the file of the operator's own notes that the
// karmax skill carries on their side.
func WithKarmaxNotes(ops Ops, path string) Ops { return withKarmaxNotes{Ops: ops, path: path} }

type withKarmaxNotes struct {
	Ops
	path string
}

// karmaxNotesMax caps the notes: a skill's worth of text, not a document.
const karmaxNotesMax = 64 << 10

func karmaxNotesOf(ops Ops) string {
	for {
		switch w := ops.(type) {
		case withKarmaxNotes:
			return w.path
		case withSkills:
			ops = w.Ops
		case withDesk:
			ops = w.Ops
		case withFiles:
			ops = w.Ops
		case withAccess:
			ops = w.Ops
		default:
			return ""
		}
	}
}

// karmaxNotesRoutes registers the notes. They name the operator's machines,
// accounts and rules, so only the operator's side reads them: the operator
// on the tailnet or with the full token, and the console. Not an agent, not
// a guest.
func karmaxNotesRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	path := karmaxNotesOf(ops)
	route("GET "+fleetapi.PathKarmaxNotes, func(w http.ResponseWriter, r *http.Request) (any, error) {
		if path == "" {
			return fleetapi.KarmaxNotes{}, nil
		}
		b, err := os.ReadFile(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return fleetapi.KarmaxNotes{}, nil
		case err != nil:
			return nil, err
		case len(b) > karmaxNotesMax:
			return nil, errors.New("the karmax skill notes are over 64 KiB")
		}
		return fleetapi.KarmaxNotes{Text: string(b)}, nil
	}, readers...)
}
