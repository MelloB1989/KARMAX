//go:build unix

package deskhost

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/server"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

var inBraces = regexp.MustCompile(`\{[a-z]+\}`)

// Every route that is served works without a fleet behind it: none asks a
// part that is not there, over loopback or the tailnet.
func TestNoRouteNeedsAFleet(t *testing.T) {
	t.Parallel()
	r := start(t, adasTailnet())
	_, b := r.owner("GET", "/v1", "")
	var idx []server.Route
	if err := json.Unmarshal([]byte(b), &idx); err != nil || len(idx) < 30 {
		t.Fatalf("the index: %v %s", err, b)
	}
	for _, x := range idx {
		method, path, _ := strings.Cut(x.Route, " ")
		for _, p := range []string{inBraces.ReplaceAllString(path, "x"), inBraces.ReplaceAllString(path, "desk:x")} {
			for _, from := range []string{"", laptopIP} {
				for _, body := range []string{"", "{}", `{"from":"operator","text":"hi","name":"x","op":"admin","device":"x"}`} {
					code, got := r.do(from, method, p, body, "Authorization", "Bearer "+r.token)
					if (code >= 500 && !strings.Contains(got, "tmux new-session: no server running on /x")) || code == 401 { // the fake tmux starts nothing
						t.Errorf("%s %s from %q with %q: %d %s", method, p, from, body, code, got)
					}
				}
			}
		}
	}
	if s := r.logged(); strings.Contains(s, "panic") {
		t.Errorf("the log: %s", s)
	}
	if code, b := r.owner("GET", "/v1/term/agent-01", ""); code != 404 {
		t.Errorf("an agent's terminal: %d %s", code, b)
	}
}

// customize.yaml gives chat rights and nothing that a desk host does not have.
func TestGroupsOfADeskHost(t *testing.T) {
	t.Parallel()
	ts := adasTailnet()
	w := laptop()
	w.Login = grace
	ts.who[laptopIP] = w
	for name, k := range map[string]struct {
		text string
		in   int
	}{
		"chat":      {"groups:\n  friends:\n    logins: [" + grace + "]\n    access: [chat.view]\n", 200},
		"a user":    {"groups:\n  friends:\n    logins: [" + grace + "]\n    access: [chat.view, chat.send]\n    user: guest\n", 403},
		"a folder":  {"groups:\n  friends:\n    logins: [" + grace + "]\n    access: [chat.view]\n    allow: [{api: files.get, files: [docs]}]\nfiles:\n  docs: {dir: docs, path: /docs}\n", 403},
		"no groups": {"groups: {}\n", 403},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := start(t, ts, func(o *Options) {
				if err := os.MkdirAll(o.Dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := errors.Join(os.Mkdir(filepath.Join(o.Dir, "docs"), 0o700), os.WriteFile(filepath.Join(o.Dir, "docs", "passwd"), []byte("x"), 0o600),
					os.WriteFile(filepath.Join(o.Dir, "customize.yaml"), []byte(k.text), 0o600)); err != nil {
					t.Fatal(err)
				}
			})
			if code, b := r.do(laptopIP, "GET", "/v1/chat/sessions", ""); code != k.in {
				t.Errorf("the chat: %d %s, want %d", code, b, k.in)
			}
			for _, p := range []string{"/v1/desk", "/v1/access", "/docs/passwd", "/docs"} {
				if code, b := r.do(laptopIP, "GET", p, ""); code < 400 {
					t.Errorf("%s: %d %s", p, code, b)
				}
			}
		})
	}
}

func TestOnlyLoopbackAndTheTailnetAreBound(t *testing.T) {
	t.Parallel()
	r := start(t, adasTailnet())
	r.do(laptopIP, "GET", "/healthz", "") // it is up
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.asked) != 2 || !strings.HasPrefix(r.asked[0], "127.0.0.1:") || !strings.HasPrefix(r.asked[1], hostIP+":") {
		t.Errorf("bound: %q", r.asked)
	}
}

// An address outside Tailscale's ranges is not bound, whatever the status says.
func TestATailnetAddressIsOfTheTailnet(t *testing.T) {
	t.Parallel()
	s := adasTailnet().status
	if got := tailnetIP(&s); got != hostIP {
		t.Fatalf("got %q", got)
	}
	s.Self.IPs = addrs("0.0.0.0", "192.0.2.1", "::")
	if got := tailnetIP(&s); got != "" {
		t.Errorf("got %q", got)
	}
	s.Self.IPs = addrs("fd7a:115c:a1e0::1")
	if got := tailnetIP(&s); got != "fd7a:115c:a1e0::1" {
		t.Errorf("got %q", got)
	}
}

// Tailscale that comes later is found; until then loopback serves.
func TestTailscaleThatComesLater(t *testing.T) {
	t.Parallel()
	ts := adasTailnet()
	ts.err = errors.New("tailscaled is not there")
	r := start(t, ts, func(o *Options) { o.follow = o.every })
	if code, _ := r.owner("GET", "/v1/desk", ""); code != 200 {
		t.Fatalf("loopback: %d", code)
	}
	until(t, "it says so", func() bool { return strings.Contains(r.logged(), "on loopback only until") })
	ts.set(func(f *fakeTailscale) { f.err = nil })
	until(t, "the laptop is let in", func() bool { code, _ := r.do(laptopIP, "GET", "/v1/desk", ""); return code == 200 })
}

