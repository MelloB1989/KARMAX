package desk

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// What runs in a session now, kept once it held for Settle in raw mode, and the line a restart runs to bring it back.

// DefaultSettle is how long what runs must hold before the record keeps it.
const DefaultSettle = 10 * time.Second

// runShell is a record's Run for a shell at its prompt.
const runShell = fleetapi.RunShell

// seenRun is what a look found: the line, the session its program holds, where it runs.
type seenRun struct{ line, id, cwd string }

type pendingRun struct {
	seenRun
	since time.Time
}

// current is the line a restart runs: what runs now, else what was launched.
func (r record) current() string {
	if r.Run != "" {
		return r.Run
	}
	return r.Command
}

func (m *Manager) settle() time.Duration {
	if m.Settle > 0 {
		return m.Settle
	}
	return DefaultSettle
}

// look is the line to keep for what has p's terminal now (runShell at a prompt or under a job), its name as shown, and the process whose tree holds it.
func (m *Manager) look(p pane, r record) (line, shown string, root int, ok bool) {
	if p.pid <= 0 {
		return "", "", 0, false
	}
	fg, ok := fgGroup(p.pid)
	if !ok || fg <= 0 {
		return "", "", 0, false
	}
	if fg == p.pid {
		argv := cmdline(p.pid)
		switch {
		case len(argv) == 0:
			return "", "", 0, false
		case m.wrapper(argv): // the line it was started with still runs
			return r.current(), cliOf(r.current()), p.pid, true
		case isShellName(argv[0]):
			return runShell, runShell, p.pid, true
		}
	}
	argv := cmdline(fg)
	if len(argv) == 0 {
		return "", "", 0, false
	}
	argv = program(argv)
	if filepath.Base(argv[0]) == "claude" {
		argv = claudeArgv(argv[1:])
	}
	if !rawTTY(p.tty) { // a job (a build): shown running, but its shell is what comes back
		return runShell, filepath.Base(argv[0]), p.pid, true
	}
	return shellLine(argv), filepath.Base(argv[0]), fg, true
}

// claudeDrop is Claude Code's flags a resume replaces: its session's, print mode's, and the desk's own settings.
var claudeDrop = map[string]bool{"--resume": true, "-r": true, "--session-id": true, "--continue": false, "-c": false,
	"--fork-session": false, "--print": false, "-p": false, "--settings": true}

// claudeArgv is a typed claude's line as a restart takes it: its flags, never its prompt.
func claudeArgv(args []string) []string {
	return append([]string{"claude"}, leadingFlags(args, claudeDrop)...)
}

// wrapper is paneArgv's login shell with -lc, still running the line it was started with.
func (m *Manager) wrapper(argv []string) bool {
	return len(argv) >= 3 && argv[1] == "-lc" && filepath.Base(argv[0]) == filepath.Base(m.Shell)
}

var shells = []string{"sh", "ash", "dash", "bash", "zsh", "ksh", "mksh", "fish", "tcsh", "csh", "nu", "elvish"}

func isShellName(arg0 string) bool {
	return slices.Contains(shells, filepath.Base(strings.TrimPrefix(arg0, "-")))
}

// interpreter runs a script given by path: one started by its #! line is the program typed.
var interpreter = regexp.MustCompile(`^(node|nodejs|bun|deno|python[0-9.]*|ruby|perl|php|sh|bash|dash|zsh)$`)

// program is argv as typed: an interpreter and a #! script's absolute path become the script's name.
func program(argv []string) []string {
	if !interpreter.MatchString(filepath.Base(argv[0])) {
		return argv
	}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if strings.HasPrefix(a, "-") {
			continue
		}
		if filepath.IsAbs(a) && filepath.Ext(a) == "" {
			return append([]string{filepath.Base(a)}, argv[i+1:]...)
		}
		break
	}
	return argv
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellLine is argv as a shell line, each word quoted when it needs to be.
func shellLine(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		if plainWord.MatchString(a) {
			q[i] = a
		} else {
			q[i] = shq(a)
		}
	}
	return strings.Join(q, " ")
}

