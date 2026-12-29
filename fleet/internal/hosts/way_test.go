package hosts

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// desk answers what a check and a list ask for; with a token it wants it.
func desk(token, kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			fmt.Fprintf(w, `{"ok":true,"kind":%q}`, kind)
			return
		}
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintf(w, `{"error":"not you: %s"}`, r.Header.Get("Authorization"))
			return
		}
		switch r.URL.Path {
		case "/v1/whoami":
			_, _ = io.WriteString(w, `{"scope":"full"}`)
		case "/v1":
			_, _ = io.WriteString(w, `{"routes":[{"route":"GET /v1/desk"},{"route":"GET /v1/whoami"}]}`)
		default:
			_ = json.NewEncoder(w).Encode(fleetapi.DeskList{Host: "h", Version: "1", Sessions: []fleetapi.DeskSession{{Name: "s"}}})
		}
	}
}

// emptyBook is a book of its own in the folder that everything uses.
func emptyBook(t *testing.T) *Book {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("FLEETCTL_SERVER_FILE", filepath.Join(home, "cfg", "server"))
	return open(t)
}

func soon(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// addr is a box's address without the scheme.
func addr(b *box) string { return strings.TrimPrefix(b.URL, "http://") }

// TestHelperRelay is the made-up ssh's connection: standard input and output to RELAY_ADDR.
func TestHelperRelay(t *testing.T) {
	to := os.Getenv("RELAY_ADDR")
	if to == "" {
		return
	}
	c, err := net.Dial("tcp", to)
	if err != nil {
		os.Exit(1)
	}
	go func() { _, _ = io.Copy(c, os.Stdin); os.Exit(0) }()
	_, _ = io.Copy(os.Stdout, c)
	os.Exit(0)
}

// madeUpSSH puts an ssh on PATH that knows machines: each is a folder that is
// its home, with the address of its desk in the file "relay". What it is
// called with goes to the file returned.
func madeUpSSH(t *testing.T, machines map[string]string) (record string) {
	t.Helper()
	dir := t.TempDir()
	record = filepath.Join(dir, "calls")
	var cases strings.Builder
	for name, home := range machines {
		fmt.Fprintf(&cases, "  %s) home=%q ;;\n", name, home)
	}
	put(t, filepath.Join(dir, "ssh"), `#!/bin/sh
echo "$@" >> `+record+`
while [ "$1" = -o ] || [ "$1" = -p ]; do shift 2; done
case "$1" in
`+cases.String()+`  *) echo "ssh: Could not resolve hostname $1" >&2; exit 255 ;;
esac
shift
if [ "$1" = -W ]; then
  export HOSTS_TEST_OPEN=relay RELAY_ADDR="$(cat "$home/relay")"
  exec `+os.Args[0]+` -test.run '^TestHelperRelay$'
fi
exec cat "$home/${2#"~/"}"
`)
	if err := os.Chmod(filepath.Join(dir, "ssh"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return record
}

func TestAddOverSSHTakesTheTokenOfTheServiceThatAnswers(t *testing.T) {
	const fleetdTok, deskTok = "made-up-fleetd-token", "made-up-desk-token"
	for _, c := range []struct{ kind, want, other string }{{"", fleetdTok, deskTok}, {"desk", deskTok, fleetdTok}} {
		t.Run("kind "+c.kind, func(t *testing.T) {
			b := emptyBook(t)
			a := newBox(t, desk(c.want, c.kind))
			home := t.TempDir()
			put(t, filepath.Join(home, "relay"), addr(a))
			put(t, filepath.Join(home, fleetdToken), fleetdTok+"\n")
			put(t, filepath.Join(home, deskToken), deskTok+"\n")
			calls := madeUpSSH(t, map[string]string{"ada@box-a": home})
			st, err := b.Add(soon(t), Host{SSH: "ada@box-a:2222"})
			if err != nil || st.State != StateUp || st.Name != "box-a" || st.Scope != "full" || !st.Has["GET /v1/desk"] || st.Reach != ReachSSH {
				t.Fatalf("%+v, %v", st, err)
			}
			cl, err := b.Client(st.ID)
			if err != nil {
				t.Fatal(err)
			}
			if l, err := cl.Desk(soon(t), 0); err != nil || len(l.Sessions) != 1 {
				t.Fatalf("%+v, %v", l, err)
			}
			if a.saw(c.other) {
				t.Fatal("the service got the other one's token")
			}
			if tokenOf(t, b, st.ID) != c.want {
				t.Fatal("the token is not kept")
			}
			p, _ := b.StateFile(st.ID, TokenFile)
			if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
				t.Fatalf("%v, %v", fi, err)
			}
			got, _ := os.ReadFile(calls)
			if strings.Contains(string(got), c.want) || !strings.Contains(string(got), "-p 2222 ada@box-a -W 127.0.0.1:7878") {
				t.Fatalf("ssh ran as\n%s", got)
			}
			if raw, _ := os.ReadFile(b.path()); strings.Contains(string(raw), c.want) {
				t.Fatal("hosts.json has the token")
			}
			// Added again, it is the same host.
			if again, err := b.Add(soon(t), Host{SSH: "ada@box-a:2222"}); err != nil || again.ID != st.ID || len(b.List()) != 1 {
				t.Fatalf("%+v, %v", again, err)
			}
		})
	}
}

func TestOnlyTheOtherServicesTokenIsThere(t *testing.T) {
	b := emptyBook(t)
	a := newBox(t, desk("made-up-desk-token", "desk"))
	home := t.TempDir()
	put(t, filepath.Join(home, "relay"), addr(a))
	put(t, filepath.Join(home, fleetdToken), "made-up-fleetd-token\n")
	madeUpSSH(t, map[string]string{"box-a": home})
	if st, err := b.Add(soon(t), Host{SSH: "box-a"}); err == nil || st.State == StateUp || a.saw("Bearer") || len(b.List()) != 0 {
		t.Fatalf("%+v, %v, %q", st, err, a.tokens())
	}
}

// Two hosts over ssh have the same address on their own machines.
func TestTwoHostsAtOnceEachGetTheirOwnToken(t *testing.T) {
	b := emptyBook(t)
	machines, boxes := map[string]string{}, map[string]*box{}
	for _, n := range []string{"box-a", "box-b"} {
		tok := "made-up-token-" + n
		boxes[n] = newBox(t, desk(tok, ""))
		machines[n] = t.TempDir()
		put(t, filepath.Join(machines[n], "relay"), addr(boxes[n]))
		put(t, filepath.Join(machines[n], fleetdToken), tok)
	}
	madeUpSSH(t, machines)
	ids := map[string]string{}
	for n := range machines {
		st, err := b.Add(soon(t), Host{SSH: n})
		if err != nil {
			t.Fatal(err)
		}
		ids[n] = st.ID
	}
	var wg sync.WaitGroup
	ctx := soon(t)
	eight := make(chan struct{}, 8)
	for i := range 200 {
		n := []string{"box-a", "box-b"}[i%2]
		wg.Go(func() {
			eight <- struct{}{}
			defer func() { <-eight }()
			cl, err := b.Client(ids[n])
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := cl.Desk(ctx, 0); err != nil {
				t.Errorf("%s: %v", n, err)
			}
		})
	}
	wg.Wait()
	for n, x := range boxes {
		if got := x.tokens(); slices.ContainsFunc(got, func(s string) bool { return s != "" && s != "Bearer made-up-token-"+n }) || x.requests() < 100 {
			t.Errorf("%s got %q in %d requests", n, got, x.requests())
		}
	}
}

// onTailnetAs makes boxes reachable at addresses of the made-up tailnet: the
// proxy that stands for Tailscale's userspace mode dials them. It is asked
// for an address, never for a name.
func onTailnetAs(t *testing.T, names map[string]*box) {
	t.Helper()
	p := newBox(t, func(w http.ResponseWriter, r *http.Request) {
		b := names[r.URL.Host]
		if b == nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		out := r.Clone(r.Context())
		out.RequestURI, out.URL.Host, out.Host = "", addr(b), ""
		resp, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
	u, _ := url.Parse(p.URL)
	old := proxyFromEnv
	proxyFromEnv = func(*http.Request) (*url.URL, error) { return u, nil }
	t.Cleanup(func() { proxyFromEnv = old })
}

const atA = "http://box-a." + netA + ":7878"

func quiet(t *testing.T) *[]string {
	var mu sync.Mutex
	said := &[]string{}
	old := TokenNote
	TokenNoted.Clear()
	TokenNote = func(s string) { mu.Lock(); *said = append(*said, s); mu.Unlock() }
	t.Cleanup(func() { TokenNote = old; TokenNoted.Clear() })
	return said
}

func TestAnotherDeviceAtASavedAddress(t *testing.T) {
	b := emptyBook(t)
	said := quiet(t)
	a := newBox(t, desk("", ""))
	ts := newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "box-a", ip: "100.64.0.1"}}})
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": a, "100.64.0.2:7878": a, "100.64.0.3:7878": a, "100.64.0.4:7878": a})
	st, err := b.Add(soon(t), Host{URL: "box-a." + netA})
	if err != nil || st.State != StateUp || st.URL != atA || st.Tailnet != netA || st.Name != "box-a" {
		t.Fatalf("%+v, %v", st, err)
	}
	// No token is kept: the same owner's new device is taken, and said once.
	ts.set(netA, device{id: "n2", name: "box-a", ip: "100.64.0.2"})
	time.Sleep(seenFor)
	for range 2 {
		if st := b.Check(soon(t), st.ID); st.State != StateUp {
			t.Fatalf("%+v", st)
		}
	}
	if len(*said) != 1 || !strings.Contains((*said)[0], "box-a") {
		t.Fatalf("said %q", *said)
	}
	// With no device there, nothing is sent, not even without a token.
	n := a.requests()
	ts.set(netA, []device{}...)
	time.Sleep(seenFor)
	if st := b.Check(soon(t), st.ID); st.State != StateOff || a.requests() != n || !strings.Contains(st.Why, "not on the tailnet") {
		t.Fatalf("%+v, %d requests", st, a.requests()-n)
	}
	// Another person's is not.
	ts.set(netA, device{id: "n3", name: "box-a", ip: "100.64.0.3", owner: 1})
	time.Sleep(seenFor)
	if st := b.Check(soon(t), st.ID); st.State != StateDenied || a.requests() != n || !strings.Contains(st.Why, "hosts add "+atA) {
		t.Fatalf("%+v, %d requests", st, a.requests()-n)
	}
	// With a token kept, nor is the same owner's, until the person says so.
	ts.set(netA, device{id: "n4", name: "box-a", ip: "100.64.0.4"})
	p, _ := b.StateFile(st.ID, TokenFile)
	put(t, p, tokA)
	time.Sleep(seenFor)
	if st := b.Check(soon(t), st.ID); st.State != StateDenied || a.requests() != n {
		t.Fatalf("%+v, %d requests", st, a.requests()-n)
	}
	// The way that every older command uses holds the token back as well.
	c := &Conn{Base: atA, Tailnet: netA, Reached: time.Now()}
	if op, err := c.AsOperator(); err == nil {
		if err := op.Do("GET", "/v1/x", nil, nil); err == nil || a.saw(tokA) {
			t.Fatalf("%v, %q", err, a.tokens())
		}
	}
	again, err := b.Add(soon(t), Host{URL: atA})
	if err != nil || again.ID != st.ID {
		t.Fatalf("%+v, %v", again, err)
	}
	if st := b.Check(soon(t), st.ID); st.State != StateUp || tokenOf(t, b, st.ID) != tokA {
		t.Fatalf("%+v", st)
	}
}