func TestWithoutClaudeItServesAndSaysSo(t *testing.T) {
	t.Parallel()
	const says = "claude is not on this machine's PATH"
	r := start(t, nil, func(o *Options) {
		was := o.desk
		o.desk = func(m *desk.Manager) {
			was(m)
			m.Shell = filepath.Join(filepath.Dir(o.Dir), "sh2")
			testexec.WriteScript(t, m.Shell, "#!/bin/sh\nexit 1\n")
		}
	})
	if code, _ := r.owner("GET", "/v1/desk", ""); code != 200 || !strings.Contains(r.logged(), says) {
		t.Errorf("%d, the log: %s", code, r.logged())
	}
	if r := start(t, nil); strings.Contains(r.logged(), says) {
		t.Error("it says so with claude there")
	}
}

// What a host refuses to start with.
func TestAHostThatDoesNotStart(t *testing.T) {
	t.Parallel()
	port := func(h http.HandlerFunc) func(*testing.T, *Options) {
		return func(t *testing.T, o *Options) {
			s := httptest.NewServer(h)
			t.Cleanup(s.Close)
			_, p, _ := net.SplitHostPort(s.Listener.Addr().String())
			o.Port, _ = strconv.Atoi(p)
		}
	}
	write := func(t *testing.T, o *Options, dir, file os.FileMode) {
		if err := errors.Join(os.Mkdir(o.Dir, 0o700), os.WriteFile(filepath.Join(o.Dir, tokenFile), []byte(strings.Repeat("x", 52)), 0o600),
			os.Chmod(filepath.Join(o.Dir, tokenFile), file), os.Chmod(o.Dir, dir)); err != nil {
			t.Fatal(err)
		}
	}
	for name, k := range map[string]struct {
		with func(*testing.T, *Options)
		says string
	}{
		"no tmux": {func(t *testing.T, o *Options) {
			o.desk = func(m *desk.Manager) { m.Tmux = filepath.Join(t.TempDir(), "tmux") }
		}, "fleetdesk host needs tmux: brew install tmux, or apt install tmux"},
		"a folder that others read": {func(t *testing.T, o *Options) { write(t, o, 0o750, 0o600) }, "can be read by others"},
		"a token that others read":  {func(t *testing.T, o *Options) { write(t, o, 0o700, 0o640) }, "can be read by others"},
		"a token that is a link": {func(t *testing.T, o *Options) {
			if err := errors.Join(os.Mkdir(o.Dir, 0o700), os.Symlink("/etc/hostname", filepath.Join(o.Dir, tokenFile))); err != nil {
				t.Fatal(err)
			}
		}, "not a plain file"},
		"an empty token": {func(t *testing.T, o *Options) {
			if err := errors.Join(os.Mkdir(o.Dir, 0o700), os.WriteFile(filepath.Join(o.Dir, tokenFile), nil, 0o600)); err != nil {
				t.Fatal(err)
			}
		}, "holds no token"},
		"a fleetd's port": {port(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"version":"dev"}`)) }), "already serves a desk (fleetd)"},
		"another host's port": {port(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"version":"dev","kind":"desk"}`))
		}), "runs on this machine already"},
		"something else's port": {port(http.NotFound), "address already in use"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			tmux := filepath.Join(tmp, "tmux")
			testexec.WriteScript(t, tmux, "#!/bin/sh\nexit 1\n")
			o := Options{Dir: filepath.Join(tmp, "state"), desk: func(m *desk.Manager) { m.Tmux, m.Shell, m.Home, m.SystemdRun = tmux, "/bin/sh", tmp, "" }}
			k.with(t, &o)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			o.started = func(string) { cancel() } // it must not come to this
			if err := Run(ctx, o); err == nil || !strings.Contains(err.Error(), k.says) {
				t.Errorf("got %v, want %q", err, k.says)
			}
		})
	}
}

// Two hosts on one state would both write the desk's record.
func TestOneHostPerFolder(t *testing.T) {
	t.Parallel()
	r := start(t, nil)
	o := Options{Dir: r.dir, desk: func(m *desk.Manager) { m.Tmux = "/bin/sh" }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o.started = func(string) { cancel() } // it must not come to this
	if err := Run(ctx, o); err == nil || !strings.Contains(err.Error(), "another fleetdesk host") {
		t.Errorf("got %v", err)
	}
	if got := Address(r.dir); got != r.loopback {
		t.Errorf("Address: %s, want %s", got, r.loopback)
	}
}

func TestTheTokenStaysAndIsPrivate(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "a", "host")
	if err := private(dir); err != nil {
		t.Fatal(err)
	}
	one, err := token(dir)
	two, err2 := token(dir)
	if err != nil || err2 != nil || one != two || len(one) < 40 {
		t.Errorf("%v %v, the same: %v, %d letters", err, err2, one == two, len(one))
	}
	fi, _ := os.Stat(filepath.Join(dir, tokenFile))
	di, _ := os.Stat(dir)
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Errorf("modes %v %v", fi.Mode(), di.Mode())
	}
}
