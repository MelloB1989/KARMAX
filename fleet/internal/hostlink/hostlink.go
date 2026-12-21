// Package hostlink keeps fleetd's one outbound ssh connection to each host
// with link: ssh. The master carries the host's docker socket back to fleetd
// and fleetd's own ports onto the host; everything else (git, commands) rides
// it through its control socket.
package hostlink

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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
}

// SpecFor is the link of a host with link: ssh.
func SpecFor(c *config.Config, host string) (Spec, bool) {
	h, ok := c.Hosts[host]
	if !ok || !h.SSHLink() || h.SSH == nil {
		return Spec{}, false
	}
	return Spec{Host: host, Target: h.SSH.Target, Port: h.SSH.Port, Identity: h.SSH.Identity,
		Dir: c.LinkDir(host), DockerSocket: h.SSH.DockerSocket, Forwards: c.Forwards(host)}, true
}

// ControlPath is the master's control socket.
func (s Spec) ControlPath() string { return filepath.Join(s.Dir, "ctl") }

// DockerSock is the host's docker socket, forwarded to fleetd's side.
func (s Spec) DockerSock() string { return filepath.Join(s.Dir, "docker.sock") }

func (s Spec) common() []string {
	a := []string{"-o", "BatchMode=yes", "-o", "ControlPath=" + s.ControlPath()}
	if s.Port != 0 && s.Port != 22 {
		a = append(a, "-p", fmt.Sprint(s.Port))
	}
	if s.Identity != "" {
		a = append(a, "-i", s.Identity, "-o", "IdentitiesOnly=yes")
	}
	return a
}

// MasterArgv starts the master in the foreground: it lives as long as the process.
func (s Spec) MasterArgv() []string {
	a := []string{"ssh", "-N", "-o", "ControlMaster=yes", "-o", "ControlPersist=no",
		"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "-o", "ExitOnForwardFailure=yes",
		"-o", "StreamLocalBindUnlink=yes", "-o", "StrictHostKeyChecking=accept-new"}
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

// Run runs a shell command on the host.
func (s Spec) Run(ctx context.Context, script string) ([]byte, error) {
	argv := s.RunArgv(script)
	var out, errb bytes.Buffer
	cmd := target.HardenCtx(exec.CommandContext(ctx, argv[0], argv[1:]...))
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("ssh %s: %w: %s", s.Host, err, clip(errb.String()))
	}
	return out.Bytes(), nil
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
	// UpTimeout is how long a new master has to answer Check.
	UpTimeout time.Duration

	mu sync.Mutex
	st Status
}

// New is a link with fleetd's defaults.
func New(s Spec, onChange func(Status)) *Link {
	l := &Link{Spec: s, OnChange: onChange, MinBackoff: time.Second, MaxBackoff: 2 * time.Minute,
		StableAfter: time.Minute, UpTimeout: 30 * time.Second}
	l.Command = func(ctx context.Context, argv []string) *exec.Cmd {
		return target.HardenCtx(exec.CommandContext(ctx, argv[0], argv[1:]...))
	}
	l.Check = func(ctx context.Context) error {
		argv := s.CheckArgv()
		return exec.CommandContext(ctx, argv[0], argv[1:]...).Run()
	}
	l.st = Status{Host: s.Host}
	return l
}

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

// Run keeps the master up until ctx ends.
func (l *Link) Run(ctx context.Context) {
	if err := os.MkdirAll(l.Spec.Dir, 0o700); err != nil {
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
		if time.Since(began) >= l.StableAfter {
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
	_ = os.Remove(l.Spec.ControlPath())
	_ = os.Remove(l.Spec.DockerSock())
	var errb bytes.Buffer
	cmd := l.Command(ctx, l.Spec.MasterArgv())
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		return err.Error()
	}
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
		case <-deadline:
			_ = cmd.Process.Kill()
			<-done
			return "no answer from the master within " + l.UpTimeout.String()
		case <-tick.C:
			cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			up = l.Check(cctx) == nil
			cancel()
		}
	}
	l.set(true, "", time.Now())
	return exitWhy(<-done, errb.String())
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
		go l.Run(ctx)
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
