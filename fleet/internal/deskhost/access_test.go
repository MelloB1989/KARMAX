//go:build unix

package deskhost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/server"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// Who the owner's rule lets in, and everybody who looks like the owner and is not.
func TestWhoGetsIn(t *testing.T) {
	t.Parallel()
	for name, k := range map[string]struct {
		ts   func(*fakeTailscale)
		from string
		opt  func(*Options)
		in   bool
	}{
		"the owner's laptop":            {in: true},
		"another person of the tailnet": {ts: func(f *fakeTailscale) { w := laptop(); w.Login = grace; f.who[laptopIP] = w }},
		"a tagged device":               {ts: func(f *fakeTailscale) { w := laptop(); w.Login = ""; f.who[laptopIP] = w }},
		"a tagged device, a tagged host": {ts: func(f *fakeTailscale) {
			w := laptop()
			w.Login = ""
			f.who[laptopIP] = w
			f.status.Self.Login, f.status.Self.Tags = "", []string{"tag:server"}
		}},
		"the owner, a tagged host":                  {ts: func(f *fakeTailscale) { f.status.Self.Login, f.status.Self.Tags = "", []string{"tag:server"} }},
		"a tagged host that still has a login":      {ts: func(f *fakeTailscale) { f.status.Self.Tags = []string{"tag:server"} }},
		"a host without a login":                    {ts: func(f *fakeTailscale) { f.status.Self.Login = "" }},
		"shared in from another tailnet":            {ts: func(f *fakeTailscale) { w := laptop(); w.Shared = true; f.who[laptopIP] = w }},
		"a device without an id":                    {ts: func(f *fakeTailscale) { w := laptop(); w.StableID = ""; f.who[laptopIP] = w }},
		"a login that differs in its letters' case": {ts: func(f *fakeTailscale) { w := laptop(); w.Login = "Ada@example.com"; f.who[laptopIP] = w }},
		"a login that begins like the owner's":      {ts: func(f *fakeTailscale) { w := laptop(); w.Login = ada + ".example.net"; f.who[laptopIP] = w }},
		"an address that is not on the tailnet":     {from: "192.0.2.9"},
		"this machine by its own address":           {from: hostIP},
		"the owner's laptop, without the rule":      {opt: func(o *Options) { o.NoOwnerRule = true }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ts := adasTailnet()
			if k.ts != nil {
				k.ts(ts)
			}
			var with []func(*Options)
			if k.opt != nil {
				with = append(with, k.opt)
			}
			r := start(t, ts, with...)
			from := k.from
			if from == "" {
				from = laptopIP
			}
			want := 403
			if k.in {
				want = 200
			}
			for _, path := range []string{"/v1/desk", "/v1/access", "/v1/chat/sessions", "/v1"} {
				if code, b := r.do(from, "GET", path, ""); code != want {
					t.Errorf("GET %s: %d %s, want %d", path, code, b, want)
				}
			}
		})
	}
}

// This machine's own address is refused when tailscaled cannot say who this
// machine is, too: its own login is the owner's, whichever account asks.
func TestThisMachineIsKnownByTheConnection(t *testing.T) {
	t.Parallel()
	r := start(t, adasTailnet())
	for _, p := range []string{"/v1/desk", "/v1/whoami", "/healthz"} { // nothing, where fleetd would say who it is
		if code, b := r.do(hostIP, "GET", p, ""); code != 403 || !strings.Contains(b, "the desk's own machine") {
			t.Fatalf("by its own address, %s: %d %s", p, code, b)
		}
	}
	r.ts.set(func(f *fakeTailscale) { f.err = errors.New("tailscaled is away") })
	if code, b := r.do(hostIP, "GET", "/v1/desk", ""); code != 403 || !strings.Contains(b, "the desk's own machine") {
		t.Errorf("while tailscaled is away: %d %s", code, b)
	}
}

func TestARequestOfAWebPageIsRefused(t *testing.T) {
	t.Parallel()
	r := start(t, adasTailnet())
	for _, head := range [][]string{{"Origin", "https://example.com"}, {"Sec-Fetch-Site", "cross-site"}} {
		if code, b := r.do(laptopIP, "GET", "/v1/desk", "", head...); code != 403 {
			t.Errorf("%v: %d %s", head, code, b)
		}
		if code, b := r.do("", "GET", "/v1/desk", "", append([]string{"Authorization", "Bearer " + r.token}, head...)...); code != 403 {
			t.Errorf("loopback, %v: %d %s", head, code, b)
		}
	}
}

