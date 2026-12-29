package fleetctl

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// tailnetFleetdFake is a fleetd on the tailnet: it knows this device with scope
// ("" refuses it, as fleetd does an untagged device), and its watch answers
// since 0 at once and otherwise waits, as a long poll.
type tailnetFleetdFake struct {
	name, scope string
	srv         *httptest.Server
	mu          sync.Mutex
	paths       []string
}

func newTailnetFleetd(t *testing.T, name, scope string) *tailnetFleetdFake {
	f := &tailnetFleetdFake{name: name, scope: scope}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if f.scope == "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"this device is not tagged: ask the operator"}`)
			return
		}
		switch r.URL.Path {
		case "/v1/whoami":
			_ = json.NewEncoder(w).Encode(map[string]string{"scope": f.scope, "name": "ram@example.com"})
		case "/v1/tasks":
			_, _ = io.WriteString(w, `[]`)
		case fleetapi.PathWatch:
			if r.URL.Query().Get("since") != "0" {
				<-r.Context().Done()
				return
			}
			_ = json.NewEncoder(w).Encode(fleetapi.Snapshot{Seq: 7, Me: fleetapi.Me{Name: f.name}})
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *tailnetFleetdFake) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.paths {
		if p == path {
			n++
		}
	}
	return n
}

// fakePeer is a device on a tailnet: this device's owner's, unless owner
// names someone else or it is tagged.
type fakePeer struct {
	name, ip       string
	offline        bool
	curAddr, relay string
	owner          string
	tagged         bool
}

// switchingTailscaled is a LocalAPI whose tailnet the test switches.
type switchingTailscaled struct {
	sock  string
	mu    sync.Mutex
	on    string
	nets  map[string][]fakePeer
	asked atomic.Int32
}

func newSwitchingTailscaled(t *testing.T, nets map[string][]fakePeer, on string) *switchingTailscaled {
	f := &switchingTailscaled{sock: filepath.Join(t.TempDir(), "ts.sock"), nets: nets, on: on}
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.asked.Add(1)
		f.mu.Lock()
		on, peers := f.on, f.nets[f.on]
		f.mu.Unlock()
		type peer struct {
			ID                string
			HostName, DNSName string
			TailscaleIPs      []string
			Online            bool
			CurAddr, Relay    string
			UserID            int
			Tags              []string
		}
		users := map[string]map[string]string{"1": {"LoginName": "ram@example.com"}, "2": {"LoginName": "sam@example.com"},
			"3": {"LoginName": "tagged-devices"}}
		st := map[string]any{"BackendState": "Running",
			"CurrentTailnet": map[string]string{"Name": on, "MagicDNSSuffix": "ts.example.net"},
			"Self":           peer{ID: "n-laptop", HostName: "laptop", DNSName: "laptop.ts.example.net.", TailscaleIPs: []string{"100.64.9.9"}, Online: true, UserID: 1},
			"User":           users}
		if r.URL.Query().Get("peers") != "false" {
			m := map[string]peer{}
			for _, p := range peers {
				q := peer{ID: "n-" + p.name, HostName: p.name, DNSName: p.name + ".ts.example.net.", TailscaleIPs: []string{p.ip},
					Online: !p.offline, CurAddr: p.curAddr, Relay: p.relay, UserID: 1}
				switch {
				case p.tagged:
					q.UserID, q.Tags = 3, []string{"tag:server"}
				case p.owner != "":
					q.UserID = 2
				}
				m["nodekey:"+p.name] = q
			}
			st["Peer"] = m
		}
		_ = json.NewEncoder(w).Encode(st)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Setenv("FLEETCTL_TAILSCALED", f.sock)
	return f
}

func (f *switchingTailscaled) switchTo(tailnet string) {
	f.mu.Lock()
	f.on = tailnet
	f.mu.Unlock()
}

