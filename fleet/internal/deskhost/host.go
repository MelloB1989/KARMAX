//go:build unix

package deskhost

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/server"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

const (
	// DefaultPort is fleetd's too: a client finds either at the same place.
	DefaultPort = 7878
	// Socket is the desk's tmux server (tmux -L), not the one of fleetd's desk.
	Socket = "fleetdesk"

	tokenFile  = "owner.token"
	listenFile = "listen"
	lockFile   = "lock" // held while a host runs
)

// Tailscale is what the host asks of tailscaled: *tailnet.Local.
type Tailscale interface {
	server.WhoIs
	Status(ctx context.Context, peers bool) (*tailnet.Status, error)
}

// Options are one host's.
type Options struct {
	Dir         string // its state: DefaultDir
	Port        int
	NoOwnerRule bool // the owner's devices too are allowed one by one
	// Tailscale is nil where there is none to ask: loopback only.
	Tailscale Tailscale
	Log       func(format string, args ...any)

	// The tests' own.
	desk    func(*desk.Manager)
	listen  func(ctx context.Context, addr string) (net.Listener, error)
	every   time.Duration // between two looks for a tailnet address
	follow  time.Duration // between two looks at who owns this machine
	started func(loopback string)
}

// DefaultDir is the state's folder: ~/.config/fleetdesk/host.
func DefaultDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "fleetdesk", "host"), nil
}

// private makes dir, for its owner alone. One that others may enter is
// refused, not mended: what is in it may have been read.
func private(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return only(dir, true)
}

// only refuses what is not a plain file (or folder) of this user's alone.
func only(path string, dir bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if dir != fi.IsDir() || !dir && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a plain file or folder: move it away", path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to another user", path)
	}
	if m := fi.Mode().Perm(); m&0o077 != 0 {
		return fmt.Errorf("%s can be read by others (mode %04o), and with what is in it anybody has this desk: run chmod go-rwx on it, and if others use this machine delete %s for a new one", path, m, tokenFile)
	}
	return nil
}

// Token is the owner's token of the host whose state is in dir.
func Token(dir string) (string, error) {
	p := filepath.Join(dir, tokenFile)
	if err := only(p, false); err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	t := strings.TrimSpace(string(b))
	if len(t) < 26 {
		return "", fmt.Errorf("%s holds no token: delete it, and the host writes a new one", p)
	}
	return t, nil
}

// token is Token, made at the first start.
func token(dir string) (string, error) {
	f, err := os.OpenFile(filepath.Join(dir, tokenFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return Token(dir)
	}
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(rand.Text() + rand.Text() + "\n")
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return "", err
	}
	return Token(dir)
}

// Address is where the host whose state is in dir listens on loopback.
func Address(dir string) string {
	if b, err := os.ReadFile(filepath.Join(dir, listenFile)); err == nil {
		if a, err := netip.ParseAddrPort(strings.TrimSpace(string(b))); err == nil && a.Addr().IsLoopback() {
			return a.String()
		}
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(DefaultPort))
}

// ErrNoTmux is a machine that no desk can run on.
var ErrNoTmux = errors.New("fleetdesk host needs tmux: brew install tmux, or apt install tmux")

// fits is what of customize.yaml a desk host does not have.
func fits(c custom.Config) error {
	switch {
	case len(c.Profiles) > 0:
		return errors.New("profiles: a desk host has no agents to chat with")
	case len(c.Files) > 0:
		return errors.New("files: a desk host serves no folders")
	}
	for name, g := range c.Groups {
		if g.User != "" {
			return fmt.Errorf("groups.%s.user: a desk host runs every session as its owner: as_operator: true says that you want this", name)
		}
	}
	return nil
}

// hasClaude says that the login shell finds Claude Code, as a session will.
func hasClaude(ctx context.Context, m *desk.Manager) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, m.Shell, "-lc", `command -v "$0" >/dev/null 2>&1`, m.Claude)
	c.WaitDelay = time.Second
	return c.Run() == nil
}

