package desk

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// A session's kind (docs/FLEET-DESK-TERMINALS.md): a terminal by its command
// (fleetapi.IsTerminal), and also by what its pane runs now. paneArgv starts
// the command in a login shell with -lc (the wrapper); once the command ends,
// the wrapper becomes the shell after it, so a session of Claude Code whose
// pane's own process is no longer the wrapper holds a shell, or what was typed
// there: a terminal, until a restart brings Claude Code back.

// ErrTerminalNow is a session that was Claude Code and is a terminal now:
// Claude Code ended, and a shell holds its pane.
var ErrTerminalNow = errors.New("the session is a terminal now: Claude Code has ended in it")

// NoTerminals is fleet.yaml's desk.terminals: false. A Claude Code session
// started from now on has no shell after Claude Code: its pane says that
// Claude Code ended, and waits. Safe to call while the desk runs.
func (m *Manager) NoTerminals() { m.noShell.Store(true) }

// kind is r's kind as recorded: its command's, or a terminal when what ran
// in it last (Run) is no plain Claude Code. A running session's pane may say
// more (paneKind).
func (r record) kind() string {
	if kindOf(r.Command) == "" && fleetapi.IsTerminalRun(r.Run) {
		return fleetapi.DeskKindTerminal
	}
	return kindOf(r.Command)
}

// leftCommand says that the pane whose own process is pid no longer runs the
// line paneArgv started it with: the shell after it does, or what replaced
// it. False when the process cannot be read.
func (m *Manager) leftCommand(pid int) bool {
	if pid <= 0 {
		return false
	}
	argv := cmdline(pid)
	return len(argv) > 0 && !m.wrapper(argv)
}

// started is the line r's pane's wrapper runs: Line, kept at its start. A
// record from before Line was kept: what a restart would run (its Run may be
// stale, which errs to a terminal, until the next start).
func (r record) started() string {
	return cmp.Or(r.Line, r.current())
}

// paneKind is s's kind, of a running session r whose pane is p, by what
// holds the pane now rather than what was recorded (Run, which only follows
// after Settle and may be stale): while the wrapper holds the pane, the kind
// is its command's, whatever runs in front of it; once the wrapper has left
// (the shell after the command, or what replaced it), a terminal.
func (m *Manager) paneKind(s *fleetapi.DeskSession, r record, p pane) {
	switch {
	case m.leftCommand(p.pid):
		s.Kind = fleetapi.DeskKindTerminal
	case m.holdsCommand(p.pid):
		s.Kind = kindOf(r.Command)
	}
}

// holdsCommand says that the pane whose own process is pid still runs the
// line paneArgv started it with (the wrapper).
func (m *Manager) holdsCommand(pid int) bool {
	if pid <= 0 {
		return false
	}
	argv := cmdline(pid)
	return len(argv) > 0 && m.wrapper(argv)
}

// viewNow is r as the list shows it, with what its pane p runs now.
func (m *Manager) viewNow(r record, p pane, up bool) fleetapi.DeskSession {
	s := r.view()
	if !up {
		return s
	}
	s.Running = true
	if s.Run = cleanLabel(p.shown); s.Run == "" {
		s.Run = cleanLabel(cliOf(cmp.Or(p.line, r.current())))
	}
	m.paneKind(&s, r, p)
	return s
}

// afterCommand is what a session's pane runs once its command ends: the
// login shell (shell, quoted), or, for Claude Code on a desk without
// terminals (NoTerminals), a line that says so and waits in the wrapper,
// which takes no keys; ending the session, or a restart, starts anew.
func (m *Manager) afterCommand(r record, shell string) string {
	if !m.noShell.Load() || fleetapi.IsTerminal(r.Command) {
		return "; exec " + shell
	}
	return "; printf '\\n%s\\n' " + shq("Claude Code has ended. This host gives no shell after it (fleet.yaml desk.terminals: false): end the session, or start a new one.") +
		"; trap '' INT QUIT TSTP; while :; do sleep 3600; done"
}

