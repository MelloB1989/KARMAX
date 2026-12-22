// Package hostlink keeps fleetd's one outbound ssh connection to each host
// with link: ssh. The master carries the host's docker socket back to fleetd
// and fleetd's own ports onto the host; everything else (git, commands) rides
// it through its control socket.
package hostlink

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// Spec is one host's link: where it goes and what it carries.
type Spec struct {
	Host         string // the fleet host's name
	Target       string // user@host
	Port         int
	Identity     string
	Dir          string // fleetd's side: control and docker sockets
	DockerSocket string // the host's side
	Forwards     []config.Forward
	// KnownHosts is fleetd's own known_hosts; HostKey, when set, the one key it holds.
	KnownHosts, HostKey string
	// TrustFirstUse keeps the first key seen when HostKey is unset; without
	// either, the link is refused.
	TrustFirstUse bool
}

// SpecFor is the link of a host with link: ssh.
func SpecFor(c *config.Config, host string) (Spec, bool) {
	h, ok := c.Hosts[host]
	if !ok || !h.SSHLink() || h.SSH == nil {
		return Spec{}, false
	}
	return Spec{Host: host, Target: h.SSH.Target, Port: h.SSH.Port, Identity: h.SSH.Identity,
		Dir: c.LinkDir(host), DockerSocket: h.SSH.DockerSocket, Forwards: c.Forwards(host),
		KnownHosts: c.KnownHostsFile(host), HostKey: h.SSH.HostKey, TrustFirstUse: h.SSH.TrustFirstUse}, true
}

// ControlPath is the master's control socket.
func (s Spec) ControlPath() string { return filepath.Join(s.Dir, "ctl") }

// DockerSock is the host's docker socket, forwarded to fleetd's side.
func (s Spec) DockerSock() string { return filepath.Join(s.Dir, "docker.sock") }

// PidFile holds the master's pid, so a fleetd that died leaves nothing running.
func (s Spec) PidFile() string { return filepath.Join(s.Dir, "master.pid") }

// ConnectTimeout bounds every ssh connection fleetd makes, with or without the master.
const ConnectTimeout = 10

// alias names the host in KnownHosts, whatever its address and port.
func (s Spec) alias() string { return "fleet-" + s.Host }

// Pinned reports whether the host's key is pinned; unpinned, the first key seen is kept.
func (s Spec) Pinned() bool { return s.HostKey != "" }