// A page that gives this machine's address a name of its own is same-origin
// to the browser, so only the name tells: it is refused on every route.
func TestADeskHostTakesNoOtherName(t *testing.T) {
	t.Parallel()
	r := start(t, adasTailnet())
	_, b := r.owner("GET", "/v1", "")
	var idx []server.Route
	if err := json.Unmarshal([]byte(b), &idx); err != nil || len(idx) < 30 {
		t.Fatalf("the index: %v %s", err, b)
	}
	routes := []string{"GET /healthz", "GET /nothing"}
	for _, x := range idx {
		routes = append(routes, x.Route)
	}
	for _, x := range routes {
		method, path, _ := strings.Cut(x, " ")
		for _, from := range []string{"", laptopIP} {
			code, got := r.do(from, method, inBraces.ReplaceAllString(path, "x"), "", "Authorization", "Bearer "+r.token, "Host", "rebind.example.com")
			if code != 403 || !strings.Contains(got, "rebind.example.com") {
				t.Errorf("%s from %q: %d %s", x, from, code, got)
			}
		}
	}
	for _, name := range []string{"box-a.example.ts.net:7878", "box-a", "localhost", "127.0.0.1"} {
		if code, got := r.do("", "GET", "/v1/desk", "", "Authorization", "Bearer "+r.token, "Host", name); code != 200 {
			t.Errorf("its own name %s: %d %s", name, code, got)
		}
	}
}

func TestLoopbackTakesTheTokenAlone(t *testing.T) {
	t.Parallel()
	r := start(t, nil)
	for _, k := range []struct {
		auth string
		want int
	}{{"", 401}, {"Bearer x", 401}, {"Bearer ", 401}, {"Bearer " + r.token, 200}} {
		if code, _ := r.do("", "GET", "/v1/desk", "", "Authorization", k.auth); code != k.want {
			t.Errorf("a token of %d letters: %d, want %d", len(k.auth), code, k.want)
		}
	}
	if strings.Contains(r.logged(), r.token) {
		t.Error("the token is in the log")
	}
}

func TestTheInstallersAreNotThere(t *testing.T) {
	t.Parallel()
	r := start(t, adasTailnet())
	for _, p := range []string{"/install.sh", "/install.ps1", "/install.yaml", "/dl/fleetctl-linux-amd64", "/%64l/fleetctl-linux-amd64"} {
		if code, b := r.do(laptopIP, "GET", p, ""); code != 404 || strings.Contains(b, "fleetctl") {
			t.Errorf("%s: %d %s", p, code, b)
		}
	}
}

// A lost laptop is still signed in as the owner: deny goes before the rule,
// and what it asked before does not count.
func TestADeniedDeviceIsOutWhateverElseLetsItIn(t *testing.T) {
	t.Parallel()
	r := start(t, adasTailnet())
	if code, _ := r.do(laptopIP, "GET", "/v1/desk", ""); code != 200 {
		t.Fatalf("before: %d", code)
	}
	r.change(OpDeny, "laptop")
	for _, p := range []string{"/v1/desk", "/v1/chat/sessions", "/v1/whoami", "/v1"} {
		if code, b := r.do(laptopIP, "GET", p, ""); code != 403 {
			t.Errorf("denied, GET %s: %d %s", p, code, b)
		}
	}
	// Signed in as somebody else, it is the same device.
	r.ts.set(func(f *fakeTailscale) { w := laptop(); w.Login = grace; f.who[laptopIP] = w })
	if code, _ := r.do(laptopIP, "GET", "/v1/desk", ""); code != 403 {
		t.Errorf("denied, with another login: %d", code)
	}
	var l fleetapi.AccessList
	if _, b := r.owner("GET", "/v1/access", ""); json.Unmarshal([]byte(b), &l) != nil || len(l.Devices) != 1 || l.Devices[0].Role != RoleDenied || len(l.Knocks) != 0 {
		t.Errorf("the list: %+v", l)
	}
	r.ts.set(func(f *fakeTailscale) { f.who[laptopIP] = laptop() })
	r.change(fleetapi.AccessRevoke, "laptop")
	if code, _ := r.do(laptopIP, "GET", "/v1/desk", ""); code != 200 {
		t.Errorf("forgotten, it is the owner's again: %d", code)
	}
}