// backToCommand is, on a desk without terminals, a Claude Code session that
// a restart brings back as Claude Code rather than as what last ran in it (a
// shell from before the setting): true when r changed.
func (m *Manager) backToCommand(r *record) bool {
	if !m.noShell.Load() || fleetapi.IsTerminal(r.Command) || !fleetapi.IsTerminalRun(r.Run) {
		return false
	}
	r.Run, r.RunID = "", ""
	return true
}

// ErrOtherPanes is a Claude Code session with another window or pane than
// its own: a caller who may not use terminals is refused it, since what they
// would see and type into may be no Claude Code.
var ErrOtherPanes = errors.New("the session has another window or pane than its Claude Code's")

// claudePane is the one pane of session name, while it runs the Claude Code
// it was started as: its id and its process. ErrTerminalNow when it is a
// terminal, ErrOtherPanes when it has another window or pane.
func (m *Manager) claudePane(ctx context.Context, name string) (id string, pid int, err error) {
	m.mu.Lock()
	m.loadAll()
	i := m.find(name)
	var r record
	if i >= 0 {
		r = m.st.Sessions[i]
	}
	m.mu.Unlock()
	switch {
	case i < 0:
		return "", 0, missingf("no session named %s", name)
	case kindOf(r.Command) != "":
		return "", 0, ErrTerminalNow
	}
	out, err := m.tmux(ctx, "display-message", "-p", "-t", "="+name+":", "#{pane_id} #{pane_pid} #{session_windows} #{window_panes}")
	if err != nil {
		return "", 0, err
	}
	f := strings.Fields(string(out))
	if len(f) != 4 || !strings.HasPrefix(f[0], "%") {
		return "", 0, missingf("%s has no pane", name)
	}
	if pid, err = strconv.Atoi(f[1]); err != nil || pid <= 0 {
		return "", 0, missingf("%s has no pane", name)
	}
	if f[2] != "1" || f[3] != "1" {
		return "", 0, ErrOtherPanes
	}
	if !m.holdsCommand(pid) {
		return "", 0, ErrTerminalNow
	}
	return f[0], pid, nil
}

// ClaudeHolds is, for a caller who may not use terminals, a check that
// session name is still the Claude Code it was started as: nil while its
// one pane runs its line, ErrTerminalNow once the shell after it holds the
// pane (or the pane is gone). It reads the pane's own process only, no tmux,
// so it may be asked before every key such a caller sends. A session that is
// a terminal already, or has another window or pane, is refused at once.
func (m *Manager) ClaudeHolds(ctx context.Context, name string) (func() error, error) {
	_, pid, err := m.claudePane(ctx, name)
	if err != nil {
		return nil, err
	}
	return func() error {
		if !m.holdsCommand(pid) {
			return ErrTerminalNow
		}
		return nil
	}, nil
}

// ClaudeKeys is how a caller who may not use terminals types into session
// name: never through a tmux client of theirs (whose prefix key, command
// prompt, menus and mouse are tmux's own), but each write, in order, as
// literal bytes into the one pane that was checked, by its id (send-keys
// -H), after ClaudeHolds' check. A write that finds the session with
// another window or pane, or no longer Claude Code, is ErrOtherPanes or
// ErrTerminalNow, and the caller is cut off; the bytes of such a write went
// to the checked pane, which still ran Claude Code a moment before.
func (m *Manager) ClaudeKeys(ctx context.Context, name string) (func([]byte) error, error) {
	id, pid, err := m.claudePane(ctx, name)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	return func(b []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if !m.holdsCommand(pid) {
			return ErrTerminalNow
		}
		for len(b) > 0 {
			n := min(len(b), 4096)
			args := make([]string, 0, n+12)
			args = append(args, "display-message", "-p", "-t", id, "#{session_name} #{session_windows} #{window_panes}", ";", "send-keys", "-H", "-t", id)
			for _, c := range b[:n] {
				args = append(args, strconv.FormatUint(uint64(c)|0x100, 16)[1:])
			}
			out, err := m.tmux(ctx, args...)
			if err != nil {
				return err
			}
			if f := strings.Fields(string(out)); len(f) != 3 || f[0] != name || f[1] != "1" || f[2] != "1" {
				return ErrOtherPanes
			}
			b = b[n:]
		}
		return nil
	}, nil
}