// Fingerprint is a host key's SHA256 fingerprint as ssh-keygen -l prints it.
func Fingerprint(hostKey string) string {
	k, err := config.ParseHostKey(hostKey)
	if err != nil {
		return "unparsable"
	}
	_, b64, _ := strings.Cut(k, " ")
	blob, _ := base64.StdEncoding.DecodeString(b64)
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// ErrNoHostKey is a link with neither host_key nor trust_first_use.
var ErrNoHostKey = errors.New("ssh.host_key is not set and trust_first_use is not true: the link is refused")

// WriteKnownHosts writes the pinned key to KnownHosts, which then holds it
// alone; unpinned, it is ErrNoHostKey unless TrustFirstUse is set.
func (s Spec) WriteKnownHosts() error {
	if s.KnownHosts == "" {
		return nil
	}
	if err := privateDir(filepath.Dir(s.KnownHosts)); err != nil {
		return err
	}
	if !s.Pinned() {
		if !s.TrustFirstUse {
			return fmt.Errorf("ssh %s: %w", s.Host, ErrNoHostKey)
		}
		return nil
	}
	key, err := config.ParseHostKey(s.HostKey)
	if err != nil {
		return fmt.Errorf("ssh %s: host_key: %w", s.Host, err)
	}
	return os.WriteFile(s.KnownHosts, []byte(s.alias()+" "+key+"\n"), 0o600)
}

func (s Spec) common() []string {
	a := []string{"-F", "none", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "BatchMode=yes", "-o", "ConnectTimeout=" + strconv.Itoa(ConnectTimeout),
		"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "-o", "ControlPath=" + s.ControlPath()}
	if s.Port != 0 && s.Port != 22 {
		a = append(a, "-p", fmt.Sprint(s.Port))
	}
	if s.Identity != "" {
		a = append(a, "-i", s.Identity, "-o", "IdentitiesOnly=yes")
	}
	if s.KnownHosts != "" {
		check := "yes"
		if !s.Pinned() && s.TrustFirstUse {
			check = "accept-new"
		}
		a = append(a, "-o", "UserKnownHostsFile="+s.KnownHosts, "-o", "GlobalKnownHostsFile=/dev/null",
			"-o", "HostKeyAlias="+s.alias(), "-o", "StrictHostKeyChecking="+check)
	}
	return a
}

// MasterArgv starts the master in the foreground: it lives as long as the process.
func (s Spec) MasterArgv() []string {
	a := []string{"ssh", "-N", "-o", "ControlMaster=yes", "-o", "ControlPersist=no", "-o", "ExitOnForwardFailure=yes",
		"-o", "StreamLocalBindUnlink=yes", "-o", "LogLevel=DEBUG1"}
	a = append(a, s.common()...)
	if s.DockerSocket != "" {
		a = append(a, "-L", s.DockerSock()+":"+s.DockerSocket)
	}
	for _, f := range s.Forwards {
		a = append(a, "-R", f.Bind+":"+f.To)
	}
	return append(a, s.Target)
}

// CheckArgv asks the master whether it is up.
func (s Spec) CheckArgv() []string {
	return append(append([]string{"ssh", "-O", "check"}, s.common()...), s.Target)
}

// ExitArgv tells the master to stop.
func (s Spec) ExitArgv() []string {
	return append(append([]string{"ssh", "-O", "exit"}, s.common()...), s.Target)
}

// DirectArgv runs a shell command on the host over a connection of its own,
// without the master or its forwards: only to free the forwards a stale session holds.
func (s Spec) DirectArgv(script string) []string {
	a := append([]string{"ssh", "-o", "ControlMaster=no", "-o", "ControlPath=none"}, s.common()...) // ssh keeps the first ControlPath
	return append(a, "-T", s.Target, "--", script)
}

// SSHArgv is ssh through the master, without the destination: git's GIT_SSH_COMMAND.
func (s Spec) SSHArgv() []string {
	return append([]string{"ssh", "-o", "ControlMaster=no"}, s.common()...)
}

// RunArgv runs a shell command on the host through the master.
func (s Spec) RunArgv(script string) []string {
	return append(append(s.SSHArgv(), "-T", s.Target, "--"), script)
}

// GitSSH is GIT_SSH_COMMAND for git over the link.
func (s Spec) GitSSH() string { return ShellJoin(s.SSHArgv()) }

// URL is git's address of a path on the host.
func (s Spec) URL(path string) string { return s.Target + ":" + path }

// ErrNoMaster is a command refused because the link's master is not up:
// fleetd never falls back to a connection of its own.
var ErrNoMaster = errors.New("the link's ssh master is not up")

// Master is ErrNoMaster when the link's master is not there to carry a command.
func (s Spec) Master() error {
	if _, err := os.Stat(s.ControlPath()); err != nil {
		return fmt.Errorf("ssh %s: %w", s.Host, ErrNoMaster)
	}
	return nil
}

// Run runs a shell command on the host, through the master only.
func (s Spec) Run(ctx context.Context, script string) ([]byte, error) {
	if err := s.Master(); err != nil {
		return nil, err
	}
	argv := s.RunArgv(script)
	var out, errb bytes.Buffer
	cmd := target.HardenCtx(exec.CommandContext(ctx, argv[0], argv[1:]...))
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("ssh %s: %w: %s", s.Host, err, runWhy(errb.String(), out.String()))
	}
	return out.Bytes(), nil
}

// runWhy is a failed run's stderr, capped; its stdout when stderr is empty, so a failure always says something.
func runWhy(stderr, stdout string) string {
	if s := clip(stderr); s != "" {
		return s
	}
	if s := clip(stdout); s != "" {
		return "no stderr; stdout: " + s
	}
	return "no output from the host"
}

// ShellJoin quotes argv for sh.
func ShellJoin(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = Quote(a)
	}
	return strings.Join(q, " ")
}

