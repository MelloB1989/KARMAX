package desk

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"strings"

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

// paneKind makes s, of a running session whose pane is p, a terminal once
// its command has ended and the shell after it holds the pane.
func (m *Manager) paneKind(s *fleetapi.DeskSession, p pane) {
	if s.Kind == "" && (fleetapi.IsTerminalRun(s.Run) || m.leftCommand(p.pid)) {
		s.Kind = fleetapi.DeskKindTerminal
	}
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
	m.paneKind(&s, p)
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

// ClaudeHolds is, for a caller who may not use terminals, a check that
// session name is still the Claude Code it was started as: nil while its
// pane runs its line, ErrTerminalNow once the shell after it holds the pane
// (or the pane is gone). It reads the pane's own process only, no tmux, so
// it may be asked before every key such a caller sends. A session that is a
// terminal already is ErrTerminalNow at once.
func (m *Manager) ClaudeHolds(ctx context.Context, name string) (func() error, error) {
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
		return nil, missingf("no session named %s", name)
	case r.kind() != "":
		return nil, ErrTerminalNow
	}
	out, err := m.tmux(ctx, "display-message", "-p", "-t", "="+name+":", "#{pane_pid}")
	if err != nil {
		return nil, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid <= 0 {
		return nil, missingf("%s has no pane", name)
	}
	check := func() error {
		if argv := cmdline(pid); len(argv) == 0 || !m.wrapper(argv) {
			return ErrTerminalNow
		}
		return nil
	}
	return check, check()
}
