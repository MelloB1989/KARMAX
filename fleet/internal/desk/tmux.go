package desk

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// tmuxTimeout bounds one tmux call.
const tmuxTimeout = 15 * time.Second

// tmux runs a tmux command on the desk's server, in the sessions'
// environment. A server that is exiting (killed, or its last session
// ended) still takes a connection, then drops it unanswered: the command
// never ran, so it is asked again until a server, or none, answers.
func (m *Manager) tmux(ctx context.Context, args ...string) ([]byte, error) {
	argv := append([]string{m.Tmux}, m.tmuxArgs(args...)...)
	for range exitingTries {
		out, err := m.run(ctx, argv)
		if err == nil || !strings.Contains(err.Error(), "server exited unexpectedly") || ctx.Err() != nil {
			return out, err
		}
		time.Sleep(exitingWait)
	}
	return m.run(ctx, argv)
}

// An exiting server is waited for this long at most.
const (
	exitingTries = 50
	exitingWait  = 20 * time.Millisecond
)

// tmuxArgs starts with -u: without a UTF-8 locale (launchd, a bare unit)
// tmux prints the list's tabs as _.
func (m *Manager) tmuxArgs(args ...string) []string {
	out := []string{"-u", "-L", m.Socket}
	if m.Conf != "" {
		out = append(out, "-f", m.Conf)
	}
	return append(out, args...)
}

func (m *Manager) run(ctx context.Context, argv []string) ([]byte, error) {
	return m.runIn(ctx, "", argv)
}

// runIn is run with in on the command's stdin: every user of the host reads a command line.
func (m *Manager) runIn(ctx context.Context, in string, argv []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, tmuxTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = m.env()
	cmd.Dir = m.Home
	if in != "" {
		cmd.Stdin = strings.NewReader(in)
	}
	cmd.WaitDelay = time.Second // a server that kept a pipe must not hold the call
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.Bytes(), errors.New(msg)
	}
	return out.Bytes(), nil
}

// gone is tmux saying the server or the session is not there. A server that
// is there but did not answer (busy, refused by permissions) is not gone:
// taken for gone, every session would be forgotten.
func gone(err error) bool {
	m := err.Error()
	if strings.Contains(m, "error connecting to") {
		return strings.Contains(m, "(No such file or directory)") || strings.Contains(m, "(Connection refused)")
	}
	// "no current target" is a server without any session, asked for one of them.
	return strings.Contains(m, "no server running") || strings.Contains(m, "can't find session") || strings.Contains(m, "no current target")
}

// livingServer is the pid of the tmux server on record when that process still runs, "" when it is gone. One that is
// just exiting is waited for.
func (m *Manager) livingServer(ctx context.Context) string {
	pid, _, _ := strings.Cut(m.st.Server, ".")
	for range exitingTries {
		out, err := m.run(ctx, []string{"ps", "-o", "stat=", "-o", "comm=", "-p", pid})
		stat, comm, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
		if err != nil || strings.HasPrefix(stat, "Z") || !strings.Contains(comm, "tmux") { // or its pid is another's now
			return ""
		}
		time.Sleep(exitingWait)
	}
	return pid
}

