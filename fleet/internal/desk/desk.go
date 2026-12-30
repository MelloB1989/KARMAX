// Package desk is the operator's tmux sessions on fleetd's own machine: each
// runs a command in a directory, Claude Code by default, on a tmux server of
// the desk's own (tmux -L fleet-desk), never the operator's default one.
//
// The server is started in a systemd scope of its own, outside fleetd's
// cgroup, so that restarting fleetd does not end it; on macOS it leads a
// session of its own, outside fleetd's process group, which is what launchd
// ends with fleetd. After the machine
// restarts, every session is made again, in its order, running what ran in
// it last where it ran (run.go): Claude Code and agy resumed in their
// sessions, a shell in its directory. The record is desk.json in fleetd's state
// directory, with the boot it was written in: a session missing on the same
// boot was closed by the operator, and is forgotten.
package desk

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/term"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// ErrNoSession is a name the desk has no session by.
var ErrNoSession = errors.New("no desk session")

// ErrInvalid is a request the desk refuses: a directory that is not one.
var ErrInvalid = errors.New("invalid desk request")

type invalid struct{ error }

func (invalid) Is(t error) bool { return t == ErrInvalid }

func invalidf(format string, a ...any) error { return invalid{fmt.Errorf(format, a...)} }

// missing is a thing the desk does not have, as ErrNoSession answers it.
type missing struct{ error }

func (missing) Is(t error) bool { return t == ErrNoSession }

func missingf(format string, a ...any) error { return missing{fmt.Errorf(format, a...)} }

// Every new session's window, until a typist's terminal sizes it.
const cols, rows = 200, 50

// SyncEvery is how often Run looks at the sessions on its own: a server
// found gone, Claude Code's session followed.
var SyncEvery = 30 * time.Second