func TestATailnetHostNeedsItsTailnet(t *testing.T) {
	b := emptyBook(t)
	a := newBox(t, desk("", ""))
	ts := newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "box-a", ip: "100.64.0.1"}}, netB: nil})
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": a, "100.64.0.2:7878": a, "100.64.0.3:7878": a, "100.64.0.4:7878": a})
	st, err := b.Add(soon(t), Host{URL: atA, Name: "desk-a"})
	if err != nil || st.Name != "desk-a" {
		t.Fatalf("%+v, %v", st, err)
	}
	ts.set(netB)
	time.Sleep(seenFor)
	n := a.requests()
	if st := b.Check(soon(t), st.ID); st.State != StateNeedsSwitch || a.requests() != n {
		t.Fatalf("%+v, %d requests on another tailnet", st, a.requests()-n)
	}
	// Taken off the tailnet, it is off, not whoever has the name next.
	ts.set(netA, []device{}...)
	ts.mu.Lock()
	ts.nets[netA] = nil
	ts.mu.Unlock()
	time.Sleep(seenFor)
	if st := b.Check(soon(t), st.ID); st.State != StateOff || a.requests() != n {
		t.Fatalf("%+v, %d requests", st, a.requests()-n)
	}
}

func TestAClientEndsWithItsHost(t *testing.T) {
	b := emptyBook(t)
	a := newBox(t, desk(tokA, ""))
	put(t, filepath.Join(os.Getenv("HOME"), fleetdToken), tokA)
	st, err := b.Add(soon(t), Host{URL: a.URL})
	if err != nil || st.Reach != ReachLocal {
		t.Fatalf("%+v, %v", st, err)
	}
	cl, err := b.Client(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Desk(soon(t), 0); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove(st.ID); err != nil {
		t.Fatal(err)
	}
	n := a.requests()
	if _, err := cl.Desk(soon(t), 0); err == nil || a.requests() != n {
		t.Fatalf("a removed host still got a request: %v", err)
	}
	if p := filepath.Join(b.dir, "hosts", st.ID); exists(p) {
		t.Fatalf("%s is left", p)
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestWhatIsNoHost(t *testing.T) {
	b := emptyBook(t)
	newTailscale(t, netA, map[string][]device{netA: nil})
	for _, h := range []Host{{}, {URL: "ftp://box-a"}, {URL: "http://box-a/path"}, {URL: "http://ada:x@box-a:7878"}, {URL: "http://box-a?x"},
		{SSH: "-oProxyCommand=x"}, {SSH: "box-a", URL: "http://192.0.2.1:7878"}, {Reach: "carrier-pigeon", URL: "http://box-a"},
		{Reach: ReachLocal, URL: "http://192.0.2.1:7878"}, {URL: "http://box-a", Name: "a/b"}} {
		if st, err := b.Add(soon(t), h); err == nil {
			t.Errorf("%+v was added: %+v", h, st)
		}
	}
	if len(b.List()) != 0 {
		t.Fatalf("%+v", b.List())
	}
	for what, h := range map[string]http.HandlerFunc{
		"rubbish":  func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>\x1b[2J") },
		"no scope": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "{}") },
		"terminal codes": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `{"error":"\u001b[2Jno"}`)
		},
	} {
		a := newBox(t, h)
		c := &Conn{Base: a.URL}
		if st := c.probe(soon(t)); st.State == StateUp || st.Why == "" || strings.ContainsRune(st.Why, 0x1b) {
			t.Errorf("%s: %+v", what, st)
		}
	}
}