// probes points discovery at the test's servers: an address not in urls is
// a closed port. It returns the addresses probed.
func probes(t *testing.T, urls map[string]string) func() []string {
	var mu sync.Mutex
	var asked []string
	old := hosts.ProbeURL
	hosts.ProbeURL = func(ip netip.Addr) string {
		mu.Lock()
		asked = append(asked, ip.String())
		mu.Unlock()
		if u, ok := urls[ip.String()]; ok {
			return u
		}
		return "http://127.0.0.1:1"
	}
	t.Cleanup(func() { hosts.ProbeURL = old })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), asked...)
	}
}

// laptopEnv is a machine that is not a fleet host, with nothing saved.
func laptopEnv(t *testing.T) string {
	dir := t.TempDir()
	t.Setenv("FLEETD_URL", "")
	t.Setenv("FLEET_TOKEN", "")
	for _, k := range []string{"FLEET_TOKEN_FILE", "FLEET_AGENT_KEY", "FLEET_SANDBOX_KEY"} { // as on a laptop, not in an agent's container
		t.Setenv(k, "")
	}
	t.Setenv("FLEET_CONFIG", filepath.Join(dir, "none.yaml"))
	t.Setenv("FLEETCTL_SERVER_FILE", filepath.Join(dir, "cfg", "server"))
	return dir
}

const (
	home   = "home.example.com"
	office = "office.example.com"
)

// One fleetctl, two tailnets: each command goes to the fleetd of the
// tailnet the machine is on now, found once and then remembered.
func TestCommandsGoToTheCurrentTailnetsFleetd(t *testing.T) {
	laptopEnv(t)
	a, b := newTailnetFleetd(t, "home", "full"), newTailnetFleetd(t, "office", "guest")
	ts := newSwitchingTailscaled(t, map[string][]fakePeer{
		home:   {{name: "build-1", ip: "100.64.0.3"}},
		office: {{name: "runner-1", ip: "100.64.1.3"}},
	}, home)
	probes(t, map[string]string{"100.64.0.3": a.srv.URL, "100.64.1.3": b.srv.URL})

	captureStdout(t, func() error { return run("tasks", []string{"--json"}) })
	if a.count("/v1/tasks") != 1 || b.count("/v1/tasks") != 0 {
		t.Fatalf("on home: a %v b %v", a.paths, b.paths)
	}
	ts.switchTo(office)
	captureStdout(t, func() error { return run("tasks", []string{"--json"}) })
	if b.count("/v1/tasks") != 1 {
		t.Fatalf("on office: b %v", b.paths)
	}
	ts.switchTo(home)
	captureStdout(t, func() error { return run("tasks", []string{"--json"}) })
	if a.count("/v1/tasks") != 2 || a.count("/v1/whoami") != 1 {
		t.Fatalf("home again, probed once: a %v", a.paths)
	}
	got := map[string]string{}
	for _, f := range hosts.LoadFleets() {
		got[f.Tailnet] = f.Host + " " + f.URL
	}
	if got[home] != "build-1 "+a.srv.URL || got[office] != "runner-1 "+b.srv.URL {
		t.Fatalf("saved %v", got)
	}
}