// Manager is the desk. New fills in its defaults; tests change them.
type Manager struct {
	// Persona, when set, is how the assistant speaks: a text for the system
	// prompt of every Claude Code the desk starts, "" for none.
	Persona func() (string, error)
	// MemoryURL is where the hooks of sessions find fleetd, and MemorySecret
	// what their keys are made with; without them no session asks for memory.
	MemoryURL    string
	MemorySecret []byte
	// MayRecall says that somebody has a right to memory, so that sessions are told how to search it.
	MayRecall   func() bool
	personaFile sync.Map // by OS user, the file of another user's sessions

	Socket string // tmux -L
	State  string // desk.json
	Tmux   string // the tmux binary
	// Conf is the server's config (tmux -f); "" is the operator's own.
	Conf string
	// Shell is the login shell every command runs in, so that its PATH and
	// environment are the operator's.
	Shell string
	// Claude is Claude Code's command, found on the login shell's PATH.
	Claude string
	// WT is worktrunk's command (a session on a branch starts in its
	// worktree), found the same way; "" is wt.
	WT string
	// ClaudeDir is Claude Code's own (~/.claude): sessions/ says which
	// session each claude process runs, projects/ which ones can resume.
	ClaudeDir string
	// AgyDir is agy's own (~/.gemini/antigravity-cli): presence/ has a lock per open conversation.
	AgyDir string
	Home   string
	// Settle is how long what runs must hold before the record keeps it; 0 is DefaultSettle.
	Settle time.Duration
	// SystemdRun, when set, starts the tmux server in a scope of its own
	// (systemd-run --user --scope), outside fleetd's cgroup: a restart of
	// fleetd ends everything in that. "" starts it plainly.
	SystemdRun string
	// Hide are variables of fleetd's that no session gets, whatever their names.
	Hide []string
	// BootID is this boot's id.
	BootID func() string
	// Env is the sessions' environment; nil is fleetd's, without what is
	// fleetd's own (sessionEnv).
	Env  []string
	Now  func() time.Time
	Log  func(format string, args ...any)
	Host string // the machine, as the list names it

	// PasteDir is where pasted files are written (PathDeskPaste); "" is
	// desk-paste beside State.
	PasteDir string
	// HookScript and HookSettings are Claude Code's hooks (notes.go),
	// written by fleetd; "" runs Claude Code without them. Notes is where
	// the hooks leave their notes; "" is desk-notes beside State.
	HookScript, HookSettings, Notes string
	// noShell is fleet.yaml's desk.terminals: false (NoTerminals, kind.go).
	noShell atomic.Bool
	// AtHost is who works at this machine itself (customize.yaml's people: host); nil: nobody is known.
	AtHost        func() who.Person
	whoMu, saidMu sync.Mutex
	enters        map[string]enter // under saidMu
	sent          sentLog
	// Relay sends a message to the Claude Code session named to on this
	// machine, from another session (Tell); nil and nobody can.
	Relay func(ctx context.Context, to, from, text string) error
	// RelayAs is Relay for a session of another OS user, sent as that user: their sessions are theirs to reach.
	RelayAs func(ctx context.Context, user, to, from, text string) error
	// Types makes Tell type the message, as its person's own words (Say): no relay, no model, and no word of who sent it.
	Types bool
	// Told, when set, is called with each message that Tell sends to a session,
	// right before it goes: the session's hook can ask about it at once.
	Told func(session, text string)
	// Sudo runs a session's work as its own user (record.User); "" is sudo.
	Sudo string

	mu     sync.Mutex
	st     state
	loaded bool

	notes    noteCache             // each session's note (notes.go)
	pending  map[string]pendingRun // what runs, until it has held (run.go)
	snap     snapshot              // the list the long poll answers with (watch.go)
	branches branchCache           // cwd → git branch
	held     heldCache             // what each tree holds open, where that is slow (run.go)
	swept    time.Time             // pastes were last swept
	server   string                // the tmux server panes last saw, as "pid.start", "" for none (m.mu)
	optsSet  bool                  // the server's options are set (serverOptions)
	models   modelList
	saying   sayLocks             // one message at a time into a session (say.go)
	stopped  map[string]time.Time // when a stop of a session's answer was last done (stop.go; m.mu)
	draftMu  sync.Mutex
	drafts   map[string]draft     // what stands in input boxes, by session (stash.go)
	stashAt  map[string]time.Time // when a ctrl+s was last pressed there, or was to be (stash.go)
	gates    userGates            // calls as sessions' own users (bounded.go)
	laying   userGates            // those with files, which may take long (files.go)
	files    userFiles            // their Claude Code session files, as last read (bounded.go)
	hookFile map[string]string    // each user's hooks' settings file, written before a start (m.mu)
	asked    map[string]*comeback // chat sessions on their way back after a boot, by name (m.mu)
}

// state is desk.json.
type state struct {
	Boot string `json:"boot_id"`
	// Server is the tmux server the sessions run on, once it is set to outlive its last session (ServerOptions).
	Server     string      `json:"tmux_server,omitempty"`
	Workspaces []workspace `json:"workspaces"` // in their order
	Sessions   []record    `json:"sessions"`   // in their order
	// Owners are the logins that ever had a session as an OS user, "" for the
	// desk's own: the files of theirs outlive the sessions.
	Owners map[string][]string `json:"owners,omitempty"`
	// Lost are the lost words that nobody was told of yet (stash.go).
	Lost []LostWords `json:"lost_words,omitempty"`
}

// owned notes whose a session is.
func (s *state) owned(r record) {
	if o := strings.ToLower(r.Owner); !slices.Contains(s.Owners[r.User], o) {
		if s.Owners == nil {
			s.Owners = map[string][]string{}
		}
		s.Owners[r.User] = append(s.Owners[r.User], o)
	}
}

// Owners are the logins that ever had a session as an OS user.
func (m *Manager) Owners(user string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadAll()
	return slices.Clone(m.st.Owners[user])
}

// workspace is a group of sessions shown together.
type workspace struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Layout  string    `json:"layout"`
	Created time.Time `json:"created"`
}

