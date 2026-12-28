package desk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

// A session of another OS user has files and processes the desk does not
// control: they are read, and run, so that none can hold or fill the desk.

// readRegular is a regular file's first bytes, at most limit: never a pipe or
// a device, whose reader waits for as long as its owner likes.
func readRegular(path string, limit int64) ([]byte, error) {
	if fi, err := os.Stat(path); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // it may be another by now
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

// gitFile is more than any file read to tell a repository's branch or root has.
const gitFile = 4 << 10

// hasControl says s has a control character: no path a session may start in does, and none is shown.
func hasControl(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }

var errTooMuch = errors.New("more output than is taken")

// capped keeps max bytes, and fails the write that would pass them. The
// buffer is not embedded: io.Copy would fill it through its ReadFrom.
type capped struct {
	b   bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	if c.b.Len()+len(p) > c.max {
		return 0, errTooMuch
	}
	return c.b.Write(p)
}

// asUserOut is the most a call as a session's user answers, unless it says more.
const asUserOut = 1 << 20

// timeoutBin is coreutils' timeout; macOS has none.
var timeoutBin = sync.OnceValue(func() string { p, _ := exec.LookPath("timeout"); return p })

// sudoArgv runs argv as user, never asking for a password. sudo is root's, so
// fleetd cannot end it: timeout, as that user, ends what it runs.
func (m *Manager) sudoArgv(user string, argv ...string) []string {
	return m.sudoArgvFor(asUserTimeout, user, argv...)
}

func (m *Manager) sudoArgvFor(most time.Duration, user string, argv ...string) []string {
	out := []string{m.sudo(), "-n", "-u", user, "-H", "--"}
	if t := timeoutBin(); t != "" {
		out = append(out, t, "-k", "1", strconv.Itoa(max(1, int(most/time.Second))))
	}
	return append(out, argv...)
}

// bounded runs argv to its end, or to ctx's: one that does not end even then
// (stopped by its user, who owns it) is left behind.
func bounded(ctx context.Context, argv []string, stdin io.Reader, most int) ([]byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Stdin, cmd.WaitDelay = "/", stdin, time.Second
	out, errb := &capped{max: most}, &capped{max: 64 << 10}
	cmd.Stdout, cmd.Stderr = out, errb
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		select {
		case err = <-done:
		case <-time.After(2 * time.Second):
			return nil, fmt.Errorf("it does not end: %w", context.DeadlineExceeded) // out is the goroutine's still
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return out.b.Bytes(), fmt.Errorf("%w (%s)", err, strings.TrimSpace(errb.b.String()))
	}
	return out.b.Bytes(), nil
}

// userGates keep one user's calls from piling up: a few at a time, and none
// for a while after one that did not end.
type userGates struct {
	mu sync.Mutex
	m  map[string]*userGate
}

type userGate struct {
	slots chan struct{}
	until time.Time // no call before it; userGates.mu
}

const (
	userCalls = 6
	userRest  = 30 * time.Second
)

func (g *userGates) enter(ctx context.Context, user string) (leave func(error), err error) {
	g.mu.Lock()
	if g.m == nil {
		g.m = map[string]*userGate{}
	}
	u := g.m[user]
	if u == nil {
		u = &userGate{slots: make(chan struct{}, userCalls)}
		g.m[user] = u
	}
	resting := time.Now().Before(u.until)
	g.mu.Unlock()
	if resting {
		return nil, fmt.Errorf("as %s: an earlier call did not end; tried again in %s", user, userRest)
	}
	select {
	case u.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("as %s: %w", user, ctx.Err())
	}
	return func(err error) {
		<-u.slots
		if errors.Is(err, context.DeadlineExceeded) {
			g.mu.Lock()
			u.until = time.Now().Add(userRest)
			g.mu.Unlock()
		}
	}, nil
}

// userFiles are each user's Claude Code session files as last read: the desk
// asks with its lock held, so a reading is never waited for.
type userFiles struct {
	mu sync.Mutex
	m  map[string]*userFilesAt
}

type userFilesAt struct {
	files   map[int]claudeSession
	at      time.Time
	reading bool
}

// of is user's last answer; one older than SnapEvery is read again by read, in
// a goroutine, and changed is called when it says something new.
func (c *userFiles) of(user string, read func() (map[int]claudeSession, error), changed func()) map[int]claudeSession {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]*userFilesAt{}
	}
	u := c.m[user]
	if u == nil {
		u = &userFilesAt{}
		c.m[user] = u
	}
	if u.reading || !u.at.IsZero() && time.Since(u.at) < SnapEvery {
		return u.files
	}
	u.reading = true
	go func() {
		files, err := read()
		c.mu.Lock()
		differs := err == nil && !sameSessions(files, u.files)
		if err == nil {
			u.files = files
		}
		u.at, u.reading = time.Now(), false
		c.mu.Unlock()
		if differs {
			changed()
		}
	}()
	return u.files
}