// A group of customize.yaml lets a person in; not on a device that is denied.
func TestADeniedDeviceHasNoGroup(t *testing.T) {
	t.Parallel()
	ts := adasTailnet()
	ts.status.Peers = []tailnet.Peer{{ID: "n-laptop", DNSName: "laptop.example.ts.net", Login: ada}}
	r := start(t, ts, func(o *Options) {
		o.NoOwnerRule = true
		custom := "groups:\n  friends:\n    logins: [" + ada + "]\n    access: [chat.view]\n"
		if err := errors.Join(os.MkdirAll(o.Dir, 0o700), os.WriteFile(filepath.Join(o.Dir, "customize.yaml"), []byte(custom), 0o600)); err != nil {
			t.Fatal(err)
		}
	})
	if code, b := r.do(laptopIP, "GET", "/v1/chat/sessions", ""); code != 200 {
		t.Fatalf("by the group: %d %s", code, b)
	}
	r.change(OpDeny, "n-laptop")
	for _, p := range []string{"/v1/chat/sessions", "/v1/whoami"} {
		if code, b := r.do(laptopIP, "GET", p, ""); code != 403 {
			t.Errorf("denied, GET %s: %d %s", p, code, b)
		}
	}
}

func version(t *testing.T, r *rig) string {
	t.Helper()
	var l fleetapi.DeskList
	if _, b := r.owner("GET", "/v1/desk", ""); json.Unmarshal([]byte(b), &l) != nil {
		t.Fatal(b)
	}
	return l.Version
}