func TestUseAndCurrent(t *testing.T) {
	b := emptyBook(t)
	x, y, z := newBox(t, desk("", "")), newBox(t, desk("", "")), newBox(t, desk(tokA, ""))
	newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "box-a", ip: "100.64.0.1"}, {id: "n2", name: "box-b", ip: "100.64.0.2"}}})
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": x, "100.64.0.2:7878": y})
	put(t, filepath.Join(os.Getenv("HOME"), fleetdToken), tokA)
	var ids []string
	for _, h := range []Host{{URL: "box-a." + netA}, {URL: "box-b." + netA}, {URL: z.URL, Name: "here"}} {
		st, err := b.Add(soon(t), h)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, st.ID)
	}
	is := func(want string) {
		t.Helper()
		if h, err := b.Current(); err != nil || h.ID != want {
			t.Fatalf("%+v, %v", h, err)
		}
	}
	is(ids[0]) // adding chooses nothing
	for _, i := range []int{1, 2, 0} {
		if err := b.Use(soon(t), ids[i]); err != nil {
			t.Fatal(err)
		}
		is(ids[i])
		c := &Conn{}
		if err := c.TailnetFleet(); err != nil || c.id != ids[i] {
			t.Fatalf("a command without --host goes to %s: %v", c.Base, err)
		}
	}
}