// words is a simple command line's words; false for one only the shell can read (a pipe, a list, an expansion).
func words(line string) ([]string, bool) {
	var out []string
	var w strings.Builder
	in, quote := false, byte(0)
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else {
				w.WriteByte(c)
			}
		case quote == '"':
			switch c {
			case '"':
				quote = 0
			case '$', '`':
				return nil, false
			case '\\':
				if i+1 < len(line) && strings.IndexByte(`"\$`+"`", line[i+1]) >= 0 {
					i++
				}
				w.WriteByte(line[i])
			default:
				w.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote, in = c, true
		case c == '\\':
			if i+1 >= len(line) {
				return nil, false
			}
			i++
			w.WriteByte(line[i])
			in = true
		case c == ' ' || c == '\t':
			if in {
				out = append(out, w.String())
				w.Reset()
				in = false
			}
		case strings.IndexByte("|&;<>()$`*?[]{}~#\n", c) >= 0:
			return nil, false
		default:
			w.WriteByte(c)
			in = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if in {
		out = append(out, w.String())
	}
	return out, len(out) > 0
}

// cliOf is the program a line runs, by name.
func cliOf(line string) string {
	if line == runShell {
		return runShell
	}
	if w, ok := words(line); ok {
		return filepath.Base(w[0])
	}
	f := strings.Fields(line)
	if len(f) == 0 {
		return ""
	}
	return filepath.Base(strings.Trim(f[0], `'"`))
}

// agyDrop is agy's flags that choose a conversation or carry a prompt, which a resume drops (true: takes a value).
var agyDrop = map[string]bool{"-c": false, "--continue": false, "-r": true, "--resume": true, "--conversation": true,
	"-i": true, "--prompt-interactive": true, "-p": true, "--print": true, "--prompt": true, "--new-project": false}

// resumeLine brings line back after a restart: agy in the conversation it held, anything else as it is.
func resumeLine(line, id string) string {
	argv, ok := words(line)
	if !ok || filepath.Base(argv[0]) != "agy" || !sessionID.MatchString(id) {
		return line // not agy, or it held no conversation yet
	}
	return shellLine(slices.Concat(argv[:1], leadingFlags(argv[1:], agyDrop), []string{"--conversation", id}))
}

// leadingFlags is args' flags, with their values, up to the first other word, less those in drop; never a sentence.
func leadingFlags(args []string, drop map[string]bool) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" || a == "--" || strings.ContainsAny(a, " \t\n") {
			break
		}
		name, _, eq := strings.Cut(a, "=")
		next := !eq && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-")
		if takes, gone := drop[name]; gone {
			if takes && next {
				i++
			}
			continue
		}
		if next && strings.ContainsAny(args[i+1], " \t\n") {
			break // a prompt, or a value that is one: neither is kept
		}
		out = append(out, a)
		if next {
			out = append(out, args[i+1])
			i++
		}
	}
	return out
}

// heldID is the session the program in root's tree holds open: agy locks its conversation's presence file.
func (m *Manager) heldID(cli string, root int) string {
	if cli != "agy" || m.AgyDir == "" {
		return ""
	}
	dir := filepath.Join(m.AgyDir, "presence") + "/"
	return openUnder(root, func(path string) string {
		rest, ok := strings.CutPrefix(path, dir)
		if !ok {
			return ""
		}
		id, ok := strings.CutSuffix(rest, ".lock")
		if !ok || !sessionID.MatchString(id) {
			return ""
		}
		return id
	})
}

// openUnder is the first answer match gives for a file open in root's tree.
func openUnder(root int, match func(path string) string) string {
	queue, seen := []int{root}, 0
	for len(queue) > 0 && seen < 64 {
		p := queue[0]
		queue = queue[1:]
		seen++
		fds, _ := os.ReadDir("/proc/" + strconv.Itoa(p) + "/fd")
		for _, fd := range fds {
			if target, err := os.Readlink("/proc/" + strconv.Itoa(p) + "/fd/" + fd.Name()); err == nil {
				if v := match(target); v != "" {
					return v
				}
			}
		}
		queue = append(queue, children(p)...)
	}
	return ""
}

// follow sets p's line at once and keeps it in r once it has held for Settle; true when r changed (m.mu held).
func (m *Manager) follow(r *record, p *pane) bool {
	line, shown, root, ok := m.look(*p, *r)
	if !ok {
		return false
	}
	p.line, p.shown = line, shown
	cwd, err := os.Readlink("/proc/" + strconv.Itoa(root) + "/cwd")
	if err != nil || !filepath.IsAbs(cwd) {
		cwd = p.cwd
	}
	now := seenRun{line: line, cwd: cwd}
	if !isClaude(line) {
		now.id = m.heldID(cliOf(line), root)
	}
	kept := seenRun{line: r.current(), id: r.RunID, cwd: r.Cwd}
	if now.line == kept.line && now.id == "" {
		now.id = kept.id // starting, or between conversations: the last one stands
	}
	if m.pending == nil {
		m.pending = map[string]pendingRun{}
	}
	if now == kept {
		delete(m.pending, r.Name)
		return false
	}
	pd, ok := m.pending[r.Name]
	if !ok || pd.seenRun != now {
		m.pending[r.Name] = pendingRun{seenRun: now, since: m.Now()}
		return false
	}
	if m.Now().Sub(pd.since) < m.settle() {
		return false
	}
	delete(m.pending, r.Name)
	if now.line != kept.line {
		m.logf("%s: now runs %s", r.Name, cliOf(now.line))
		if isClaude(kept.line) && !isClaude(now.line) {
			m.forgetNote(r.Name) // its Claude Code is gone, and what it asked with it
		}
	}
	r.Run, r.RunID, r.Cwd = now.line, now.id, now.cwd
	return true
}

// restoreDir is where a restart starts r: where it ran last, else its own.
func restoreDir(r record) (string, bool) {
	for _, d := range []string{r.Cwd, r.Dir} {
		if fi, err := os.Stat(d); d != "" && err == nil && fi.IsDir() {
			return d, true
		}
	}
	return "", false
}

// fgGroup is the foreground process group of pid's terminal (stat's 8th field).
func fgGroup(pid int) (int, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 6 {
		return 0, false
	}
	n, err := strconv.Atoi(f[5])
	return n, err == nil
}

// cmdline is a process's argv.
func cmdline(pid int) []string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
}
