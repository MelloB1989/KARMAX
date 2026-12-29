package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// namesConfig is a fleet.yaml with a name in each place that can have one.
const namesConfig = `
home: /home/op
listen: 127.0.0.1:7878
relay_listen: 0.0.0.0:7879
otlp_listen: 0.0.0.0:4318
names: [Fleet.example.com]
tailnet: {listen: "100.64.0.1:7878"}
karmax: {notify: false, asks: {url: "http://127.0.0.1:9091", callback_url: "https://callback.example.com/fleet", login: op@example.com}}
console: {host: box-a, fleetd_url: "http://console-way:7879", token_env: C}
hosts:
  box-a: {exec: [docker], fleetd_url: "http://host.docker.internal:7879", otlp_url: "http://otlp-way:4318"}
  box-b: {exec: [docker], fleetd_url: "http://192.0.2.10:7879"}
orchestrator: {host: box-a, token_env: O}
agents: {agent-03: {host: box-a, token_env: T3}}
`

// namesRig is namesConfig's names on a machine of self's, with what they log.
func namesRig(t *testing.T, self func(context.Context) (tailnet.Peer, error)) (*Names, func() []string) {
	t.Helper()
	cfg, err := config.Parse([]byte(namesConfig))
	if err != nil {
		t.Fatal(err)
	}
	n := NewNames(cfg, self)
	n.machine = []string{"box-a.example.org", "box-a"}
	var mu sync.Mutex
	var logged []string
	n.logf = func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		logged = append(logged, fmt.Sprintf(f, a...))
	}
	return n, func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(logged) }
}

func boxA(context.Context) (tailnet.Peer, error) {
	return tailnet.Peer{DNSName: "box-ts.example.ts.net", IPs: []netip.Addr{netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("fd7a::1")}}, nil
}

// ownNames is h as the tailnet listener serves it.
func ownNames(t *testing.T, h http.Handler) http.Handler {
	n, _ := namesRig(t, boxA)
	return n.Only("tailnet", h)
}

// askNamed is a request to h at that Host, with a token or none.
func askNamed(h http.Handler, host, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "/healthz", nil)
	r.Host = host
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

var served = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

func TestEachListenerTakesFleetdsNames(t *testing.T) {
	t.Parallel()
	n, logged := namesRig(t, boxA)
	listeners := []string{"api", "relay", "otlp", "tailnet", "files"}
	for _, l := range listeners {
		h := n.Only(l, served)
		for _, host := range []string{
			"127.0.0.1:7878", "127.0.0.1:17878", "localhost:7878", "LOCALHOST:17878", "localhost.", "[::1]:17878", "[::1]", // this machine, a forwarded port
			"100.64.0.1:7878", "100.64.0.1", "[fd7a::1]:7878", // the tailnet's addresses
			"box-ts.example.ts.net:7878", "Box-TS.Example.TS.net.:7878", "box-ts.example.ts.net", "box-ts:7878", "BOX-TS", // MagicDNS, tailscale serve
			"box-a:7878", "box-a.example.org", // the hostname
			"172.17.0.1:7879", "192.0.2.10:7879", "192.168.1.10:7877", "0.0.0.0:7879", "10.0.2.2:7878", // a bridge, a LAN, an emulator
			"host.docker.internal:7879", "otlp-way:4318", "console-way:7879", "callback.example.com", // fleet.yaml's URLs
			"fleet.example.com", "FLEET.example.com.:7878", // names:
			"", ":7878", // no name at all
		} {
			if rec := askNamed(h, host, ""); rec.Code != 204 {
				t.Errorf("%s at %q: %d %s", l, host, rec.Code, rec.Body)
			}
		}
	}
	if l := logged(); len(l) > 0 {
		t.Errorf("logged for fleetd's own names: %q", l)
	}
	for _, l := range listeners {
		h := n.Only(l, served)
		for _, host := range []string{"other.example.com", "x.fleet.example.com", "fleet.example.com.other.example.com", "box-ts.other.example.com",
			"box-ts.example.ts.net.other.example.com", "127.0.0.1.other.example.com", "localhost.other.example.com", "com", "a b", "[other.example.com]:7878"} {
			rec := askNamed(h, host, "")
			if rec.Code != 403 {
				t.Errorf("%s at %q: %d", l, host, rec.Code)
			}
			if s := rec.Body.String(); !strings.Contains(s, "box-ts.example.ts.net") || !strings.Contains(s, "names:") {
				t.Errorf("%s at %q does not say what works: %s", l, host, s)
			}
			want := 403
			if l == "api" || l == "relay" || l == "otlp" {
				want = 204 // the token says who calls
			}
			if rec := askNamed(h, host, "x"); rec.Code != want {
				t.Errorf("%s at %q with a token: %d, want %d", l, host, rec.Code, want)
			}
		}
	}
}