// record is a session as the desk keeps it.
type record struct {
	Name     string    `json:"name"`
	Dir      string    `json:"dir"`
	Command  string    `json:"command"`
	Order    int       `json:"order"`
	Created  time.Time `json:"created"`
	Claude   string    `json:"claude_session,omitempty"`
	Restored time.Time `json:"restored,omitzero"`
	// Error is why a restart could not bring it back. It stays so, listed,
	// until it is ended.
	Error string `json:"error,omitempty"`
	// Workspace is the id of the workspace it is in; Label the name the
	// operator gave it.
	Workspace string `json:"workspace,omitempty"`
	Label     string `json:"label,omitempty"`
	// Run, RunID and Cwd are what runs in it now, the session it holds, and where: what a restart brings back (run.go).
	Run   string `json:"run,omitempty"`
	RunID string `json:"run_session,omitempty"`
	Cwd   string `json:"cwd,omitempty"`
	// Line is the line its pane's wrapper was started with: its command, or what a restart brought back
	// (kind.go). While the wrapper holds the pane, that runs, whatever Run says.
	Line string `json:"line,omitempty"`
	// Env is its own environment, on top of the desk's: names and paths, never a secret's value.
	Env []string `json:"env,omitempty"`
	// User is the OS user its command runs as, through sudo; "" is the desk's own.
	User string `json:"user,omitempty"`
	// Owner is the login whose request to the chat API made it; "" is one of the desk's own.
	Owner string `json:"owner,omitempty"`
	// Device is the StableID that request came from, and Groups the groups of customize.yaml that let it in, none for an admin's.
	Device string   `json:"device,omitempty"`
	Groups []string `json:"groups,omitempty"`
	// Aside is what is put away of the words in its input box (stash.go).
	Aside *aside `json:"aside,omitempty"`
}

// hookSettingsFile is new with each change of hooks: a running session keeps the file it was started with.
const hookSettingsFile = "desk-hooks-v5.json"

// New is the desk on tmux socket, its record in stateDir.
func New(socket, stateDir string) *Manager {
	home, _ := os.UserHomeDir()
	host, _ := os.Hostname()
	m := &Manager{Socket: socket, State: filepath.Join(stateDir, "desk.json"), Tmux: "tmux", Shell: loginShell(),
		Claude: "claude", ClaudeDir: filepath.Join(home, ".claude"), AgyDir: filepath.Join(home, ".gemini", "antigravity-cli"), Home: home, BootID: bootID, Now: time.Now, Host: host,
		HookScript: filepath.Join(stateDir, "desk-hook.sh"), HookSettings: filepath.Join(stateDir, hookSettingsFile)}
	if p, err := exec.LookPath("systemd-run"); err == nil {
		m.SystemdRun = p
	}
	return m
}

// loginShell is the operator's: $SHELL, or /etc/passwd's, or sh.
func loginShell() string {
	if s := os.Getenv("SHELL"); s != "" {
		return s
	}
	if b, err := os.ReadFile("/etc/passwd"); err == nil {
		uid := fmt.Sprint(os.Getuid())
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Split(l, ":"); len(f) >= 7 && f[2] == uid && f[6] != "" {
				return f[6]
			}
		}
	}
	return "/bin/sh"
}

func (m *Manager) logf(format string, args ...any) {
	if m.Log != nil {
		m.Log("desk: "+format, args...)
	}
}