func TestDiscoveryKeepsTheFleetdThatKnowsYou(t *testing.T) {
	web := httptest.NewServer(http.NotFoundHandler())
	defer web.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer slow.Close()
	knows, refuses := newTailnetFleetd(t, "home", "guest"), newTailnetFleetd(t, "other", "")
	admin, admin2 := newTailnetFleetd(t, "admin", "full"), newTailnetFleetd(t, "admin2", "full")
	urls := map[string]string{"100.64.0.1": web.URL, "100.64.0.2": slow.URL, "100.64.0.3": knows.srv.URL,
		"100.64.0.4": refuses.srv.URL, "100.64.0.5": knows.srv.URL, "100.64.0.6": admin.srv.URL, "100.64.0.7": admin2.srv.URL}
	base := []fakePeer{{name: "web-1", ip: "100.64.0.1"}, {name: "slow-1", ip: "100.64.0.2"}, {name: "other-1", ip: "100.64.0.4"},
		{name: "off-1", ip: "100.64.0.5", offline: true}, {name: "nothing-1", ip: "100.64.0.8"}}
	for _, c := range []struct {
		name  string
		peers []fakePeer
		want  string // the host saved, or the error's words
		err   bool
	}{
		{"the one that knows you", []fakePeer{{name: "build-1", ip: "100.64.0.3"}}, "build-1", false},
		{"the admin one of two", []fakePeer{{name: "build-1", ip: "100.64.0.3"}, {name: "admin-1", ip: "100.64.0.6"}}, "admin-1", false},
		{"two admins", []fakePeer{{name: "admin-1", ip: "100.64.0.6"}, {name: "admin-2", ip: "100.64.0.7"}}, "admin-1 " + admin.srv.URL + ", admin-2 " + admin2.srv.URL + "): run fleetctl connect <url>", true},
		{"none", nil, "no fleetd to talk to on tailnet home.example.com: run fleetctl connect", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			laptopEnv(t)
			newSwitchingTailscaled(t, map[string][]fakePeer{home: append(append([]fakePeer(nil), base...), c.peers...)}, home)
			asked := probes(t, urls)
			start := time.Now()
			_, err := newClient()
			if took := time.Since(start); took > 10*time.Second {
				t.Fatalf("took %v", took)
			}
			for _, ip := range asked() {
				if ip == "100.64.0.5" {
					t.Fatal("probed an offline peer")
				}
			}
			if c.err {
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("err %v, want %q", err, c.want)
				}
				if len(hosts.LoadFleets()) != 0 {
					t.Fatalf("saved %v", hosts.LoadFleets())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if f, ok := hosts.FleetOn(home); !ok || f.Host != c.want {
				t.Fatalf("saved %+v", hosts.LoadFleets())
			}
		})
	}
}

// An older fleetctl saved one fleetd: it is the tailnet's it answers on,
// and nothing is probed to find it.
func TestTheOldSavedServerMigrates(t *testing.T) {
	dir := laptopEnv(t)
	a := newTailnetFleetd(t, "home", "full")
	newSwitchingTailscaled(t, map[string][]fakePeer{home: {{name: "build-1", ip: "100.64.0.3"}}}, home)
	asked := probes(t, nil)
	if err := os.MkdirAll(filepath.Join(dir, "cfg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cfg", "server"), []byte(a.srv.URL+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() error { return run("tasks", []string{"--json"}) })
	if a.count("/v1/tasks") != 1 || len(asked()) != 0 {
		t.Fatalf("a %v, probed %v", a.paths, asked())
	}
	if f, ok := hosts.FleetOn(home); !ok || f.URL != a.srv.URL {
		t.Fatalf("saved %+v", hosts.LoadFleets())
	}
}

// The saved fleetd stopped answering (it moved): look again, once.
func TestAFleetdThatStoppedAnsweringIsFoundAgain(t *testing.T) {
	laptopEnv(t)
	a := newTailnetFleetd(t, "home", "full")
	newSwitchingTailscaled(t, map[string][]fakePeer{home: {{name: "build-2", ip: "100.64.0.3"}}}, home)
	probes(t, map[string]string{"100.64.0.3": a.srv.URL})
	if err := hosts.SaveFleet(hosts.Fleet{Tailnet: home, URL: "http://127.0.0.1:1", Host: "build-1"}); err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() error { return run("tasks", []string{"--json"}) })
	if a.count("/v1/tasks") != 1 {
		t.Fatalf("a %v", a.paths)
	}
	if f, _ := hosts.FleetOn(home); f.URL != a.srv.URL || f.Host != "build-2" {
		t.Fatalf("saved %+v", f)
	}
}