// Run serves the desk until ctx ends.
func Run(ctx context.Context, o Options) error {
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	if o.listen == nil {
		o.listen = func(ctx context.Context, addr string) (net.Listener, error) {
			return new(net.ListenConfig).Listen(ctx, "tcp", addr)
		}
	}
	if o.every == 0 {
		o.every = selfEvery
	}
	if o.follow == 0 {
		o.follow = selfEvery
	}
	m := desk.New(Socket, o.Dir)
	m.Log, m.Types = o.Log, true
	if o.desk != nil {
		o.desk(m)
	}
	if _, err := exec.LookPath(m.Tmux); err != nil {
		return ErrNoTmux
	}
	if err := private(o.Dir); err != nil {
		return err
	}
	loopback := net.JoinHostPort("127.0.0.1", strconv.Itoa(o.Port))
	ln, err := o.listen(ctx, loopback) // before the state is touched: one host at a time
	if err != nil {
		return taken(ctx, loopback, err)
	}
	defer ln.Close()
	loopback = ln.Addr().String()
	_, port, _ := net.SplitHostPort(loopback)
	unlock, err := lock(filepath.Join(o.Dir, lockFile))
	if err != nil {
		return err
	}
	defer unlock()
	tok, err := token(o.Dir)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(o.Dir, listenFile), []byte(loopback+"\n"), 0o600); err != nil {
		return err
	}
	db, err := ledger.Open(filepath.Join(o.Dir, "host.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	if !hasClaude(ctx, m) {
		o.Log("claude is not on this machine's PATH: only shells can start")
	}

	f := &noFleet{db: db, log: o.Log}
	if o.Tailscale != nil {
		if !o.NoOwnerRule {
			f.owner = &owner{moved: f.rightsMoved}
			f.owner.look(ctx, status(o.Tailscale))
			go f.owner.follow(ctx, o.follow, status(o.Tailscale))
		}
		f.peers = func(ctx context.Context) ([]tailnet.Peer, error) {
			s, err := o.Tailscale.Status(ctx, true)
			if err != nil {
				return nil, err
			}
			return s.Peers, nil
		}
	}
	var self func(ctx context.Context) (tailnet.Peer, error)
	if o.Tailscale != nil {
		self = func(ctx context.Context) (tailnet.Peer, error) {
			s, err := o.Tailscale.Status(ctx, false)
			if err != nil {
				return tailnet.Peer{}, err
			}
			return s.Self, nil
		}
	}
	queue := &server.ChatQueue{DB: db, Log: o.Log}
	groups := &server.Groups{Path: filepath.Join(o.Dir, custom.File), Settle: server.GroupsSettle, Log: o.Log, Moved: f.rightsMoved, Fits: fits, Shut: f.shut}
	ops := server.WithAccess(server.WithChatQueue(server.WithDesk(f, m), queue), groups)
	api, drain := server.DrainingHandler(server.DeskOnly(ops), server.Tokens{Full: tok}, nil)

	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	// Under another name than this machine's a web page could reach the desk: every route of both listeners is refused then.
	names := server.NewNames(&config.Config{Listen: loopback}, self)
	open := make(chan *http.Server, 2)
	serve := func(ln net.Listener, h http.Handler, name string) *http.Server {
		s := &http.Server{Handler: names.Only(name, h), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 150 * time.Second,
			BaseContext: func(net.Listener) context.Context { return server.OnListener(context.Background(), name) }}
		o.Log("listening on %s", ln.Addr())
		go func() {
			if err := s.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
				stop(fmt.Errorf("%s: %w", ln.Addr(), err))
			}
		}()
		return s
	}
	open <- serve(ln, api, "api")

	running := make(chan struct{})
	go func() { defer close(running); m.Run(ctx) }()
	tailnetOver := make(chan struct{})
	go func() {
		defer close(tailnetOver)
		if o.Tailscale == nil {
			o.Log("no Tailscale on this machine: the desk is on loopback only, for this machine and ssh")
			return
		}
		addr, tln := awaitTailnet(ctx, o, port)
		if tln == nil {
			return
		}
		go groups.Run(ctx)
		go groups.EndOrphans(ctx, m)
		h := server.Tailnet(api, o.Tailscale, f, &config.Tailnet{Listen: addr}, server.WithGroups(groups), server.WithHost(self),
			server.WithLog(f.AccessUsed), server.WithQueue(queue), server.WithAskAgain(o.follow))
		open <- serve(tln, outside(h), "tailnet")
		queue.Run(ctx)
	}()
	if o.started != nil {
		o.started(loopback)
	}

	<-ctx.Done()
	drain() // long polls first: none is answered from a store that is closing
	<-tailnetOver
	close(open)
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for s := range open {
		if s.Shutdown(sctx) != nil {
			_ = s.Close()
		}
	}
	<-running
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// status asks with the peers: the name behind the machine's own login comes with them.
func status(t Tailscale) func(context.Context) (*tailnet.Status, error) {
	return func(ctx context.Context) (*tailnet.Status, error) { return t.Status(ctx, true) }
}