// Run brings the desk back after the machine restarted, then looks at it
// every SyncEvery, until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	woke := make(chan struct{})
	go func() { m.wake(ctx); close(woke) }()
	defer func() { <-woke }() // Run is over only once nothing it started runs
	var last string
	t := time.NewTicker(SyncEvery)
	defer t.Stop()
	for {
		why := ""
		if err := m.Sync(ctx); err != nil {
			why = err.Error()
		}
		m.mu.Lock()
		m.serverOptions(ctx)
		m.sweep()
		m.mu.Unlock()
		m.allBack(ctx)
		if why != last && why != "" { // once per new failure, not every tick
			m.logf("%s", why)
		}
		last = why
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Sync brings the record and tmux in line (sync).
func (m *Manager) Sync(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, err := m.sync(ctx)
	return err
}

// sync brings the record and tmux in line, and returns what runs. On a new
// boot, or when the tmux server died, every session not running is made
// again, in order. Otherwise one not running was closed, and is forgotten.
// Each running session's Claude Code session is followed. m.mu is held.
func (m *Manager) sync(ctx context.Context) (map[string]pane, error) {
	m.loadAll()
	scanProcs()
	live, err := m.panes(ctx)
	if err != nil {
		return nil, err
	}
	changed := false
	boot := m.BootID()
	died := m.st.Server != "" && m.server != m.st.Server
	if died && m.st.Boot == boot {
		if pid := m.livingServer(ctx); pid != "" { // its sessions run on: made again, each would run twice
			return nil, fmt.Errorf("the tmux server %s still runs, but its socket is gone or another server's: kill -USR1 %s makes it again", pid, pid)
		}
		m.logf("the tmux server %s is gone: its sessions are made again", m.st.Server)
	}
	if died || m.st.Boot != boot {
		waiting := false
		for i := range m.st.Sessions {
			r := &m.st.Sessions[i]
			if _, up := live[r.Name]; up {
				continue
			}
			if r.Aside != nil {
				m.lose(r)
				changed = true
			}
			if !m.mayComeBack(*r) {
				waiting = true // at a later sync: the others do not wait for its user
				continue
			}
			m.forgetNoteAt(r.Name, m.lastAlive(r)) // its Claude Code is gone, and its turn with it
			if err := m.restore(ctx, r); err != nil {
				if ctx.Err() != nil { // fleetd is stopping: the rest come back at its next start
					m.save()
					return nil, ctx.Err()
				}
				r.Error = "not restored: " + err.Error()
				m.logf("%s: %s", r.Name, r.Error)
				continue
			}
			r.Restored, r.Error = m.Now(), ""
			dir, _ := restoreDir(*r)
			m.logf("%s: restored in %s: %s", r.Name, dir, cliOf(r.current()))
		}
		if !waiting {
			m.st.Boot, m.st.Server, m.asked = boot, "", nil
		}
		changed = true
		if live, err = m.panes(ctx); err != nil {
			m.save()
			return nil, err
		}
	} else {
		keep := m.st.Sessions[:0]
		for _, r := range m.st.Sessions {
			if _, up := live[r.Name]; up || r.Error != "" {
				keep = append(keep, r)
				continue
			}
			if r.Aside != nil {
				m.lose(&r)
			}
			m.logf("%s: closed", r.Name)
			m.forgetNote(r.Name)
			delete(m.pending, r.Name)
			changed = true
		}
		m.st.Sessions = keep
		m.renumber()
	}
	// While some still wait to be made again, the server that died stays the one on record.
	if m.st.Server == "" && m.optsSet && m.server != "" {
		m.st.Server, changed = m.server, true
	}
	for i := range m.st.Sessions {
		r := &m.st.Sessions[i]
		p, up := live[r.Name]
		if !up {
			continue
		}
		if r.Aside != nil && r.Aside.gone() {
			m.lose(r)
			changed = true
		}
		look := m.sessionOf
		if r.User != "" {
			user := r.User // the function runs later, when r may be another session's
			files := m.files.of(user, func() (map[int]claudeSession, error) { return m.userSessions(context.Background(), user) }, m.touch)
			look = func(pid int) (claudeSession, bool) { return sessionIn(files, pid) }
		}
		if c, ok := claudeUnderBy(p.pid, look); ok {
			if c.ID != r.Claude {
				r.Claude, changed = c.ID, true
			}
			p.claude, p.proc = true, c.PID
			p.busy, p.shells = c.Status == "busy", c.Status == "shell"
			p.status = claudeStatus(c.Status)
			p.dialog = p.status == fleetapi.StatusWaiting && c.WaitingFor == "dialog open"
			p.asked = p.status == fleetapi.StatusWaiting && !p.dialog
			p.version = c.Version
			if c.StatusAt > 0 {
				p.statusAt = time.UnixMilli(c.StatusAt)
			}
			if peerName.MatchString(c.Name) {
				p.peer = c.Name
			}
		}
		if m.follow(r, &p) {
			changed = true
		}
		live[r.Name] = p
	}
	if changed {
		m.save()
	}
	return live, nil
}

// restore makes r's session again after a restart: what ran in it last, where it ran, resumed.
func (m *Manager) restore(ctx context.Context, r *record) error {
	dir, ok := restoreDir(*r)
	if !ok {
		return fmt.Errorf("%s is gone", r.Dir)
	}
	if m.hookFile[r.User] == "" && r.Owner == "" && r.User != "" && isClaude(r.Command) {
		m.keepHooks(r.User, m.userHooks(r.User))
	}
	m.backToCommand(r)
	r.Line = r.current()
	return m.started(ctx, r.Name, dir, r.Env, m.paneArgv(*r, true))
}

func (m *Manager) renumber() {
	for i := range m.st.Sessions {
		m.st.Sessions[i].Order = i
	}
}

// ErrTaken is a name that another session has.
var ErrTaken = errors.New("there is a session by this name")

// Create starts a session and records it.
func (m *Manager) Create(ctx context.Context, c fleetapi.DeskCreate) (fleetapi.DeskSession, error) {
	dir, err := m.dir(c.Dir)
	if c.Owner != "" && filepath.IsAbs(c.Dir) { // the chat API checked this very folder
		dir, err = exactDir(c.Dir)
	}
	switch {
	case err != nil:
		return fleetapi.DeskSession{}, err
	case hasControl(dir):
		return fleetapi.DeskSession{}, invalidf("dir %q: a control character in its name", dir)
	}
	if b := strings.TrimSpace(c.Branch); b != "" {
		if dir, err = m.worktree(ctx, dir, b); err != nil {
			return fleetapi.DeskSession{}, err
		}
	}
	cmd := strings.TrimSpace(c.Command)
	if cmd == "" {
		cmd = "claude"
	}
	if isClaude(cmd) && (c.User == "" || c.Owner != "") { // a lead's folder is trusted by who starts it
		if err := m.Trust(ctx, c.User, trustRoot(dir)); err != nil {
			m.logf("%s: Claude Code may stop at its trust dialog: %v", dir, err)
		}
	}
	hooks := ""
	if isClaude(cmd) && c.User != "" {
		hooks = m.userHooks(c.User) // not under m.mu: it waits on that user
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if hooks != "" {
		m.keepHooks(c.User, hooks)
	}
	live, err := m.sync(ctx)
	if err != nil {
		return fleetapi.DeskSession{}, err
	}
	name := c.Name
	made := strings.TrimSpace(name) == "" && !c.Exact // named after its folder, which may be cut to fit
	if made {
		name = filepath.Base(dir)
	}
	clean := cleanName(name)
	if n := len(clean); n > fleetapi.MaxSessionName {
		if !made {
			return fleetapi.DeskSession{}, tooLong(name, utf8.RuneCountInString(name))
		}
		clean = shortName(clean, fleetapi.MaxSessionName)
	}
	switch {
	case c.Exact && clean != name:
		return fleetapi.DeskSession{}, invalidf("name %q: want at most %d letters, digits, single - and _", name, fleetapi.MaxSessionName)
	case c.Exact && m.unique(name, live) != name:
		return fleetapi.DeskSession{}, fmt.Errorf("%w: %q", ErrTaken, name)
	default:
		if name = m.unique(clean, live); len(name) > fleetapi.MaxSessionName {
			if !made {
				return fleetapi.DeskSession{}, fmt.Errorf("%w: %q, and %q has %d characters: at most %d are allowed", ErrTaken, clean, name, len(name), fleetapi.MaxSessionName)
			}
			name = m.unique(shortName(clean, fleetapi.MaxSessionName-4), live) // room for -2 to -999
		}
	}
	ws := c.Workspace
	if ws == "" {
		ws = m.st.Workspaces[0].ID
	} else if m.workspace(ws) < 0 {
		return fleetapi.DeskSession{}, invalidf("no workspace %q", ws)
	}
	r := record{Name: name, Dir: dir, Command: cmd, Order: len(m.st.Sessions), Created: m.Now(), Workspace: ws, Label: cleanLabel(c.Label), Cwd: dir, Env: slices.Clone(c.Env), User: c.User, Owner: c.Owner,
		Device: c.Device, Groups: slices.Clone(c.Groups)}
	if isClaude(cmd) && !choosesSession(cmd) {
		r.Claude = newUUID()
	}
	if c.Ready != nil { // whoever asked may have lost the right to by now
		if err := c.Ready(); err != nil {
			return fleetapi.DeskSession{}, err
		}
	}
	m.st.owned(r)
	r.Line = r.Command
	if err := m.started(ctx, r.Name, r.Dir, r.Env, m.paneArgv(r, false)); err != nil {
		return fleetapi.DeskSession{}, err
	}
	m.st.Sessions = slices.Insert(m.st.Sessions, m.endOf(ws), r)
	m.renumber()
	m.save()
	m.touch()
	m.logf("%s: started in %s: %s", r.Name, r.Dir, r.Command)
	s := r.view()
	s.Running = true
	return s, nil
}

// dir is a directory asked for: ~ expanded, relative to home, and there.
func (m *Manager) dir(d string) (string, error) {
	p := m.expand(strings.TrimSpace(d))
	fi, err := os.Stat(p)
	switch {
	case err != nil:
		return "", invalidf("dir %s: no such directory", p)
	case !fi.IsDir():
		return "", invalidf("dir %s: not a directory", p)
	}
	return p, nil
}

// cleanName is a tmux session name: letters, digits, - and _ (tmux makes
// a . or : into _ itself, and the record must say what tmux does).
func cleanName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		case r == '.' || r == ':':
			b.WriteRune('_')
		default:
			b.WriteRune('-')
		}
	}
	n := b.String()
	for strings.Contains(n, "--") {
		n = strings.ReplaceAll(n, "--", "-")
	}
	n = strings.Trim(n, "-_")
	if n == "" {
		return "desk"
	}
	return n
}

