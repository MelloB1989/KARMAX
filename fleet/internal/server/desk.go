package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/term"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// DeskOps is the desk (internal/desk): the operator's tmux sessions on
// fleetd's own machine. Every route to it is the full scope's alone.
type DeskOps interface {
	List(ctx context.Context, lines int) (fleetapi.DeskList, error)
	// Changes is the list once it is no longer version since, or after wait.
	Changes(ctx context.Context, since string, wait time.Duration) (fleetapi.DeskList, error)
	Create(ctx context.Context, c fleetapi.DeskCreate) (fleetapi.DeskSession, error)
	Update(ctx context.Context, name string, u fleetapi.DeskUpdate) (fleetapi.DeskSession, error)
	End(ctx context.Context, name string) error
	CreateWorkspace(ctx context.Context, c fleetapi.DeskWorkspaceCreate) (fleetapi.DeskWorkspace, error)
	UpdateWorkspace(ctx context.Context, id string, u fleetapi.DeskWorkspaceUpdate) (fleetapi.DeskWorkspace, error)
	DeleteWorkspace(ctx context.Context, id string, end bool) error
	// Paste writes a pasted file (or, tarred, a folder) for a session.
	Paste(ctx context.Context, session, file string, tarred bool, body io.Reader) (fleetapi.DeskPasted, error)
	// File opens a regular file on fleetd's machine, for a download.
	File(path string) (*os.File, os.FileInfo, error)
	Dirs(prefix string) []string
	// Terminal is where the terminal route reaches a session.
	Terminal(name string) (term.Target, bool)
	// Tell sends a session's Claude Code a message from another session.
	Tell(ctx context.Context, name, from, text string) error
}

// WithDesk is ops with the desk: the API serves it, and the terminal route
// reaches its sessions as desk:<name>.
func WithDesk(ops Ops, d DeskOps) Ops { return withDesk{layer: layer{ops}, desk: d} }

// answerable is fleetd's check that a reply can reach a sender (*daemon.Fleet).
type answerable interface {
	CanAnswer(name string) bool
}

// writes says who writes, as a session is told (daemon.Fleet).
type writes interface {
	Writer(ctx context.Context, from string, now time.Time) string
}

type withDesk struct {
	layer
	desk DeskOps
}

// deskOf is ops's desk; nil when fleetd serves none.
func deskOf(ops Ops) DeskOps {
	w, _ := layerOf[withDesk](ops)
	return w.desk
}

// terminal is where a worker's terminal is: a desk session's on this
// machine (desk:<name>), or an agent's.
func terminal(ops Ops, worker string) (term.Target, bool) {
	if name, ok := fleetapi.DeskName(worker); ok {
		if d := deskOf(ops); d != nil {
			return d.Terminal(name)
		}
		return term.Target{}, false
	}
	return ops.Terminal(worker)
}