// An open request ends when its device is denied, and when this machine is
// signed in as somebody else: a right that is gone is not used on.
func TestWhatIsOpenEndsWithTheRight(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(r *rig){
		"denied": func(r *rig) { r.change(OpDeny, "laptop") },
		"the host's login changed": func(r *rig) {
			r.ts.set(func(f *fakeTailscale) { f.status.Self.Login = grace })
		},
		"the host signed out": func(r *rig) {
			r.ts.set(func(f *fakeTailscale) { f.status.Running = false })
		},
		"the device got a tag": func(r *rig) {
			r.ts.set(func(f *fakeTailscale) { w := laptop(); w.Login = ""; f.who[laptopIP] = w })
		},
		"the device is another person's": func(r *rig) {
			r.ts.set(func(f *fakeTailscale) { w := laptop(); w.Login = grace; f.who[laptopIP] = w })
		},
		"the address is another device's": func(r *rig) {
			r.ts.set(func(f *fakeTailscale) {
				w := laptop()
				w.StableID, w.Shared = "n-other", true
				f.who[laptopIP] = w
			})
		},
		"the device left the tailnet": func(r *rig) {
			r.ts.set(func(f *fakeTailscale) { delete(f.who, laptopIP) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := start(t, adasTailnet(), func(o *Options) { o.follow = 5 * time.Millisecond })
			since := version(t, r)
			type got struct {
				code int
				body string
			}
			done, sent := make(chan got, 1), time.Now()
			go func() {
				resp, err := r.request(context.Background(), laptopIP, "GET", "/v1/desk?wait=25&since="+since, "")
				if err != nil {
					done <- got{0, err.Error()}
					return
				}
				defer resp.Body.Close()
				b, _ := io.ReadAll(resp.Body)
				done <- got{resp.StatusCode, string(b)}
			}()
			until(t, "the device is written down", func() bool { // it was let in: it waits now
				_, b := r.owner("GET", "/v1/access", "")
				return strings.Contains(b, "n-laptop")
			})
			select {
			case g := <-done:
				t.Fatalf("it did not wait: %+v", g)
			default:
			}
			end(r)
			g := <-done
			if g.code == 200 && strings.Contains(g.body, `"sessions"`) || time.Since(sent) > 15*time.Second {
				t.Errorf("after %s: %+v", time.Since(sent), g)
			}
			if code, _ := r.do(laptopIP, "GET", "/v1/desk", ""); code != 403 {
				t.Errorf("the next request: %d", code)
			}
		})
	}
}

// An allowed device is in while its login is the one it was allowed with.
func TestAnAllowedDevice(t *testing.T) {
	t.Parallel()
	ts := adasTailnet()
	hers := tailnet.Who{Login: grace, Name: "Grace", Node: "tablet.example.ts.net", StableID: "n-tablet"}
	ts.who["100.64.0.3"] = hers
	r := start(t, ts)
	code, b := r.do("100.64.0.3", "GET", "/v1/desk", "")
	if code != 403 || !strings.Contains(b, "fleetdesk host allow tablet.example.ts.net") || strings.Contains(b, "fleetctl") {
		t.Fatalf("before: %d %s", code, b)
	}
	r.change(fleetapi.AccessAdmin, "tablet")
	if code, b := r.do("100.64.0.3", "GET", "/v1/desk", ""); code != 200 {
		t.Errorf("allowed: %d %s", code, b)
	}
	r.ts.set(func(f *fakeTailscale) { w := hers; w.Login = "mallory@example.com"; f.who["100.64.0.3"] = w })
	if code, _ := r.do("100.64.0.3", "GET", "/v1/desk", ""); code != 403 {
		t.Errorf("in other hands: %d", code)
	}
}

// Deny finds a device that never called here; a name of two devices is refused.
func TestDenyByName(t *testing.T) {
	t.Parallel()
	ts := adasTailnet()
	ts.status.Peers = []tailnet.Peer{{ID: "n-laptop", DNSName: "laptop.example.ts.net", Login: ada, IPs: []netip.Addr{netip.MustParseAddr(laptopIP)}},
		{ID: "n-1", DNSName: "phone.example.ts.net", Login: ada}, {ID: "n-2", DNSName: "phone.other.ts.net", Login: grace},
		{ID: "n-ci", DNSName: "ci.example.ts.net", Tags: []string{"tag:ci"}}}
	r := start(t, ts)
	r.change(OpDeny, "laptop")
	if code, _ := r.do(laptopIP, "GET", "/v1/desk", ""); code != 403 {
		t.Errorf("denied before it ever called: %d", code)
	}
	for _, k := range []struct{ op, device, says string }{
		{OpDeny, "phone", "is 2 devices"},
		{OpDeny, "nobody", "not on this tailnet"},
		{OpDeny, "", "name a device"},
		{fleetapi.AccessAdmin, "ci", "tag"},
		{fleetapi.AccessLend, "laptop", "no agents"},
	} {
		b, _ := json.Marshal(fleetapi.AccessChange{Op: k.op, Device: k.device, Agents: []string{"x"}})
		if code, got := r.owner("POST", "/v1/access", string(b)); code < 400 || code >= 500 || !strings.Contains(got, k.says) {
			t.Errorf("%s %q: %d %s", k.op, k.device, code, got)
		}
	}
}

// While tailscaled is away, the owner's rule holds for a little and no longer.
func TestTheOwnersNameGrowsOld(t *testing.T) {
	t.Parallel()
	moved := 0
	o := &owner{moved: func() { moved++ }}
	s := adasTailnet().status
	at := time.Now()
	o.saw(&s, at)
	if !o.owns(laptop(), at) || !o.owns(laptop(), at.Add(selfKeeps)) {
		t.Error("not the owner's while the answer is fresh")
	}
	if o.owns(laptop(), at.Add(selfKeeps+time.Second)) {
		t.Error("the owner's by an answer that is too old")
	}
	o.saw(nil, at.Add(selfEvery))
	if moved != 1 || !o.owns(laptop(), at.Add(selfEvery)) {
		t.Error("one failed look took the right away")
	}
	o.saw(nil, at.Add(selfKeeps+time.Second))
	if moved != 2 {
		t.Error("nothing open was ended when the answer got too old")
	}
	if (*owner)(nil).owns(tailnet.Who{}, at) || new(owner).owns(tailnet.Who{StableID: "x"}, at) {
		t.Error("nobody owns a machine by an empty name")
	}
}

// A device shared in from another tailnet is refused, and listed as one that
// asked, though its login is the owner's.
func TestASharedDeviceIsNotListedAsTheOwners(t *testing.T) {
	t.Parallel()
	ts := adasTailnet()
	w := laptop()
	w.Shared = true
	ts.who[laptopIP] = w
	r := start(t, ts)
	if code, _ := r.do(laptopIP, "GET", "/v1/desk", ""); code != 403 {
		t.Fatalf("a shared device: %d", code)
	}
	_, b := r.owner("GET", "/v1/access", "")
	var l fleetapi.AccessList
	if err := json.Unmarshal([]byte(b), &l); err != nil || len(l.Devices) != 0 || len(l.Knocks) != 1 || l.Knocks[0].Login != ada+" (shared in)" {
		t.Errorf("%v %s", err, b)
	}
	r.change(OpDeny, "laptop") // by its name still, and under its own login
	if _, b = r.owner("GET", "/v1/access", ""); !strings.Contains(b, `"login":"`+ada+`"`) {
		t.Errorf("denied as %s", b)
	}
}
