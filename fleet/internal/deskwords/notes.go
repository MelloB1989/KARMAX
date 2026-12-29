package deskwords

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// archiveFile is where this client keeps a host's archived sessions.
const archiveFile = "archive.json"

// note is what brings an archived session back.
type note struct {
	Name    string    `json:"name"`
	Label   string    `json:"label,omitempty"`
	Dir     string    `json:"dir"`
	Command string    `json:"command"`
	Claude  string    `json:"claude"` // Claude Code's own id of it
	At      time.Time `json:"at"`
}

// claudeID is a Claude Code session's id: it becomes part of a command.
var claudeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{7,63}$`)

func without(ns []note, claude string) []note {
	return slices.DeleteFunc(slices.Clone(ns), func(n note) bool { return n.Claude == claude })
}

func (w *words) notes(id string) ([]note, error) {
	p, err := w.b.StateFile(id, archiveFile)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ns []note
	if err := json.Unmarshal(b, &ns); err != nil {
		return nil, errors.New(p + " cannot be read as the archived sessions: mend it or move it away")
	}
	return ns, nil
}

// keep changes a host's notes. One that cannot be read is never written over.
func (w *words) keep(id string, change func([]note) []note) error {
	ns, err := w.notes(id)
	if err != nil {
		return err
	}
	p, err := w.b.StateFile(id, archiveFile)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(change(ns), "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return hosts.WriteWhole(p, append(b, '\n'), 0o600)
}

// resumeLine is the command cmd on the conversation id: what it said of a
// conversation before is left out. One with quotes is not taken apart.
func resumeLine(cmd, id string) string {
	ws := strings.Fields(cmd)
	if len(ws) == 0 || ws[0] != "claude" || strings.ContainsAny(cmd, "'\"\\`$;&|<>()") {
		return "claude --resume " + id
	}
	out := ws[:1:1]
	for i := 1; i < len(ws); i++ {
		flag, _, joined := strings.Cut(ws[i], "=")
		switch flag {
		case "--resume", "-r", "--session-id":
			if !joined && i+1 < len(ws) && !strings.HasPrefix(ws[i+1], "-") {
				i++
			}
		case "--continue", "-c", "--fork-session":
		default:
			out = append(out, ws[i])
		}
	}
	return strings.Join(append(out, "--resume", id), " ")
}