func TestFleetdURLStillWins(t *testing.T) {
	laptopEnv(t)
	a, c := newTailnetFleetd(t, "home", "full"), newTailnetFleetd(t, "elsewhere", "full")
	ts := newSwitchingTailscaled(t, map[string][]fakePeer{home: {{name: "build-1", ip: "100.64.0.3"}}}, home)
	if err := hosts.SaveFleet(hosts.Fleet{Tailnet: home, URL: a.srv.URL, Host: "build-1"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEETD_URL", c.srv.URL)
	captureStdout(t, func() error { return run("tasks", []string{"--json"}) })
	if c.count("/v1/tasks") != 1 || len(a.paths) != 0 || ts.asked.Load() != 0 {
		t.Fatalf("c %v a %v, tailscaled asked %d", c.paths, a.paths, ts.asked.Load())
	}
}

// Without Tailscale up, the one fleetd connect saved, as before.
func TestNoTailscaleUsesTheSavedServer(t *testing.T) {
	dir := laptopEnv(t)
	a := newTailnetFleetd(t, "home", "full")
	if err := os.MkdirAll(filepath.Join(dir, "cfg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cfg", "server"), []byte(a.srv.URL+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() error { return run("tasks", []string{"--json"}) })
	if a.count("/v1/tasks") != 1 {
		t.Fatalf("a %v", a.paths)
	}
}

func TestConnectSavesUnderTheCurrentTailnet(t *testing.T) {
	laptopEnv(t)
	b := newTailnetFleetd(t, "office", "guest")
	newSwitchingTailscaled(t, map[string][]fakePeer{office: {{name: "runner-1", ip: "127.0.0.1"}}}, office)
	captureStdout(t, func() error { return run("connect", []string{b.srv.URL}) })
	if f, ok := hosts.FleetOn(office); !ok || f.URL != b.srv.URL || f.Host != "runner-1" {
		t.Fatalf("saved %+v", hosts.LoadFleets())
	}
}

func TestFleetsListsEachTailnetsFleetAndForgets(t *testing.T) {
	laptopEnv(t)
	newSwitchingTailscaled(t, map[string][]fakePeer{home: {{name: "build-1", ip: "100.64.0.3", curAddr: "192.168.1.20:41641", relay: "fra"}}}, home)
	for _, f := range []hosts.Fleet{{Tailnet: home, URL: "http://100.64.0.3:7878", Host: "build-1"},
		{Tailnet: office, URL: "http://100.64.1.3:7878", Host: "runner-1"}} {
		if err := hosts.SaveFleet(f); err != nil {
			t.Fatal(err)
		}
	}
	out := captureStdout(t, func() error { return run("fleets", nil) })
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[1], "* home.example.com") || !strings.Contains(lines[1], "direct, LAN") ||
		!strings.HasPrefix(lines[2], "  office.example.com") || !strings.Contains(lines[2], "runner-1") {
		t.Fatalf("fleets:\n%s", out)
	}
	captureStdout(t, func() error { return run("fleets", []string{"forget", office}) })
	if _, ok := hosts.FleetOn(office); ok || len(hosts.LoadFleets()) != 1 {
		t.Fatalf("after forget %+v", hosts.LoadFleets())
	}
	if err := run("fleets", []string{"forget", office}); err == nil {
		t.Fatal("forgot it twice")
	}
}

// The TUI's client follows the tailnet: a watch in flight on the old fleet
// starts over on the new one, from nothing, and says where it is.
func TestTheTUIFollowsTheTailnet(t *testing.T) {
	laptopEnv(t)
	old := hosts.FollowEvery
	hosts.FollowEvery = 20 * time.Millisecond
	t.Cleanup(func() { hosts.FollowEvery = old })
	a, b := newTailnetFleetd(t, "home", "full"), newTailnetFleetd(t, "office", "guest")
	ts := newSwitchingTailscaled(t, map[string][]fakePeer{
		home:   {{name: "build-1", ip: "100.64.0.3", curAddr: "192.168.1.20:41641"}},
		office: {{name: "runner-1", ip: "100.64.1.3", relay: "fra"}},
	}, home)
	probes(t, map[string]string{"100.64.0.3": a.srv.URL, "100.64.1.3": b.srv.URL})
	c, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ac := &hosts.API{C: c, F: hosts.NewFollower(&tailnet.Local{Socket: ts.sock}, c, "build-1")}
	ac.F.Poll(ctx)
	go ac.F.Run(ctx)

	s, err := ac.Watch(ctx, 0)
	if err != nil || s.Me.Name != "home" || ac.F.Header() != "home.example.com · build-1 · direct, LAN" || len(s.Fleetd.Warnings) != 0 {
		t.Fatalf("first watch %+v %v, header %q", s, err, ac.F.Header())
	}
	watch := func(since uint64) (*fleetapi.Snapshot, error, time.Duration) {
		start := time.Now()
		s, err := ac.Watch(ctx, since)
		return s, err, time.Since(start)
	}
	type res struct {
		s   *fleetapi.Snapshot
		err error
		d   time.Duration
	}
	const switchWithin = 10 * time.Second // under noneWait and watchTimeout: the switch ends the watch, not they
	inflight := make(chan res, 1)
	go func() { s, err, d := watch(s.Seq); inflight <- res{s, err, d} }()
	time.Sleep(50 * time.Millisecond)
	ts.switchTo(office)
	r := <-inflight
	if r.err != nil || r.s.Me.Name != "office" || r.d > switchWithin {
		t.Fatalf("after the switch %+v %v in %v", r.s, r.err, r.d)
	}
	if h, n := ac.F.Header(), ac.F.TakeNotice(); h != "office.example.com · runner-1 · relay fra" || n != "now on tailnet office.example.com: fleetd runner-1" {
		t.Fatalf("header %q notice %q", h, n)
	}
	if n := ac.F.TakeNotice(); n != "" {
		t.Fatalf("the notice again: %q", n)
	}

	// A tailnet with no fleetd: said at once, then the watch waits for one.
	ts.switchTo("cafe.example.com")
	deadline := time.Now().Add(10 * time.Second)
	for ac.Cur().Tailnet != "cafe.example.com" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if _, err, _ := watch(r.s.Seq); err == nil || !strings.Contains(err.Error(), "cafe.example.com") {
		t.Fatalf("on a tailnet with no fleetd: %v", err)
	}
	go func() { s, err, d := watch(r.s.Seq); inflight <- res{s, err, d} }()
	time.Sleep(50 * time.Millisecond)
	ts.switchTo(home)
	r = <-inflight
	if r.err != nil || r.s.Me.Name != "home" || r.d > switchWithin {
		t.Fatalf("home again %+v %v in %v", r.s, r.err, r.d)
	}
}

// answer stands in for the terminal: confirm answers yes, or asked false off one; it returns the questions.
func answer(t *testing.T, yes, asked bool) *[]string {
	var qs []string
	old := hosts.Confirm
	hosts.Confirm = func(q string) (bool, bool) {
		qs = append(qs, q)
		return yes, asked
	}
	t.Cleanup(func() { hosts.Confirm = old })
	return &qs
}

// A fleetd is taken without asking only on a device of yours or a tagged
// one; on someone else's, a terminal asks once, and otherwise it is refused.
func TestDiscoveryTrustsOnlyYourOrTaggedDevices(t *testing.T) {
	mine, theirs, tagged := newTailnetFleetd(t, "mine", "guest"), newTailnetFleetd(t, "theirs", "full"), newTailnetFleetd(t, "tagged", "guest")
	urls := map[string]string{"100.64.0.3": mine.srv.URL, "100.64.0.4": theirs.srv.URL, "100.64.0.5": tagged.srv.URL}
	other := fakePeer{name: "desk-9", ip: "100.64.0.4", owner: "sam@example.com"}
	for _, c := range []struct {
		name       string
		peers      []fakePeer
		yes, asked bool
		want       string // the host saved, or the error's words
		wantAsked  int
	}{
		{"yours, over someone else's admin one", []fakePeer{{name: "build-1", ip: "100.64.0.3"}, other}, false, false, "build-1", 0},
		{"tagged", []fakePeer{{name: "ci-1", ip: "100.64.0.5", tagged: true}, other}, false, false, "ci-1", 0},
		{"someone else's, off a terminal", []fakePeer{other}, false, false, "fleetd on desk-9 is on a device owned by sam@example.com, not you or the tailnet's admins: to use it, fleetctl connect " + theirs.srv.URL, 1},
		{"someone else's, refused on the terminal", []fakePeer{other}, false, true, "to use it, fleetctl connect", 1},
		{"someone else's, accepted on the terminal", []fakePeer{other}, true, true, "desk-9", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			laptopEnv(t)
			newSwitchingTailscaled(t, map[string][]fakePeer{office: c.peers}, office)
			probes(t, urls)
			qs := answer(t, c.yes, c.asked)
			_, err := newClient()
			if len(*qs) != c.wantAsked {
				t.Fatalf("asked %q", *qs)
			}
			if c.wantAsked > 0 && (*qs)[0] != "fleetd on desk-9 (owned by sam@example.com) knows you as admin. Use it for tailnet office.example.com?" {
				t.Fatalf("asked %q", (*qs)[0])
			}
			f, saved := hosts.FleetOn(office)
			if strings.Contains(c.want, " ") {
				if err == nil || !strings.Contains(err.Error(), c.want) || saved {
					t.Fatalf("err %v, want %q; saved %+v", err, c.want, f)
				}
				return
			}
			if err != nil || f.Host != c.want {
				t.Fatalf("err %v, saved %+v", err, f)
			}
		})
	}
}

// When the saved fleetd stops answering, its host at a new address is taken;
// another host only on the same trust.
func TestRediscoveryDoesNotSwitchToAStrangersFleetd(t *testing.T) {
	for _, c := range []struct {
		name string
		peer fakePeer
		ok   bool
	}{
		{"the same host, another address, someone else's", fakePeer{name: "build-1", ip: "100.64.0.7", owner: "sam@example.com"}, true},
		{"another host of yours", fakePeer{name: "build-2", ip: "100.64.0.7"}, true},
		{"another host, someone else's", fakePeer{name: "desk-9", ip: "100.64.0.7", owner: "sam@example.com"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			laptopEnv(t)
			a := newTailnetFleetd(t, "moved", "full")
			newSwitchingTailscaled(t, map[string][]fakePeer{home: {c.peer}}, home)
			probes(t, map[string]string{"100.64.0.7": a.srv.URL})
			answer(t, false, false)
			if err := hosts.SaveFleet(hosts.Fleet{Tailnet: home, URL: "http://127.0.0.1:1", Host: "build-1", Device: "n-build-1"}); err != nil {
				t.Fatal(err)
			}
			c2, err := newClient()
			if err != nil {
				t.Fatal(err)
			}
			err = c2.Do("GET", "/v1/tasks", nil, nil)
			f, _ := hosts.FleetOn(home)
			if c.ok != (err == nil) || c.ok != (f.URL == a.srv.URL) || c.ok != (a.count("/v1/tasks") == 1) {
				t.Fatalf("err %v, saved %+v, fleetd saw %v", err, f, a.paths)
			}
		})
	}
}

// The TUI never asks: a stranger's fleetd on the new tailnet is no fleetd.
func TestTheTUIDoesNotFollowToAStrangersFleetd(t *testing.T) {
	laptopEnv(t)
	a, b := newTailnetFleetd(t, "home", "full"), newTailnetFleetd(t, "office", "full")
	ts := newSwitchingTailscaled(t, map[string][]fakePeer{
		home:   {{name: "build-1", ip: "100.64.0.3"}},
		office: {{name: "desk-9", ip: "100.64.1.3", owner: "sam@example.com"}},
	}, home)
	probes(t, map[string]string{"100.64.0.3": a.srv.URL, "100.64.1.3": b.srv.URL})
	qs := answer(t, true, true)
	c, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	f := hosts.NewFollower(&tailnet.Local{Socket: ts.sock}, c, "build-1")
	ts.switchTo(office)
	f.Poll(context.Background())
	if h := f.Header(); h != "office.example.com · no fleetd" || len(*qs) != 0 || len(b.paths) != 1 {
		t.Fatalf("header %q, asked %q, office fleetd saw %v", h, *qs, b.paths)
	}
}