// deskRoutes registers the desk (fleetapi/desk.go): the sessions and their
// workspaces, a long poll for their changes, pastes and downloads.
func deskRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope),
	long func(func(http.ResponseWriter, *http.Request) (any, error)) func(http.ResponseWriter, *http.Request) (any, error), ops Ops) {
	d := deskOf(ops)
	handleW := func(pattern string, h func(w http.ResponseWriter, r *http.Request) (any, error)) {
		route(pattern, long(live(func(w http.ResponseWriter, r *http.Request) (any, error) {
			if d == nil {
				return nil, notFound{errors.New("the desk is off (fleet.yaml desk.enabled)")}
			}
			v, err := h(w, r)
			return v, deskErr(err)
		})), fullOnly...)
	}
	handle := func(pattern string, h func(r *http.Request) (any, error)) {
		handleW(pattern, func(_ http.ResponseWriter, r *http.Request) (any, error) { return h(r) })
	}
	handle("GET "+fleetapi.PathDesk, func(r *http.Request) (any, error) {
		lines, err := intParam(r, "lines")
		if err != nil {
			return nil, err
		}
		wait, err := intParam(r, "wait")
		if err != nil {
			return nil, err
		}
		var l fleetapi.DeskList
		if lines == 0 { // a window's list: shared, and waited on
			l, err = d.Changes(r.Context(), r.URL.Query().Get("since"), time.Duration(min(wait, fleetapi.DeskMaxWait))*time.Second)
		} else {
			l, err = d.List(r.Context(), int(min(lines, maxLines)))
		}
		if err != nil {
			return nil, err
		}
		return visibleSessions(r, ops, l) // a caller without the right does not see a terminal at all
	})
	handle("POST "+fleetapi.PathDesk, func(r *http.Request) (any, error) {
		var in fleetapi.DeskCreate
		if err := body(r, &in); err != nil {
			return nil, err
		}
		cmd := strings.TrimSpace(in.Command)
		// What the gate judged is what runs.
		in.Command = cmd
		if !fleetapi.IsTerminal(cmd) || cmd == "" { // "" is Claude Code, the desk's default
			return d.Create(r.Context(), in)
		}
		if err := mayTerminal(r, ops); err != nil {
			return nil, err
		}
		s, err := d.Create(r.Context(), in)
		if err == nil {
			recordTerminal(r, ops, term.Event{Worker: fleetapi.DeskWorker(s.Name), Phase: "open"})
			firstFrom(r, ops)
		}
		return s, err
	})
	handle("PATCH "+fleetapi.PathDesk+"/{name}", func(r *http.Request) (any, error) {
		var in fleetapi.DeskUpdate
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if err := gateSession(r, ops, d, r.PathValue("name")); err != nil {
			return nil, err
		}
		return d.Update(r.Context(), r.PathValue("name"), in)
	})
	handle("DELETE "+fleetapi.PathDesk+"/{name}", func(r *http.Request) (any, error) {
		if err := gateSession(r, ops, d, r.PathValue("name")); err != nil {
			return nil, err
		}
		s, _ := deskSession(r.Context(), d, r.PathValue("name"))
		if err := d.End(r.Context(), r.PathValue("name")); err != nil {
			return nil, err
		}
		if isTerminal(s) {
			recordTerminal(r, ops, term.Event{Worker: fleetapi.DeskWorker(s.Name), Phase: "close", How: "ended"})
		}
		deskMemoryOf(ops).ended(r.PathValue("name"))
		queueOf(ops).forget(r.PathValue("name"))
		return map[string]bool{"ok": true}, nil
	})
	handle("POST "+fleetapi.PathDesk+"/{name}"+fleetapi.PathDeskTell, func(r *http.Request) (any, error) {
		var in fleetapi.DeskTell
		if err := body(r, &in); err != nil {
			return nil, err
		}
		asLead(r, &in.From)
		in.From = who.Clean(in.From)
		if in.From == "" {
			// It is told who to answer, so it must be someone.
			return nil, badRequest{errors.New("from is required: the name the session answers with `fleetctl tell`")}
		}
		var out fleetapi.DeskTold
		if a, err := opsAs[answerable](ops); err == nil && !a.CanAnswer(in.From) && strings.TrimSpace(in.Text) != "" {
			in.Text = fmt.Sprintf("(from %s: no reply path)\n%s", in.From, in.Text)
			out.Warning = fmt.Sprintf("replies will not reach %s: fleetd knows no such agent or session. To get them, send with --from operator (they wait in the operator's inbox), or as a session that has given a task (fleetctl run)", in.From)
		}
		if w, err := opsAs[writes](ops); err == nil && strings.TrimSpace(in.Text) != "" {
			in.Text = w.Writer(r.Context(), in.From, time.Now()) + "\n" + who.Quote(in.Text)
		}
		if err := tellGated(r, ops, d, r.PathValue("name"), in.From, in.Text); err != nil { // the gate, of the session it finds
			return nil, err
		}
		out.OK = true
		return out, nil
	})
	handle("GET "+fleetapi.PathDeskDirs, func(r *http.Request) (any, error) {
		dirs := d.Dirs(r.URL.Query().Get("prefix"))
		if dirs == nil {
			dirs = []string{}
		}
		return map[string][]string{"dirs": dirs}, nil
	})
	handle("POST "+fleetapi.PathDeskWorkspaces, func(r *http.Request) (any, error) {
		var in fleetapi.DeskWorkspaceCreate
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return d.CreateWorkspace(r.Context(), in)
	})
	handle("PATCH "+fleetapi.PathDeskWorkspaces+"/{id}", func(r *http.Request) (any, error) {
		var in fleetapi.DeskWorkspaceUpdate
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return d.UpdateWorkspace(r.Context(), r.PathValue("id"), in)
	})
	handle("DELETE "+fleetapi.PathDeskWorkspaces+"/{id}", func(r *http.Request) (any, error) {
		if r.URL.Query().Get("end") == "1" { // it ends the sessions in it, so each asks
			l, err := d.Changes(r.Context(), "", 0)
			if err != nil {
				return nil, err
			}
			for _, s := range l.Sessions {
				if s.Workspace == r.PathValue("id") {
					if err := gateSession(r, ops, d, s.Name); err != nil {
						return nil, err
					}
				}
			}
		}
		if err := d.DeleteWorkspace(r.Context(), r.PathValue("id"), r.URL.Query().Get("end") == "1"); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	})
	handleW("POST "+fleetapi.PathDeskPaste, func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := r.URL.Query()
		session, file := q.Get("session"), q.Get("file")
		if session == "" || file == "" {
			return nil, badRequest{errors.New("paste: session and file are required")}
		}
		var tarred bool
		switch q.Get("kind") {
		case "", "file":
		case "tar":
			tarred = true
		default:
			return nil, badRequest{fmt.Errorf("paste: kind %q: want file or tar", q.Get("kind"))}
		}
		if r.ContentLength > fleetapi.DeskMaxPaste {
			return nil, tooLarge{fmt.Errorf("paste: %d MB is more than %d MB", r.ContentLength>>20, fleetapi.DeskMaxPaste>>20)}
		}
		if err := gateSession(r, ops, d, session); err != nil {
			return nil, err
		}
		return d.Paste(r.Context(), session, file, tarred, r.Body)
	})
	handleW("GET "+fleetapi.PathDeskFile, func(w http.ResponseWriter, r *http.Request) (any, error) {
		// Any file of fleetd's account is what a terminal reads too: the same gate. No client of the desk
		// fetches a session's pictures or attachments here, so nothing is let through without it.
		if err := mayTerminal(r, ops); err != nil {
			return nil, err
		}
		f, fi, err := d.File(r.URL.Query().Get("path"))
		if err != nil {
			return nil, err
		}
		defer f.Close()
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filepath.Base(f.Name())}))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, "", fi.ModTime(), f) // octet-stream unless its bytes say otherwise
		return streamed{}, nil
	})
}

// conflict is an error the API answers 409.
type conflict struct{ error }

// namedConflict is a conflict with a word in "code" by which a client knows it.
type namedConflict struct {
	error
	code string
}

func (namedConflict) Is(t error) bool { return t == daemon.ErrConflict }

func (conflict) Is(t error) bool { return t == daemon.ErrConflict }

// tooLarge is an error the API answers 413.
type tooLarge struct{ error }

// deskErr is the desk's error as the API answers it.
func deskErr(err error) error {
	switch {
	case errors.Is(err, desk.ErrNoSession):
		return notFound{err}
	case errors.Is(err, desk.ErrInvalid):
		return badRequest{err}
	case errors.Is(err, desk.ErrNotEmpty), errors.Is(err, desk.ErrTaken):
		return conflict{err}
	case errors.Is(err, desk.ErrTooLarge):
		return tooLarge{err}
	case errors.Is(err, desk.ErrNotTaking): // of a desk that types (desk.Manager.Types), as the next
		return conflict{err}
	case errors.Is(err, desk.ErrUnsure): // never a 503: fleetctl asks again after one, and it would be there twice
		return namedConflict{err, "unsure"}
	}
	return err
}