// Quote is a for sh, quoted only when it needs to be.
func Quote(a string) string {
	if a != "" && strings.IndexFunc(a, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@%+=:,./_-", r))
	}) < 0 {
		return a
	}
	return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		s = s[len(s)-300:]
	}
	return s
}

// Status is a link's health, for the Hosts tab.
type Status struct {
	Host     string
	Up       bool
	Since    time.Time // of the current state
	Err      string    // why it last went down
	Restarts int
}

// Link keeps one host's master running, restarting it with backoff.
type Link struct {
	Spec Spec
	// OnChange hears every up and down.
	OnChange func(Status)
	// Command makes the master's process and Check asks it; tests replace them.
	Command func(ctx context.Context, argv []string) *exec.Cmd
	Check   func(ctx context.Context) error
	// MinBackoff and MaxBackoff bound the wait between restarts; a master
	// that stayed up for StableAfter starts the backoff over.
	MinBackoff, MaxBackoff, StableAfter time.Duration
	// UpTimeout is how long a new master has to answer Check and confirm its forwards.
	UpTimeout time.Duration
	// Verify, when set, runs once the master answers: an error stops the
	// master and the link stays down with it.
	Verify func(ctx context.Context) error
	// Exit asks a master left from before to stop, and Alive says whether a
	// pid is still one of ours; tests replace them.
	Exit  func(ctx context.Context) error
	Alive func(pid int) bool
	// StopTimeout bounds a clean stop when the link's context ends: -O exit, then a kill.
	StopTimeout time.Duration
	// Direct runs a script on the host without the master, to free stale forwards; tests replace it.
	Direct func(ctx context.Context, script string) ([]byte, error)
	// Log hears what the link did on the host by itself.
	Log func(format string, args ...any)

	mu sync.Mutex
	st Status
}

// New is a link with fleetd's defaults.
func New(s Spec, onChange func(Status)) *Link {
	l := &Link{Spec: s, OnChange: onChange, MinBackoff: time.Second, MaxBackoff: 2 * time.Minute,
		StableAfter: time.Minute, UpTimeout: 30 * time.Second, StopTimeout: 4 * time.Second}
	l.Command = func(ctx context.Context, argv []string) *exec.Cmd {
		return target.HardenCtx(exec.CommandContext(ctx, argv[0], argv[1:]...))
	}
	l.Check = func(ctx context.Context) error {
		argv := s.CheckArgv()
		return exec.CommandContext(ctx, argv[0], argv[1:]...).Run()
	}
	l.Exit = func(ctx context.Context) error {
		argv := s.ExitArgv()
		return exec.CommandContext(ctx, argv[0], argv[1:]...).Run()
	}
	l.Alive = sshAlive
	l.Direct = func(ctx context.Context, script string) ([]byte, error) {
		argv := s.DirectArgv(script)
		var out, errb bytes.Buffer
		cmd := target.HardenCtx(exec.CommandContext(ctx, argv[0], argv[1:]...))
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			return out.Bytes(), fmt.Errorf("ssh %s: %w: %s", s.Host, err, runWhy(errb.String(), out.String()))
		}
		return out.Bytes(), nil
	}
	l.st = Status{Host: s.Host}
	return l
}

// Up reports whether the master is up now.
func (l *Link) Up() bool { return l.Status().Up }

// Status is the link's health now.
func (l *Link) Status() Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.st
}