// awaitTailnet listens on this machine's tailnet address once it has one. It
// is nil when ctx ended first.
func awaitTailnet(ctx context.Context, o Options, port string) (string, net.Listener) {
	said := ""
	for {
		why := "Tailscale is not running, or not signed in"
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		s, err := o.Tailscale.Status(sctx, false)
		cancel()
		if err != nil {
			why = err.Error()
		} else if ip := tailnetIP(s); ip != "" {
			addr := net.JoinHostPort(ip, port)
			ln, err := o.listen(ctx, addr)
			if err == nil {
				return addr, ln
			}
			why = err.Error()
		}
		if ctx.Err() != nil {
			return "", nil
		}
		if why != said {
			o.Log("on loopback only until there is a tailnet address: %s", why)
			said = why
		}
		select {
		case <-ctx.Done():
			return "", nil
		case <-time.After(o.every):
		}
	}
}

// cgnat and ula are where Tailscale's addresses are: nothing else is bound, whatever a status says.
var (
	cgnat = netip.MustParsePrefix("100.64.0.0/10")
	ula   = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

// tailnetIP is the address to listen on, IPv4 first; "" when there is none.
func tailnetIP(s *tailnet.Status) string {
	if s == nil || !s.Running {
		return ""
	}
	for _, in := range []netip.Prefix{cgnat, ula} {
		for _, a := range s.Self.IPs {
			if in.Contains(a.Unmap()) {
				return a.Unmap().String()
			}
		}
	}
	return ""
}

// outside is the tailnet's side of the API without what fleetd's has beside
// it: the installers of fleetctl. And a request that comes from the address
// it goes to was made on this machine, by whichever account: it is refused
// before anybody asks who it is. Loopback, with the token, is for those.
func outside(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.URL.Path; p == "/install.sh" || p == "/install.ps1" || p == "/install.yaml" || strings.HasPrefix(p, "/dl/") {
			http.NotFound(w, r)
			return
		}
		if here, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && ipOf(here.String()) == ipOf(r.RemoteAddr) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "this is the desk's own machine: use http://127.0.0.1 with the owner's token"})
			return
		}
		h.ServeHTTP(w, r)
	})
}

func ipOf(addr string) netip.Addr {
	a, _ := netip.ParseAddrPort(addr)
	return a.Addr().Unmap().WithZone("")
}

// taken says who has the port, when it is a desk.
func taken(ctx context.Context, addr string, err error) error {
	if !errors.Is(err, syscall.EADDRINUSE) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz", nil)
	resp, herr := http.DefaultClient.Do(req)
	if herr != nil {
		return err
	}
	defer resp.Body.Close()
	var is struct {
		Version string `json:"version"`
		Kind    string `json:"kind"`
	}
	switch {
	case resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&is) != nil || is.Version == "":
		return err
	case is.Kind == "desk":
		return errors.New("fleetdesk host runs on this machine already")
	}
	return errors.New("this machine already serves a desk (fleetd): add it with fleetdesk hosts add")
}

// Running says that a host runs on the state in dir: it holds the folder's
// lock. The owner's token is sent only then, for its port is anybody's while
// it is down.
func Running(dir string) bool {
	f, err := os.Open(filepath.Join(dir, lockFile))
	if err != nil {
		return false
	}
	defer f.Close()
	return errors.Is(syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB), syscall.EWOULDBLOCK)
}

// lock is one host per state folder, whatever its port.
func lock(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	for range 10 { // Running holds it for a moment
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("another fleetdesk host uses %s", filepath.Dir(path))
	}
	return func() { f.Close() }, nil
}

var _ server.AccessLogOps = (*noFleet)(nil)
var _ server.Devices = (*noFleet)(nil)