// shortName is the start of a clean name that fits in n letters.
func shortName(clean string, n int) string {
	return strings.Trim(clean[:min(len(clean), n)], "-_")
}

func tooLong(name string, n int) error {
	return invalidf("name %q has %d characters: at most %d are allowed", name, n, fleetapi.MaxSessionName)
}

// unique is name, or name-2, name-3…: one no session has, recorded or on
// the server.
func (m *Manager) unique(name string, live map[string]pane) string {
	taken := func(n string) bool {
		if _, ok := live[n]; ok {
			return true
		}
		for _, r := range m.st.Sessions {
			if r.Name == n {
				return true
			}
		}
		return false
	}
	n := name
	for i := 2; taken(n); i++ {
		n = fmt.Sprintf("%s-%d", name, i)
	}
	return n
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// End ends a session and forgets it; the rest close up the order.
func (m *Manager) End(ctx context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadAll()
	i := m.find(name)
	if i < 0 {
		return fmt.Errorf("%w %q", ErrNoSession, name)
	}
	if _, err := m.tmux(ctx, "kill-session", "-t", "="+name); err != nil && !gone(err) {
		return fmt.Errorf("end %s: %w", name, err)
	}
	m.st.Sessions = append(m.st.Sessions[:i], m.st.Sessions[i+1:]...)
	m.renumber()
	m.save()
	m.touch()
	m.forgetNote(name)
	delete(m.pending, name)
	m.logf("%s: ended", name)
	return nil
}

func (m *Manager) find(name string) int {
	for i, r := range m.st.Sessions {
		if r.Name == name {
			return i
		}
	}
	return -1
}

// maxLines bounds a screen.
const maxLines = 500

// List is every session, in order, with its screen's last lines when lines
// is above 0.
func (m *Manager) List(ctx context.Context, lines int) (fleetapi.DeskList, error) {
	l, err := m.list(ctx, lines)
	for i := range l.Sessions { // not under m.mu: it reads files that are not the desk's
		if s := &l.Sessions[i]; s.Running {
			s.Branch = m.branches.of(s.Cwd, m.Now())
		}
	}
	return l, err
}

func (m *Manager) list(ctx context.Context, lines int) (fleetapi.DeskList, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := fleetapi.DeskList{Host: m.Host, Sessions: []fleetapi.DeskSession{}}
	live, err := m.sync(ctx)
	out.Workspaces = m.workspaceViews()
	if err != nil { // tmux did not answer: what is recorded, and why no more
		for _, r := range m.st.Sessions {
			s := r.view()
			s.Error, s.Unseen = err.Error(), true
			out.Sessions = append(out.Sessions, s)
		}
		return out, nil
	}
	lines = min(lines, maxLines)
	for _, r := range m.st.Sessions {
		s := r.view()
		if p, up := live[r.Name]; up {
			s.Running, s.Clients, s.Busy, s.Cols = true, p.clients, p.busy, p.cols
			s.Shells = p.shells
			s.Status, s.Title, s.Cwd, s.Peer = p.status, cleanTitle(p.title, m.Host), p.cwd, p.peer
			line := p.line
			if line == "" {
				line = r.current()
			}
			if s.Run = cleanLabel(p.shown); s.Run == "" {
				s.Run = cleanLabel(cliOf(line))
			}
			// Claude Code that ended leaves a terminal.
			m.paneKind(&s, r, p)
			if p.claude || isClaude(line) { // notes are Claude Code's: none once it has gone
				n, at, over := m.note(r.Name)
				s.Note = standing(n, at, p)
				if p.asked {
					s.AskedAt = p.statusAt
				}
				if s.Status = turnStatus(p, over, at, m.Now()); s.Status == fleetapi.StatusBackground {
					s.Busy = false
				}
			}
			if lines > 0 {
				text, err := m.capture(ctx, r.Name, lines)
				s.At = m.Now()
				if err != nil {
					s.Error = err.Error()
				} else {
					s.Text = text
				}
			}
		}
		out.Sessions = append(out.Sessions, s)
	}
	return out, nil
}

// kindOf is a session's kind by its command (fleetapi.IsTerminal): the same
// for a session started today and one kept in desk.json from before.
func kindOf(command string) string {
	if fleetapi.IsTerminal(command) {
		return fleetapi.DeskKindTerminal
	}
	return ""
}

func (r record) view() fleetapi.DeskSession {
	return fleetapi.DeskSession{Name: r.Name, Dir: r.Dir, Command: r.Command, Order: r.Order, Created: r.Created,
		Claude: r.Claude, Restored: r.Restored, Error: r.Error, Workspace: r.Workspace, Label: r.Label,
		User: r.User, Owner: r.Owner, OwnerDevice: r.Device, Groups: r.Groups, Kind: r.kind()}
}

// Tell delivers text to the Claude Code running in a session, as a message
// from another session (from), over Claude Code's own channel between
// sessions: it arrives beside whatever the session is doing, and the session
// answers `from` when it chooses to. A session is named by its name or, when
// only one has it, its label.
func (m *Manager) Tell(ctx context.Context, name, from, text string) error {
	return m.tell(ctx, name, from, text, nil)
}

// TellIf is Tell, with may asked of the very session the name or label
// finds, as it is at that moment, before anything reaches it: an error ends
// it there. A message that is typed asks it again right before the paste.
func (m *Manager) TellIf(ctx context.Context, name, from, text string, may func(fleetapi.DeskSession) error) error {
	if may == nil {
		return invalidf("no gate given")
	}
	return m.tell(ctx, name, from, text, may)
}

func (m *Manager) tell(ctx context.Context, name, from, text string, may func(fleetapi.DeskSession) error) error {
	if strings.TrimSpace(text) == "" {
		return invalidf("nothing to tell %s", name)
	}
	if m.Relay == nil && !m.Types {
		return invalidf("this fleetd cannot message sessions")
	}
	m.readFiles(ctx, name)
	m.mu.Lock()
	live, err := m.sync(ctx)
	var found []record
	for _, r := range m.st.Sessions {
		if r.Name == name {
			found = []record{r}
			break
		}
		if r.Label != "" && r.Owner == "" && strings.EqualFold(r.Label, name) { // a chat's title is its person's, and takes nobody's messages
			found = append(found, r)
		}
	}
	var refused error
	if may != nil && err == nil && len(found) == 1 { // the session found, under the same lock that found it
		p, up := live[found[0].Name]
		refused = may(m.viewNow(found[0], p, up))
	}
	m.mu.Unlock()
	switch {
	case err != nil:
		return err
	case len(found) == 0:
		return missingf("no session named %s", name)
	case len(found) > 1:
		return invalidf("%d sessions are labelled %s: name one of them", len(found), name)
	case refused != nil:
		return refused
	}
	r := found[0]
	p, up := live[r.Name]
	var again func() error // right before a paste: the pane may have changed since
	if may != nil {
		again = func() error { return may(m.viewNow(r, p, up)) }
	}
	switch {
	case !up:
		return invalidf("%s is not running", r.Name)
	case m.Types && r.Command == runShell && !p.claude: // Say would wait for a Claude Code that is not coming
		return fmt.Errorf("%w: %s is a shell", ErrNotTaking, r.Name)
	case m.Types:
		return m.Say(ctx, r.Name, text, again)
	case p.peer == "":
		return invalidf("no Claude Code in %s is taking messages (it is a shell, or still starting)", r.Name)
	}
	// It does not go through the input box, and still not between a paste there and its Enter.
	leave, err := m.saying.enter(ctx, r.Name)
	if err != nil {
		return err
	}
	defer leave()
	if r.User != "" {
		if m.RelayAs == nil {
			return invalidf("this fleetd cannot message sessions of %s", r.User)
		}
		m.told(r.Name, text)
		return m.RelayAs(ctx, r.User, p.peer, from, text)
	}
	m.told(r.Name, text)
	return m.Relay(ctx, p.peer, from, text)
}

func (m *Manager) told(session, text string) {
	if m.Told != nil {
		m.Told(session, text)
	}
}

// Terminal is where the terminal route reaches a session: its tmux session
// on this machine, and a login shell in its directory.
func (m *Manager) Terminal(name string) (term.Target, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadAll()
	i := m.find(name)
	if i < 0 {
		return term.Target{}, false
	}
	r := m.st.Sessions[i]
	return term.Target{Worker: fleetapi.DeskWorker(r.Name), Host: m.Host, Pane: r.Name, Socket: m.Socket, Dir: r.Dir, Shell: m.Shell}, true
}

// load reads desk.json once. One that cannot be read is kept aside, and the
// desk starts empty.
func (m *Manager) load() {
	if m.loaded {
		return
	}
	m.loaded = true
	b, err := os.ReadFile(m.State)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			m.logf("read %s: %v", m.State, err)
		}
		return
	}
	var st state
	if err := json.Unmarshal(b, &st); err != nil {
		m.logf("%s: %v; kept as %s.bad, starting empty", m.State, err, m.State)
		os.Rename(m.State, m.State+".bad")
		return
	}
	m.st = st
	m.renumber()
}

// loadAll reads desk.json once, and makes sure of its workspaces: one at
// least, and every session in one that is there.
func (m *Manager) loadAll() {
	m.load()
	if len(m.st.Workspaces) == 0 {
		m.st.Workspaces = []workspace{{ID: fleetapi.DefaultWorkspace, Name: "Main", Layout: fleetapi.LayoutTabs, Created: m.Now()}}
	}
	for i := range m.st.Sessions {
		m.st.owned(m.st.Sessions[i])
		if m.workspace(m.st.Sessions[i].Workspace) < 0 {
			m.st.Sessions[i].Workspace = m.st.Workspaces[0].ID
		}
	}
}

// save writes desk.json whole, 0600, by rename.
func (m *Manager) save() {
	if err := m.write(); err != nil {
		m.logf("save %s: %v", m.State, err)
	}
}

func (m *Manager) write() error {
	if m.st.Sessions == nil {
		m.st.Sessions = []record{}
	}
	b, err := json.MarshalIndent(m.st, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(m.State)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".desk-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), m.State)
}