func (l *Link) set(up bool, why string, now time.Time) {
	l.mu.Lock()
	changed := l.st.Up != up || l.st.Since.IsZero()
	if up && !l.st.Since.IsZero() && !l.st.Up {
		l.st.Restarts++
	}
	if changed {
		l.st.Up, l.st.Since = up, now
	}
	if !up {
		l.st.Err = why
	}
	st := l.st
	l.mu.Unlock()
	if changed && l.OnChange != nil {
		l.OnChange(st)
	}
}

// privateDir makes dir, or tightens one that exists, to 0700 and checks it is ours.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !fi.IsDir() || ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s: not a directory of fleetd's own", dir)
	}
	return os.Chmod(dir, 0o700)
}

// sshAlive reports whether pid runs and is an ssh.
func sshAlive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	out, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && strings.Contains(filepath.Base(strings.TrimSpace(string(out))), "ssh")
}

// clearStale stops a master left by a fleetd that died, then removes its sockets.
func (l *Link) clearStale(ctx context.Context) {
	if _, err := os.Stat(l.Spec.ControlPath()); err == nil && l.Exit != nil {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = l.Exit(cctx)
		cancel()
	}
	if b, err := os.ReadFile(l.Spec.PidFile()); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 && l.Alive != nil && l.Alive(pid) {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}
	_ = os.Remove(l.Spec.PidFile())
	_ = os.Remove(l.Spec.ControlPath())
	_ = os.Remove(l.Spec.DockerSock())
}

// Run keeps the master up until ctx ends.
func (l *Link) Run(ctx context.Context) {
	if err := privateDir(l.Spec.Dir); err != nil {
		l.set(false, err.Error(), time.Now())
		return
	}
	if err := l.Spec.WriteKnownHosts(); err != nil {
		l.set(false, err.Error(), time.Now())
		return
	}
	wait := l.MinBackoff
	for ctx.Err() == nil {
		began := time.Now()
		why := l.once(ctx)
		if ctx.Err() != nil {
			return
		}
		l.set(false, why, time.Now())
		if time.Since(began) >= l.StableAfter || strings.Contains(why, forwardFailed) && l.freeForwards(ctx) {
			wait = l.MinBackoff
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, l.MaxBackoff)
	}
}

