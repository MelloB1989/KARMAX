package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

const rigHost = "kali.tailnet-example.ts.net:7878"

// lateBody is a POST whose body comes only after between.
func lateBody(c *chatRig, ip, path, body string, between func()) *httptest.ResponseRecorder {
	pr, pw := io.Pipe()
	req := httptest.NewRequest("POST", path, pr)
	req.RemoteAddr, req.Host = ip+":1234", rigHost
	rec, done := httptest.NewRecorder(), make(chan struct{})
	go func() { c.h.ServeHTTP(rec, req); close(done) }()
	time.Sleep(200 * time.Millisecond)
	between()
	go func() { io.WriteString(pw, body); pw.Close() }()
	<-done
	return rec
}

// A right that goes while a request's body is still coming is gone when it has come.
func TestARightLostWhileTheBodyComes(t *testing.T) {
	t.Parallel()
	gone := func(c *chatRig) { c.yaml("groups: {}\n") }
	for name, k := range map[string]struct {
		ip, path string
		change   func(c *chatRig)
	}{
		"a send, out of the group":   {friendIP, chats + "/chat-friend/messages", gone},
		"a create, out of the group": {friendIP, chats, gone},
		"a send, chat.send taken": {outIP, chats + "/chat-out/messages", func(c *chatRig) {
			c.yaml("groups:\n  builders:\n    logins: [stranger@other.org]\n    access: [chat.view]\n")
		}},
	} {
		for _, watched := range []bool{true, false} { // whether fleetd has noticed the file by itself yet
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				c := newChatRig(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if watched {
					go c.g.Run(ctx)
				}
				rec := lateBody(c, k.ip, k.path, `{"dir":"`+c.root+`","text":"id"}`, func() {
					k.change(c)
					if watched {
						time.Sleep(1500 * time.Millisecond)
					}
				})
				if did := c.f.did(); len(did) > 0 || rec.Code != 403 {
					t.Errorf("noticed %v: %d %s, did %q", watched, rec.Code, rec.Body, did)
				}
			})
		}
	}
}

// A page that makes its own name fleetd's address sends no Origin with a GET, only that name as its Host.
func TestAPageOfAnotherNameIsRefused(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	req := httptest.NewRequest("GET", "http://evil.example.net:7878"+chats+"/desk-1/messages", nil)
	req.RemoteAddr = opIP + ":1234"
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("a page at evil.example.net reads the desk: %s", strings.TrimSpace(rec.Body.String()))
	}
}

// from is a request of ip's with that Host.
func (c *chatRig) from(ip, host, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr, req.Host = net.JoinHostPort(ip, "1234"), host
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	return rec
}

func TestTheChatAPIIsAtFleetdsOwnNamesAlone(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	for host, want := range map[string]int{
		rigHost: 200, "KALI.Tailnet-Example.ts.net.": 200, "kali:7878": 200, "kali": 200, "100.64.0.1:7878": 200, "100.64.0.1": 200, "[fd7a::1]:7878": 200, "[fd7a::1]": 200,
		"evil.example.net": 403, "": 403, "kali.evil.example.net": 403, "kali.tailnet-example.ts.net.evil.example.net": 403, "100.64.0.1.example.net": 403,
		"100.64.0.2:7878": 403, "127.0.0.1:7878": 403, "localhost:7878": 403, "box": 403, "[::1]:7878": 403,
	} {
		for _, ip := range []string{opIP, outIP} {
			if rec := c.from(ip, host, "GET", chats, ""); rec.Code != want {
				t.Errorf("%s at %q: %d %s", ip, host, rec.Code, rec.Body)
			}
		}
		if rec := c.from(opIP, host, "GET", "/v1/status", ""); rec.Code != 200 { // a name of the operator's own still works there
			t.Errorf("status at %q: %d", host, rec.Code)
		}
	}
}