// start makes a session, detached, in dir, running argv. When no server
// runs, it is started in a systemd scope of its own; sessions made later
// are the server's children, in its scope.
func (m *Manager) start(ctx context.Context, name, dir string, env, argv []string) error {
	// What runs in it knows its session, and where its notes go (notes.go).
	// -s and -c are formats to tmux, and #(…) in one a shell command: a name has no #, a folder may.
	args := []string{"new-session", "-d", "-s", name, "-c", literal(dir), "-x", strconv.Itoa(cols), "-y", strconv.Itoa(rows),
		"-e", "FLEET_DESK_SESSION=" + name, "-e", "FLEET_DESK_NOTES=" + m.notesDir()}
	for _, kv := range env {
		if strings.Contains(kv, "=") { // a bare name is unset in the pane, by exports
			args = append(args, "-e", kv)
		}
	}
	args = append(append(args, "--"), argv...)
	if m.SystemdRun != "" && !m.serverUp(ctx) {
		unit := m.Socket + "-" + randHex(3)
		run := []string{m.SystemdRun, "--user", "--scope", "--collect", "--quiet", "--unit=" + unit,
			"--description=fleet desk (tmux -L " + m.Socket + ")", m.Tmux}
		_, err := m.run(ctx, append(run, m.tmuxArgs(args...)...))
		if err == nil {
			return nil
		}
		if _, herr := m.tmux(ctx, "has-session", "-t", "="+name); herr == nil {
			return nil
		}
		m.logf("systemd-run: %v; the server starts in fleetd's cgroup, and a restart of fleetd will end it", err)
	}
	if _, err := m.tmux(ctx, args...); err != nil {
		return fmt.Errorf("tmux new-session: %w", err)
	}
	return nil
}

// started is start, then the server's options: it may be a new server.
func (m *Manager) started(ctx context.Context, name, dir string, env, argv []string) error {
	if err := m.start(ctx, name, dir, env, argv); err != nil {
		return err
	}
	m.optsSet = false
	m.serverOptions(ctx)
	return nil
}

// ServerOptions is what the desk's tmux server is set to, whatever the
// operator's tmux.conf says: the mouse scrolls a session's history, no
// status line (the window names each session), Esc reaches Claude Code at
// once, programs in a session may set the clipboard of the terminal looking
// at it (OSC 52), and focus reaches them.
var ServerOptions = [][]string{
	{"set", "-g", "mouse", "on"},
	{"set", "-g", "status", "off"},
	{"set", "-g", "history-limit", "20000"},
	{"set", "-g", "focus-events", "on"},
	{"set", "-s", "escape-time", "10"},
	{"set", "-s", "set-clipboard", "on"},
	// The server outlives its last session, so a server that is gone died: it was not emptied by hand (sync).
	{"set", "-s", "exit-empty", "off"},
}

// serverOptions sets ServerOptions on the running server, once per server:
// a new server (the machine restarted, the last session ended) is set
// again. m.mu is held.
func (m *Manager) serverOptions(ctx context.Context) {
	if m.optsSet {
		if m.serverUp(ctx) {
			return
		}
		m.optsSet = false
	}
	var args []string
	for i, o := range ServerOptions {
		if i > 0 {
			args = append(args, ";")
		}
		args = append(args, o...)
	}
	if _, err := m.tmux(ctx, args...); err != nil {
		if !gone(err) {
			m.logf("set the server's options: %v", err)
		}
		return
	}
	m.optsSet = true
}