// once runs one master until it ends, and says why it did.
func (l *Link) once(ctx context.Context) string {
	l.clearStale(ctx)
	errb := &stderr{want: map[string]bool{}}
	for _, f := range l.Spec.Forwards {
		errb.want[f.Bind] = false
	}
	// The master outlives ctx so that stop can end it cleanly.
	mctx, kill := context.WithCancel(context.WithoutCancel(ctx))
	defer kill()
	cmd := l.Command(mctx, l.Spec.MasterArgv())
	cmd.Stderr = errb
	if err := cmd.Start(); err != nil {
		return err.Error()
	}
	_ = os.WriteFile(l.Spec.PidFile(), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	defer os.Remove(l.Spec.PidFile())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(l.UpTimeout)
	up := false
	for !up {
		select {
		case err := <-done:
			return exitWhy(err, errb.String())
		case <-ctx.Done():
			l.stop(kill, done)
			return "stopped"
		case <-deadline:
			kill()
			<-done
			if miss := errb.missing(); len(miss) > 0 {
				return "forwards not confirmed within " + l.UpTimeout.String() + ": " + strings.Join(miss, ", ")
			}
			return "no answer from the master within " + l.UpTimeout.String()
		case <-tick.C:
			if len(errb.missing()) > 0 {
				continue
			}
			cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			up = l.Check(cctx) == nil
			cancel()
		}
	}
	if l.Verify != nil {
		if err := l.Verify(ctx); err != nil {
			kill()
			<-done
			return "refused: " + err.Error()
		}
	}
	l.set(true, "", time.Now())
	select {
	case err := <-done:
		return exitWhy(err, errb.String())
	case <-ctx.Done():
		l.stop(kill, done)
		return "stopped"
	}
}

// stop ends a master cleanly with -O exit, so the host closes its session
// and frees the forwards at once; one that lingers past StopTimeout is killed.
func (l *Link) stop(kill func(), done <-chan error) {
	ctx, cancel := context.WithTimeout(context.Background(), l.StopTimeout)
	defer cancel()
	if l.Exit != nil {
		_ = l.Exit(ctx)
	}
	select {
	case <-done:
		return
	case <-ctx.Done():
	}
	kill()
	<-done
}

// forwardFailed is ssh's word for a remote port the host would not bind.
const forwardFailed = "remote port forwarding failed"

// listScript lists the host's listening sockets, after the pid of its own
// sshd session, which is never one to end.
const listScript = `echo "self $PPID"; command -v ss >/dev/null 2>&1 || { echo "ss is not installed" >&2; exit 127; }; ss -Htlpn`

// endScript ends the given sshd sessions, only those of this user and never
// its own, and prints each it ended.
const endScript = `me=$(id -un); for p in %s; do [ "$p" != "$PPID" ] || continue; ` +
	`[ "$(ps -o user= -p "$p" | tr -d ' ')" = "$me" ] || continue; ps -o comm= -p "$p" | grep -q '^sshd' || continue; ` +
	`kill -TERM "$p" && echo "$p"; done`

// freeForwards ends the stale sshd sessions of the link's user that hold
// its forwards' ports, as a fleetd that went away without closing its master
// leaves until the host's ClientAlive drops it; it reports whether it ended any.
func (l *Link) freeForwards(ctx context.Context) bool {
	if l.Direct == nil || len(l.Spec.Forwards) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*ConnectTimeout*time.Second)
	defer cancel()
	out, err := l.Direct(ctx, listScript)
	if err != nil {
		l.logf("link to %s: cannot list what holds its forwards: %v", l.Spec.Host, err)
		return false
	}
	ports := map[string]bool{}
	for _, f := range l.Spec.Forwards {
		ports[port(f.Bind)] = true
	}
	stale := StaleSessions(string(out), ports)
	if len(stale) == 0 {
		return false
	}
	pids := make([]string, len(stale))
	for i, s := range stale {
		pids[i] = strconv.Itoa(s.Pid)
	}
	out, err = l.Direct(ctx, fmt.Sprintf(endScript, strings.Join(pids, " ")))
	ended := strings.Fields(string(out))
	if len(ended) > 0 {
		var what []string
		for _, s := range stale {
			if slices.Contains(ended, strconv.Itoa(s.Pid)) {
				what = append(what, fmt.Sprintf("%s pid %d on %s", s.Command, s.Pid, strings.Join(s.Ports, ", ")))
			}
		}
		l.logf("link to %s: ended stale ssh sessions holding its forwards: %s", l.Spec.Host, strings.Join(what, "; "))
	}
	if err != nil {
		l.logf("link to %s: ending stale ssh sessions: %v", l.Spec.Host, err)
	}
	return len(ended) > 0
}

func (l *Link) logf(format string, args ...any) {
	if l.Log != nil {
		l.Log(format, args...)
	}
}

// port is the port of an address:port.
func port(addr string) string {
	if i := strings.LastIndexByte(addr, ':'); i >= 0 {
		return addr[i+1:]
	}
	return addr
}

// Stale is an sshd session that listens on a link's forwarded port.
type Stale struct {
	Pid     int
	Command string
	Ports   []string
}

var ssUser = regexp.MustCompile(`\("([^"]+)",pid=(\d+),fd=\d+\)`)