// What runs on fleetd's machine passes for its owner to Tailscale: it gets nothing here, whoever that is.
func TestFleetdsOwnMachineMayNotChat(t *testing.T) {
	t.Parallel()
	for name, as := range map[string]func(h *host, ip string){
		"the listener's address": func(h *host, ip string) { h.listen = netip.MustParseAddr(ip) },
		"an interface's address": func(h *host, ip string) {
			h.addrs = func() ([]net.Addr, error) {
				return []net.Addr{&net.IPNet{IP: net.ParseIP(ip), Mask: net.CIDRMask(32, 32)}}, nil
			}
		},
		"tailscaled's address": func(h *host, ip string) {
			h.ask = func(context.Context) (tailnet.Peer, error) {
				return tailnet.Peer{IPs: []netip.Addr{netip.MustParseAddr(ip)}}, nil
			}
		},
		"addresses that fail": func(h *host, ip string) { h.addrs = func() ([]net.Addr, error) { return nil, errors.New("no") } },
		"its node, by its name": func(h *host, ip string) {
			h.ask = func(context.Context) (tailnet.Peer, error) { return tailnet.Peer{DNSName: "Node.ts.net"}, nil }
		},
	} {
		h := newHost("100.64.0.1:7878", nil)
		h.addrs = func() ([]net.Addr, error) { return nil, nil }
		r := httptest.NewRequest("GET", "/", nil)
		for _, ip := range []string{"100.64.0.77", "fd7a::77"} {
			r.RemoteAddr = net.JoinHostPort(ip, "1")
			who := tailnet.Who{Node: "node.ts.net."}
			if h.made(r, who) {
				t.Fatalf("%s: %s is this machine before", name, ip)
			}
			if strings.HasPrefix(ip, "fd") && name == "an interface's address" {
				continue
			}
			as(h, ip)
			h.next = time.Time{}
			if !h.made(r, who) {
				t.Errorf("%s: %s is another machine", name, ip)
			}
			h = newHost("100.64.0.1:7878", nil)
			h.addrs = func() ([]net.Addr, error) { return nil, nil }
		}
	}

	c := newChatRig(t)
	for _, ip := range []string{opIP, outIP, friendIP} { // an admin, a member, a guest in a group: each from the machine itself
		who := tailnetWho[ip]
		own := fakeWho{"100.64.0.1": who}
		h := Tailnet(c.api, own, c.d, c.cfg, WithGroups(c.g), WithHost(c.self))
		req := func(method, path, body string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.RemoteAddr, r.Host = "100.64.0.1:1234", rigHost
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			return rec
		}
		for _, r := range [][3]string{{"GET", chats, ""}, {"POST", chats, `{"dir":"` + c.root + `"}`}, {"GET", chats + "/chat-out", ""}, {"GET", chats + "/chat-out/messages", ""}, {"POST", chats + "/chat-out/messages", `{"text":"x"}`}, {"DELETE", chats + "/chat-out", ""}} {
			if rec := req(r[0], r[1], r[2]); rec.Code != 403 || !strings.Contains(rec.Body.String(), "fleetd's own machine") {
				t.Errorf("%s: %s %s: %d %s", who.Login, r[0], r[1], rec.Code, rec.Body)
			}
		}
		if rec := req("GET", "/v1/whoami", ""); strings.Contains(rec.Body.String(), "chat.") || strings.Contains(rec.Body.String(), "builders") || (rec.Code == 200) != (ip != outIP) {
			t.Errorf("%s: whoami: %d %s", who.Login, rec.Code, rec.Body)
		}
	}
	if did := c.f.did(); len(did) > 0 {
		t.Errorf("did %q", did)
	}
}

// The right is asked for last by the desk itself, right before the paste and right before the start.
func TestARightLostAtTheLastMoment(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	c.f.before = func() { c.yaml("groups: {}\n") }
	if rec := c.do(friendIP, "POST", chats+"/chat-friend/messages", `{"text":"x"}`); rec.Code != 403 || len(c.f.did()) > 0 {
		t.Errorf("a message: %d %s", rec.Code, rec.Body)
	}
	c.yaml(c.groups())
	c.f.ready = c.f.before
	if rec := c.do(friendIP, "POST", chats, `{"dir":"`+c.root+`"}`); rec.Code != 403 || len(c.f.did()) > 0 {
		t.Errorf("a start: %d %s", rec.Code, rec.Body)
	}
	c.yaml(c.groups())
	c.f.ready = nil
	rec := c.do(friendIP, "POST", chats, `{"dir":"`+c.root+`","text":"x"}`) // its session may start, its message not
	if did := c.f.did(); len(did) != 1 || did[0] != "create" {
		t.Errorf("a first message: %d %s, did %q", rec.Code, rec.Body, did)
	}
}