func (m *Manager) serverUp(ctx context.Context) bool {
	_, err := m.tmux(ctx, "list-sessions", "-F", "#{session_name}")
	return err == nil
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// pane is a running session as tmux says: its clients, its pane's process
// and width; busy is Claude Code's, from its session file.
type pane struct {
	clients  int
	pid      int
	cols     int
	busy     bool
	status   string    // fleetapi.Status*, when Claude Code runs in it
	statusAt time.Time // when Claude Code wrote status; zero when it did not say
	asked    bool      // it waits for an answer to something it asked
	dialog   bool      // a dialog that was opened at its terminal stands in it, /model's too: no question of its own
	version  string    // its Claude Code's version
	peer     string    // the name its Claude Code answers to as a peer
	cwd      string    // the pane's directory now
	title    string    // the pane's title, as the program in it set it
	tty      string    // its terminal
	claude   bool      // a Claude Code with a session file runs in it
	proc     int       // its process
	line     string    // what has its terminal now, as kept (run.go); "" when not told
	shown    string    // its name, as listed
	shells   bool      // its turn is over, and commands it started run on
}

// panes is every session on the server, in one call; none when no server
// runs. A pane's path and title are what runs in it chose, line ends
// included, so what counts is listed before them: they come after the first
// mark, each behind one of its own, and a mark is new with each call.
func (m *Manager) panes(ctx context.Context) (map[string]pane, error) {
	mark := randHex(16)
	m.server = ""
	out, err := m.tmux(ctx, "display-message", "-p", "#{pid}.#{start_time}", ";",
		"list-sessions", "-F", "#{session_name}\t#{session_attached}\t#{pane_pid}\t#{pane_width}\t#{pane_tty}", ";",
		"list-sessions", "-F", mark+"#{session_name}"+mark+"#{pane_current_path}"+mark+"#{pane_title}"+mark)
	if err != nil {
		if gone(err) {
			return map[string]pane{}, nil
		}
		return nil, fmt.Errorf("tmux list-sessions: %w", err)
	}
	live := map[string]pane{}
	server, rest, _ := strings.Cut(string(out), "\n")
	m.server = strings.TrimSpace(server)
	list, shown, _ := strings.Cut(rest, mark)
	for _, l := range strings.Split(strings.TrimSpace(list), "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 5 || f[0] == "" {
			continue
		}
		p := pane{tty: f[4]}
		p.clients, _ = strconv.Atoi(f[1])
		p.pid, _ = strconv.Atoi(f[2])
		p.cols, _ = strconv.Atoi(f[3])
		live[f[0]] = p
	}
	f := strings.Split(shown, mark)
	for i := 0; i+2 < len(f); i += 4 { // name, path, title, the line's end
		p, ok := live[f[i]]
		if !ok {
			continue
		}
		if p.title = f[i+2]; !hasControl(f[i+1]) {
			p.cwd = f[i+1]
		}
		live[f[i]] = p
	}
	return live, nil
}

// capture is a session's last lines, ANSI kept, after its blank padding.
func (m *Manager) capture(ctx context.Context, name string, lines int) (string, error) {
	out, err := m.tmux(ctx, "capture-pane", "-p", "-e", "-t", "="+name+":", "-S", "-"+strconv.Itoa(lines))
	if err != nil {
		return "", fmt.Errorf("capture: %w", err)
	}
	return lastLines(string(out), lines), nil
}

// lastLines is the last n lines of a capture, after its blank padding.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// paneArgv is what a session's pane runs: its command in the operator's
// login shell, and the login shell after it, so the session stays when the
// command ends. Claude Code starts with the session id the desk chose; a
// restart runs what ran last, resumed.
func (m *Manager) paneArgv(r record, restart bool) []string {
	cmd := r.Command
	if restart {
		cmd = r.current()
	}
	switch {
	case r.User != "" && cmd == runShell:
		return []string{m.Shell, "-lc", "exec " + m.userShell(r)}
	case r.User != "":
		// Never a shell of the desk's own user after it: that would undo the isolation.
		hand, take := m.handMemory(r)
		return []string{m.Shell, "-lc", hand + m.asUser(r, restart && m.comesBack(r), take) + m.afterCommand(r, m.userShell(r))}
	case cmd == runShell:
		return []string{m.Shell, "-l"}
	}
	line := cmd
	switch {
	case isClaude(cmd):
		line = claudeLine(m.Claude, cmd, r.Claude, restart && m.resumable(r.Claude))
		if m.hooks() {
			line += " --settings " + shq(m.HookSettings)
		}
		line += personaFlag(cmd, m.ownPersona())
	case restart:
		line = resumeLine(cmd, r.RunID)
	}
	// The login shell's profile may set what the session's own environment sets (a FLEET_TOKEN): its own wins.
	if ex := exports(r.Env); ex != "" {
		line = ex + "; " + line
	}
	line = m.memoryLine(r) + line
	return []string{m.Shell, "-lc", line + m.afterCommand(r, shq(m.Shell)+" -l")}
}