// StaleSessions reads listScript's output (ss -Htlpn) for the sshd
// processes listening on ports, leaving out the listing's own session.
func StaleSessions(out string, ports map[string]bool) []Stale {
	self := -1
	byPid := map[int]*Stale{}
	var order []int
	for _, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(line, "self "); ok {
			self, _ = strconv.Atoi(strings.TrimSpace(p))
			continue
		}
		f := strings.Fields(line)
		if len(f) < 6 || f[0] != "LISTEN" || !ports[port(f[3])] {
			continue
		}
		for _, m := range ssUser.FindAllStringSubmatch(strings.Join(f[5:], " "), -1) {
			pid, err := strconv.Atoi(m[2])
			if err != nil || pid <= 1 || pid == self || !strings.HasPrefix(m[1], "sshd") {
				continue
			}
			s := byPid[pid]
			if s == nil {
				s = &Stale{Pid: pid, Command: m[1]}
				byPid[pid] = s
				order = append(order, pid)
			}
			if p := port(f[3]); !slices.Contains(s.Ports, p) {
				s.Ports = append(s.Ports, p)
			}
		}
	}
	if self < 0 {
		return nil // not listScript's output: nothing is known to be stale
	}
	res := make([]Stale, len(order))
	for i, pid := range order {
		res[i] = *byPid[pid]
	}
	return res
}

// stderr is the master's: the forwards it confirmed (ssh's debug1 "remote
// forward success") and the tail of what else it said.
type stderr struct {
	mu   sync.Mutex
	line []byte
	tail string
	want map[string]bool
}

func (e *stderr) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.line = append(e.line, p...)
	for {
		i := bytes.IndexByte(e.line, '\n')
		if i < 0 {
			break
		}
		e.saw(strings.TrimSpace(string(e.line[:i])))
		e.line = e.line[i+1:]
	}
	if len(e.line) > 4096 {
		e.line = e.line[:0]
	}
	return len(p), nil
}

func (e *stderr) saw(l string) {
	if rest, ok := strings.CutPrefix(l, "debug1: remote forward success for: listen "); ok {
		bind, _, _ := strings.Cut(rest, ",")
		if _, ok := e.want[bind]; ok {
			e.want[bind] = true
		}
		return
	}
	if l == "" || strings.HasPrefix(l, "debug") {
		return
	}
	e.tail = clip(e.tail + "\n" + l)
}

// missing are the forwards ssh has not confirmed yet.
func (e *stderr) missing() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for b, ok := range e.want {
		if !ok {
			out = append(out, b)
		}
	}
	sort.Strings(out)
	return out
}

func (e *stderr) String() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.tail + "\n" + strings.TrimSpace(string(e.line))
}

func exitWhy(err error, stderr string) string {
	why := "master exited"
	if err != nil {
		why += ": " + err.Error()
	}
	if s := clip(stderr); s != "" {
		why += ": " + s
	}
	return why
}

// Set is every link fleetd keeps.
type Set struct {
	links map[string]*Link
	wg    sync.WaitGroup
}

// NewSet makes a link for every host with link: ssh; nil when there is none.
func NewSet(c *config.Config, onChange func(Status)) *Set {
	s := &Set{links: map[string]*Link{}}
	for _, h := range c.HostNames() {
		if sp, ok := SpecFor(c, h); ok {
			s.links[h] = New(sp, onChange)
		}
	}
	if len(s.links) == 0 {
		return nil
	}
	return s
}

// Start runs every link until ctx ends.
func (s *Set) Start(ctx context.Context) {
	if s == nil {
		return
	}
	for _, l := range s.links {
		s.wg.Go(func() { l.Run(ctx) })
	}
}

// Wait waits, at most d, for every link to stop once Start's ctx has ended;
// each master is asked to exit cleanly first.
func (s *Set) Wait(d time.Duration) bool {
	if s == nil {
		return true
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// Link is a host's link, if it has one.
func (s *Set) Link(host string) (*Link, bool) {
	if s == nil {
		return nil, false
	}
	l, ok := s.links[host]
	return l, ok
}

// Status is a host's link health; ok is false for a host without a link.
func (s *Set) Status(host string) (Status, bool) {
	l, ok := s.Link(host)
	if !ok {
		return Status{}, false
	}
	return l.Status(), true
}