// A body that does not come ends its request.
func TestABodyThatDoesNotCome(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = outIP + ":1234"
		c.h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST %s/chat-out/messages HTTP/1.1\r\nHost: %s\r\nContent-Length: 100\r\n\r\n{", chats, rigHost)
	began := time.Now()
	conn.SetReadDeadline(began.Add(chatBodyWait + 10*time.Second))
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || res.StatusCode != 400 || time.Since(began) < chatBodyWait-time.Second {
		t.Errorf("after %s: %+v %v", time.Since(began), res, err)
	}
	if did := c.f.did(); len(did) > 0 {
		t.Errorf("did %q", did)
	}
}

func TestOneLoginHoldsTenReads(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{}, 64)
	poll := func(ip, path string) {
		req := httptest.NewRequest("GET", chats+path+"/messages?wait=50", nil).WithContext(ctx)
		req.RemoteAddr, req.Host = ip+":1234", rigHost
		c.h.ServeHTTP(httptest.NewRecorder(), req)
		done <- struct{}{}
	}
	for range fleetapi.ChatMaxHeld {
		go poll(outIP, "/chat-out")
		go poll(opIP, "/chat-op")
	}
	for _, k := range [][2]string{{outIP, "/chat-out"}, {opIP, "/chat-op"}} {
		for try := 0; ; try++ {
			if code := c.do(k[0], "GET", chats+k[1]+"/messages", "").Code; code == 429 {
				break
			} else if code != 200 || try > 500 {
				t.Fatalf("%s: %d with %d open", k[0], code, fleetapi.ChatMaxHeld)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if code := c.do(friendIP, "GET", chats+"/chat-friend/messages", "").Code; code != 200 {
		t.Errorf("another person: %d", code)
	}
	cancel()
	for range 2 * fleetapi.ChatMaxHeld {
		<-done
	}
	if code := c.do(outIP, "GET", chats+"/chat-out/messages", "").Code; code != 200 {
		t.Errorf("once they are over: %d", code)
	}
}

func TestAChatFolderHasAPlainPath(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	for i, name := range []string{"#(id)", "a#b", "a\nb", "a\tb", "a\x7f", "a\u0085"} {
		dir := filepath.Join(c.root, name)
		link := filepath.Join(c.root, fmt.Sprint("link", i))
		if err := errors.Join(os.Mkdir(dir, 0o755), os.Symlink(dir, link)); err != nil {
			t.Fatal(err)
		}
		q := func(dir string) string {
			return strings.NewReplacer("\n", `\n`, "\t", `\t`, "\x7f", `\u007f`).Replace(dir)
		}
		for _, k := range [][2]string{{outIP, dir}, {opIP, dir}, {outIP, link}} {
			if rec := c.do(k[0], "POST", chats, `{"dir":"`+q(k[1])+`"}`); rec.Code != 400 {
				t.Errorf("%s in %q: %d %s", k[0], k[1], rec.Code, rec.Body)
			}
		}
	}
	if did := c.f.did(); len(did) > 0 {
		t.Errorf("did %q", did)
	}
}

// What goes wrong in fleetd is its log's to tell.
func TestAFailureTellsNothingOfTheHost(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	c.f.sayErr = errors.New("as builder: exit 1 (/home/op/.karmax/fleet)")
	if rec := c.do(outIP, "POST", chats+"/chat-out/messages", `{"text":"x"}`); rec.Code != 500 || strings.Contains(rec.Body.String(), "/home") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := c.do(outIP, "POST", chats, `{"dir":"`+c.root+`","text":"x"}`); rec.Code != 200 || strings.Contains(rec.Body.String(), "/home/op") || !strings.Contains(rec.Body.String(), "not delivered") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// A group has its rights once its user passed the check, and none when it does not.
func TestAGroupWaitsForItsUsersCheck(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	bad := map[string]bool{"watcher": true}
	hold := make(chan struct{})
	c.g.CheckUser = func(_ context.Context, u string) error {
		<-hold
		if bad[u] {
			return errors.New("it can read fleet.db")
		}
		return nil
	}
	code := func(ip string) int { return c.do(ip, "GET", chats, "").Code }
	if a, b := code(outIP), code(opIP); a != 403 || b != 200 {
		t.Errorf("before the check: a builder %d, an admin %d", a, b)
	}
	close(hold)
	for try := 0; code(outIP) != 200; try++ {
		if try > 500 {
			t.Fatal("a builder is still refused")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := code(ramIP); got != 403 {
		t.Errorf("a group whose user fails: %d", got)
	}
	c.g.mu.Lock()
	logged := slices.Clone(c.logged)
	c.g.mu.Unlock()
	if !slices.ContainsFunc(logged, func(l string) bool { return strings.Contains(l, "watcher") && strings.Contains(l, "fleet.db") }) {
		t.Errorf("logged %q", logged)
	}
	c.yaml(c.groups() + "\n") // saved again: who passed keeps it meanwhile
	if got := code(outIP); got != 200 {
		t.Errorf("while it is checked again: %d", got)
	}
}

// A person taken out of a session's groups loses the session, a while after.
func TestASessionEndsAfterItsPersonsRight(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	since, now := map[string]time.Time{}, time.Now()
	look := func(after time.Duration) string {
		now = now.Add(after)
		c.g.endOrphans(t.Context(), c.f, since, now)
		return strings.Join(c.f.did(), " ")
	}
	const full = OrphanGrace + time.Second
	if got := look(0) + look(full); got != "" {
		t.Errorf("with every right: %s", got)
	}
	c.yaml("") // being saved
	if got := look(0); got != "" {
		t.Errorf("at once: %s", got)
	}
	c.yaml(c.groups())
	if got := look(full) + look(full); got != "" {
		t.Errorf("after it was whole again: %s", got)
	}
	c.yaml("groups: [")
	if got := look(full) + look(full); got != "" {
		t.Errorf("a broken file: %s", got)
	}
	c.yaml(strings.Replace(c.groups(), "Stranger@Other.org, ", "", 1))
	if got := look(0) + look(time.Second); got != "" {
		t.Errorf("too early: %s", got)
	}
	if got := look(full); got != "end chat-out" {
		t.Errorf("ended %q", got)
	}
	os.Remove(c.file) // no groups at all: no admin's or desk's session goes
	if got := look(0) + look(full); got != "end chat-friend end chat-mate" {
		t.Errorf("ended %q", got)
	}
}

var _ ChatDesk = (*desk.Manager)(nil)

// That tmux, or fleetd's own database, does not answer now is no end of a chat: neither its status nor 409 says so.
func TestAChatNobodyCouldLookAtHasNotEnded(t *testing.T) {
	t.Parallel()
	for want, s := range map[string]fleetapi.DeskSession{
		fleetapi.ChatIdle:  {Claude: "x", Error: "tmux: server exited unexpectedly", Unseen: true},
		fleetapi.ChatEnded: {Claude: "x", Error: "it was not started again"},
	} {
		if got := chatStatus(s); got != want {
			t.Errorf("%+v is %s, want %s", s, got, want)
		}
	}
	guest := &Caller{Role: "guest"}
	next := make(chan struct{})
	st := newStanding(guest, next, func() <-chan struct{} { return next }, func() (*Caller, error) { return nil, unreadable{errors.New("database is locked")} })
	st.readFor = time.Minute
	close(next)
	r := httptest.NewRequest("POST", chats+"/chat-out/messages", nil)
	_, err := chatNow(r.WithContext(context.WithValue(r.Context(), standingKey{}, st)))
	rec := httptest.NewRecorder()
	answer(rec, nil, chatErr(r, err))
	if rec.Code != 503 {
		t.Errorf("an access list that cannot be read now: %d %s", rec.Code, rec.Body)
	}
}

// A message that may have arrived is said to be that, and never sent twice under its id.
func TestAMessageThatMayHaveArrived(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	c.f.sayErr = fmt.Errorf("%w (exit 1 in /home/op)", desk.ErrUnsure)
	for range 2 {
		rec := c.do(outIP, "POST", chats+"/chat-out/messages", `{"text":"x","id":"request-1"}`)
		if rec.Code != 503 || !strings.Contains(rec.Body.String(), "not known whether") || strings.Contains(rec.Body.String(), "/home") {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	}
	if said := c.f.did(); len(said) != 1 {
		t.Errorf("%q", said)
	}
	rec := c.do(outIP, "POST", chats, `{"dir":"`+c.root+`","text":"x"}`)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "not delivered") || !strings.Contains(rec.Body.String(), "not known whether") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