// asUser is a session's command as its own OS user: a login shell of that user's, with their HOME (so their own
// ~/.claude), in the session's dir, with only the session's own environment (sudo drops the desk's, and no TMUX
// names the desk's server), and no desk hooks, whose file that user cannot read. first is what its shell runs before.
func (m *Manager) asUser(r record, resume bool, first string) string {
	cmd := r.Command
	if isClaude(cmd) {
		cmd = claudeLine("claude", cmd, r.Claude, resume)
		if file := m.hookFile[r.User]; file != "" {
			cmd += " --settings " + shq(file)
		}
		if file, ok := m.personaFile.Load(r.User); ok {
			cmd += personaFlag(r.Command, file.(string))
		}
	}
	var env, unset []string
	for _, kv := range r.Env {
		if k, v, ok := strings.Cut(kv, "="); ok && envName.MatchString(k) {
			env = append(env, shq(k+"="+v))
		} else if !ok && envName.MatchString(k) {
			unset = append(unset, "-u "+shq(k)) // a bare name is unset, even past sudo's env_keep
		}
	}
	env = append(env, "FLEET_DESK_SESSION="+shq(r.Name))
	if p := m.whoFile(r.Name, r.User); p != "" {
		env = append(env, "FLEET_DESK_WHO="+shq(p))
	}
	inner := first + "cd " + shq(r.Dir) + " && exec env -u TMUX -u TMUX_PANE " + strings.Join(append(unset, env...), " ") + " " + cmd
	return shq(m.sudo()) + " -n -u " + shq(r.User) + " -H -- /bin/sh -lc " + shq(inner)
}

// userShell is a login shell of the session's own user, in its dir: what its pane falls back to.
func (m *Manager) userShell(r record) string {
	return shq(m.sudo()) + " -n -u " + shq(r.User) + " -H -- /bin/sh -lc " + shq("cd "+shq(r.Dir)+"; exec env -u TMUX -u TMUX_PANE /bin/sh -l")
}

// exports is a shell's export of env, past whatever a profile set; names that are no variable's are left out, and a
// bare name (no =) is unset.
func exports(env []string) string {
	var out, unset []string
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		switch {
		case ok && envName.MatchString(k):
			out = append(out, k+"="+shq(v))
		case !ok && envName.MatchString(k):
			unset = append(unset, k)
		}
	}
	var parts []string
	if len(out) > 0 {
		parts = append(parts, "export "+strings.Join(out, " "))
	}
	if len(unset) > 0 {
		parts = append(parts, "unset "+strings.Join(unset, " "))
	}
	return strings.Join(parts, "; ")
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// shq quotes s for a POSIX shell.
func shq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// env is the sessions' environment.
func (m *Manager) env() []string {
	if m.Env != nil {
		return m.Env
	}
	return slices.DeleteFunc(sessionEnv(os.Environ()), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(m.Hide, k)
	})
}

// systemdOwn is what systemd gives fleetd's service alone.
var systemdOwn = map[string]bool{
	"INVOCATION_ID": true, "JOURNAL_STREAM": true, "MANAGERPID": true, "MANAGERPIDFDID": true, "SYSTEMD_EXEC_PID": true,
	"NOTIFY_SOCKET": true, "WATCHDOG_PID": true, "WATCHDOG_USEC": true, "LISTEN_PID": true, "LISTEN_FDS": true,
	"LISTEN_FDNAMES": true, "MEMORY_PRESSURE_WATCH": true, "MEMORY_PRESSURE_WRITE": true, "TMUX": true, "TMUX_PANE": true,
}

// sessionEnv is fleetd's environment without what is fleetd's own: its
// FLEET_ settings, systemd's for its service, a tmux it runs in, and
// anything named like a secret. The login shell adds the operator's.
func sessionEnv(env []string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		u := strings.ToUpper(k)
		if strings.HasPrefix(k, "FLEET_") || systemdOwn[k] || strings.Contains(u, "TOKEN") || strings.Contains(u, "SECRET") ||
			strings.Contains(u, "PASSWORD") || strings.Contains(u, "API_KEY") || strings.Contains(u, "CREDENTIAL") {
			continue
		}
		out = append(out, kv)
	}
	return out
}