// A follower that starts on one saved host and moves to a tailnet's takes nothing along.
func TestAFollowerLeavesTheTokenBehind(t *testing.T) {
	b := emptyBook(t)
	here, there := newBox(t, desk(tokA, "")), newBox(t, desk("", ""))
	put(t, filepath.Join(os.Getenv("HOME"), fleetdToken), tokA)
	st, err := b.Add(soon(t), Host{URL: here.URL})
	if err != nil {
		t.Fatal(err)
	}
	newTailscale(t, netA, map[string][]device{netA: nil})
	if err := SaveFleet(Fleet{Tailnet: netA, URL: there.URL, Host: "box-b", Reached: time.Now()}); err != nil {
		t.Fatal(err)
	}
	c, err := b.Conn(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	f := NewFollower(mustTailscaled(t), c, "")
	f.Poll(soon(t))
	if _, err := (&API{C: c, F: f}).Desk(soon(t), 0); err != nil {
		t.Fatal(err)
	}
	if there.requests() == 0 || there.saw("Bearer") {
		t.Fatalf("%d requests, %q", there.requests(), there.tokens())
	}
}

func mustTailscaled(t *testing.T) tailnet.Statuser {
	t.Helper()
	ts, err := Tailscaled()
	if err != nil {
		t.Fatal(err)
	}
	return ts
}