// readFiles reads the session files of name's own user now, for what is about
// to be said to it: the list's may be a moment old.
func (m *Manager) readFiles(ctx context.Context, name string) {
	m.mu.Lock()
	m.loadAll()
	users := map[string]bool{}
	for _, r := range m.st.Sessions {
		if r.User != "" && (r.Name == name || r.Label != "" && strings.EqualFold(r.Label, name)) {
			users[r.User] = true
		}
	}
	m.mu.Unlock()
	for user := range users {
		files, err := m.userSessions(ctx, user)
		if err != nil {
			continue
		}
		m.files.mu.Lock()
		if m.files.m == nil {
			m.files.m = map[string]*userFilesAt{}
		}
		if u := m.files.m[user]; u != nil {
			u.files, u.at = files, time.Now()
		} else {
			m.files.m[user] = &userFilesAt{files: files, at: time.Now()}
		}
		m.files.mu.Unlock()
	}
}

func sameSessions(a, b map[int]claudeSession) bool {
	if len(a) != len(b) {
		return false
	}
	for pid, s := range a {
		if b[pid] != s {
			return false
		}
	}
	return true
}

// literal is path as a tmux format that expands to itself. tmux leaves a run
// of # before a [ as it is, and takes ## for # anywhere else.
func literal(path string) string {
	var b strings.Builder
	for i := 0; i < len(path); {
		if path[i] != '#' {
			b.WriteByte(path[i])
			i++
			continue
		}
		j := i
		for j < len(path) && path[j] == '#' {
			j++
		}
		run := path[i:j]
		b.WriteString(run)
		if j == len(path) || path[j] != '[' {
			b.WriteString(run)
		}
		i = j
	}
	return b.String()
}

// exactDir is a folder already resolved and checked, as it is.
func exactDir(p string) (string, error) {
	if fi, err := os.Stat(p); err != nil || !fi.IsDir() || !filepath.IsAbs(p) {
		return "", invalidf("dir %s: no such directory", p)
	}
	return p, nil
}

// comeback is what a chat session's user was asked before it is made again.
type comeback struct {
	done   bool
	resume bool // its Claude Code session has a transcript
}

// mayComeBack says r can be made again now. A chat session's user is asked
// for what that takes in the background, once; m.mu is held.
func (m *Manager) mayComeBack(r record) bool {
	if r.User == "" || r.Owner == "" || !isClaude(r.current()) {
		return true
	}
	if c := m.asked[r.Name]; c != nil {
		return c.done
	}
	if m.asked == nil {
		m.asked = map[string]*comeback{}
	}
	c := &comeback{}
	m.asked[r.Name] = c
	go func() {
		hooks, resume := m.userHooks(r.User), m.resumableAs(r.User, r.Claude)
		m.mu.Lock()
		if hooks != "" {
			m.keepHooks(r.User, hooks)
		}
		c.done, c.resume = true, resume
		m.mu.Unlock()
		m.touch()
	}()
	return false
}

// comesBack is whether r, made again, resumes its Claude Code session. m.mu is held.
func (m *Manager) comesBack(r record) bool {
	if c := m.asked[r.Name]; c != nil && c.done {
		return c.resume
	}
	return m.resumableAs(r.User, r.Claude)
}