func TestAnotherNameIsLoggedOnceAndNotWithoutEnd(t *testing.T) {
	t.Parallel()
	n, logged := namesRig(t, boxA)
	h := n.Only("tailnet", served)
	for range 3 {
		askNamed(h, "other.example.com:7878", "")
	}
	if l := logged(); len(l) != 1 || !strings.Contains(l[0], "tailnet: refused") || !strings.Contains(l[0], "other.example.com") || !strings.Contains(l[0], "100.64.0.1") {
		t.Errorf("logged %q", l)
	}
	askNamed(n.Only("relay", served), "way.example.com", "x")
	if l := logged(); len(l) != 2 || !strings.Contains(l[1], "relay: ") || !strings.Contains(l[1], "way.example.com") {
		t.Errorf("a name served for its token: logged %q", l)
	}
	for i := range 500 {
		askNamed(h, fmt.Sprintf("n%d.example.com", i), "")
	}
	if l := logged(); len(l) != toldMost+2 {
		t.Errorf("%d lines", len(l))
	}
	askNamed(n.Only("api", served), "late.example.com", "")
	if l := logged(); !strings.Contains(l[len(l)-1], "late.example.com") {
		t.Error("one listener's strangers silence another's log")
	}
}

// Until tailscaled answers, the MagicDNS name is not known: every other name works, and that one as soon as it is.
func TestTheMagicDNSNameWaitsForTailscaled(t *testing.T) {
	t.Parallel()
	for name, away := range map[string]func() (tailnet.Peer, error){
		"away":     func() (tailnet.Peer, error) { return tailnet.Peer{}, errors.New("connection refused") },
		"starting": func() (tailnet.Peer, error) { return tailnet.Peer{}, nil },
	} {
		up := false
		n, _ := namesRig(t, func(ctx context.Context) (tailnet.Peer, error) {
			if up {
				return boxA(ctx)
			}
			return away()
		})
		h := n.Only("tailnet", served)
		again := func() { n.host.next = time.Time{} } // its seconds are over
		for host, want := range map[string]int{"100.64.0.1:7878": 204, "[fd7a::1]:7878": 204, "box-a": 204, "fleet.example.com": 204, "box-ts:7878": 503, "other.example.com": 503} {
			if rec := askNamed(h, host, ""); rec.Code != want {
				t.Errorf("%s, %q: %d %s", name, host, rec.Code, rec.Body)
			}
		}
		if s := strings.Join(n.Says(t.Context()), "\n"); !strings.Contains(s, "tailscaled does not say now") {
			t.Errorf("%s: %s", name, s)
		}
		up = true
		again()
		if rec := askNamed(h, "box-ts:7878", ""); rec.Code != 204 {
			t.Errorf("%s, then up: %d", name, rec.Code)
		}
		up = false
		again()
		if rec := askNamed(h, "box-ts:7878", ""); rec.Code != 204 {
			t.Errorf("%s again: the name it had is gone: %d", name, rec.Code)
		}
	}
}

func TestFleetdSaysTheNamesOfEachListener(t *testing.T) {
	t.Parallel()
	n, _ := namesRig(t, boxA)
	says := n.Says(t.Context())
	if len(says) != 5 {
		t.Fatalf("%q", says)
	}
	for i, l := range []string{"api (127.0.0.1:7878)", "relay (0.0.0.0:7879)", "otlp (0.0.0.0:4318)", "tailnet (100.64.0.1:7878)", "files (:7877)"} {
		if !strings.HasPrefix(says[i], l+" answers to: any address, localhost, box-a.example.org, box-a, box-ts.example.ts.net, box-ts, callback.example.com, console-way, fleet.example.com, host.docker.internal, otlp-way") {
			t.Errorf("%q", says[i])
		}
	}
}

// fleetd answers only to its own names, on every route it has and for every caller.
func TestTheTailnetAnswersToFleetdsOwnNamesAlone(t *testing.T) {
	t.Parallel()
	_, api, tn, _, _ := hostSetup(t)
	h := ownNames(t, tn)
	note := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(note, []byte("a note"), 0o600); err != nil {
		t.Fatal(err)
	}
	ask := func(route, host string) *httptest.ResponseRecorder {
		method, path, _ := strings.Cut(route, " ")
		ctx, cancel := context.WithTimeout(context.Background(), time.Second) // some routes wait for news
		defer cancel()
		r := httptest.NewRequest(method, path, strings.NewReader("{}")).WithContext(ctx)
		r.RemoteAddr, r.Host = opIP+":40001", host
		if strings.Contains(path, "/term/") {
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
			r.Header.Set("Sec-WebSocket-Version", "13")
			r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	read := []string{"GET /v1/desk", "GET /v1/desk/file?path=" + note, "GET /v1/files/read?path=~/code/notes.txt"}
	for _, route := range read {
		if rec := ask(route, "100.64.0.1:7878"); rec.Code != http.StatusOK {
			t.Errorf("%s at fleetd's address: %d %s", route, rec.Code, rec.Body)
		}
	}
	routes := append(slices.Clone(read), "GET /healthz", "GET /install.sh", "GET /install.ps1", "GET /install.yaml", "GET /dl/fleetctl-linux-amd64",
		"POST /v1/desk/memory", "GET /tool/app.tgz", "GET /x/some-extension", "GET /nowhere")
	index := routeIndex(t, api)
	if len(index) < 50 {
		t.Fatalf("GET /v1 lists %d routes", len(index))
	}
	for _, rt := range index {
		routes = append(routes, pathValue.ReplaceAllString(rt.Route, "T1"))
	}
	for _, route := range routes {
		if rec := ask(route, "box-b.example.com:7878"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "box-b.example.com") {
			t.Errorf("%s at another name: %d %.80s", route, rec.Code, rec.Body)
		}
	}
}
