package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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
			if s := strings.ReplaceAll(rec.Body.String(), host, ""); !strings.Contains(s, "does not answer to") || !strings.Contains(s, "names:") || strings.Contains(s, "box-ts.example.ts.net") || strings.Contains(s, "100.64.0.1") || strings.Contains(s, "callback") {
				t.Errorf("%s at %q: want the setting and none of fleetd's names: %s", l, host, s)
			}
			if rec := askNamed(h, host, "x"); rec.Code != 403 {
				t.Errorf("%s at %q with a token: %d", l, host, rec.Code)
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
		t.Errorf("another listener: logged %q", l)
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

// spelled is name as people and programs write it in a URL.
func spelled(name string) (out []string) {
	for _, n := range []string{name, strings.ToUpper(name), strings.ToUpper(name[:1]) + name[1:]} {
		out = append(out, n, n+":7878", n+".", n+".:7878")
	}
	return out
}

// tailscaledStub is a tailscaled that can be away, be starting, hang, and give the machine another name.
type tailscaledStub struct {
	mu    sync.Mutex
	name  string // "" while it starts
	err   error
	takes time.Duration
	asked []time.Time
}

func (s *tailscaledStub) set(name string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.name, s.err = name, err
}

func (s *tailscaledStub) ask(ctx context.Context) (tailnet.Peer, error) {
	s.mu.Lock()
	s.asked = append(s.asked, time.Now())
	name, err, takes := s.name, s.err, s.takes
	s.mu.Unlock()
	select {
	case <-time.After(takes):
	case <-ctx.Done():
		return tailnet.Peer{}, ctx.Err()
	}
	return tailnet.Peer{DNSName: name, IPs: []netip.Addr{netip.MustParseAddr("100.64.0.1")}}, err
}

var errAway = errors.New("connection refused")

func TestTheShortTailscaleNameNeedsNoSetting(t *testing.T) {
	t.Parallel()
	n, _ := namesRig(t, boxA)
	n.given, n.machine = nil, []string{"another-hostname"}
	for _, l := range []string{"api", "relay", "otlp", "tailnet", "files"} {
		h := n.Only(l, served)
		var hosts []string
		for _, name := range []string{"box-ts", "box-ts.example.ts.net", "localhost"} {
			hosts = append(hosts, spelled(name)...)
		}
		for _, host := range append(hosts, "100.64.0.1", "100.64.0.1:7878", "[fd7a::1]", "[fd7a::1]:7878", "[FD7A::1]:7878") {
			if rec := askNamed(h, host, ""); rec.Code != 204 {
				t.Errorf("%s at %q: %d %s", l, host, rec.Code, rec.Body)
			}
		}
	}
}

// fleetd is up before tailscaled: the first request after tailscaled answers is served, whatever was asked just before.
func TestTheTailscaleNameIsServedAsSoonAsTailscaledSaysIt(t *testing.T) {
	t.Parallel()
	for state, away := range map[string]error{"away": errAway, "starting": nil} {
		synctest.Test(t, func(t *testing.T) {
			defer time.Sleep(askGap + askFor + time.Second) // the last question is over
			ts := &tailscaledStub{err: away}
			n, _ := namesRig(t, ts.ask)
			h := n.Only("tailnet", served)
			for host, want := range map[string]int{"100.64.0.1:7878": 204, "box-a": 204, "fleet.example.com": 204, "box-ts:7878": 503, "other.example.com": 503} {
				if rec := askNamed(h, host, ""); rec.Code != want {
					t.Errorf("%s, %q: %d %s", state, host, rec.Code, rec.Body)
				}
			}
			if s := strings.Join(n.Says(t.Context()), "\n"); !strings.Contains(s, "tailscaled does not say now") {
				t.Errorf("%s: %s", state, s)
			}
			askNamed(h, "box-ts:7878", "") // a question has just failed
			ts.set("box-ts.example.ts.net", nil)
			if rec := askNamed(h, "box-ts:7878", ""); rec.Code != 204 {
				t.Errorf("%s, then up: %d %s", state, rec.Code, rec.Body)
			}
			ts.set("", away)
			for range 5 {
				time.Sleep(time.Minute)
				at := time.Now()
				if rec := askNamed(h, "box-ts", ""); rec.Code != 204 || time.Since(at) > 0 {
					t.Errorf("%s again: %d after %s", state, rec.Code, time.Since(at))
				}
				synctest.Wait()
			}
		})
	}
}

// A question that began before tailscaled was up does not answer for a request that came after.
func TestARequestIsNotAnsweredByAnOlderQuestion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		defer time.Sleep(askGap + askFor + time.Second) // the last question is over
		ts := &tailscaledStub{err: errAway, takes: 500 * time.Millisecond}
		n, _ := namesRig(t, ts.ask)
		h := n.Only("tailnet", served)
		var wg sync.WaitGroup
		wg.Go(func() { askNamed(h, "box-ts", "") })
		time.Sleep(100 * time.Millisecond)
		ts.set("box-ts.example.ts.net", nil)
		if rec := askNamed(h, "box-ts", ""); rec.Code != 204 {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
		wg.Wait()
	})
}

// The chat API's own check of the name has the same: a v6 address that tailscaled has only just said.
func TestATailnetAddressIsKnownAsSoonAsTailscaledSaysIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		defer time.Sleep(askGap + askFor + time.Second) // the last question is over
		up := false
		h := newHost("100.64.0.1:7878", func(ctx context.Context) (tailnet.Peer, error) {
			if !up {
				return tailnet.Peer{}, errAway
			}
			return boxA(ctx)
		})
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = "[fd7a::1]:7878"
		if h.named(r) {
			t.Error("known before tailscaled said it")
		}
		up = true
		if !h.named(r) {
			t.Error("refused after tailscaled was up")
		}
	})
}

func TestANewTailscaleNameIsTakenWhileFleetdRuns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		defer time.Sleep(askGap + askFor + time.Second) // the last question is over
		ts := &tailscaledStub{name: "box-ts.example.ts.net"}
		n, _ := namesRig(t, ts.ask)
		h := n.Only("tailnet", served)
		if rec := askNamed(h, "box-ts", ""); rec.Code != 204 {
			t.Fatal(rec.Code)
		}
		ts.set("box-new.example.ts.net", nil)
		askNamed(h, "box-new:7878", "") // may be refused, and has tailscaled asked
		time.Sleep(askGap)
		synctest.Wait()
		if rec := askNamed(h, "box-new:7878", ""); rec.Code != 204 {
			t.Errorf("the new name: %d %s", rec.Code, rec.Body)
		}
		if rec := askNamed(h, "box-ts", ""); rec.Code != 403 {
			t.Errorf("the old name: %d", rec.Code)
		}
	})
}

// However many ask by other names, tailscaled is asked once a second at most, and nobody waits long.
func TestOtherNamesDoNotFloodTailscaled(t *testing.T) {
	t.Parallel()
	for state, ts := range map[string]*tailscaledStub{
		"up": {name: "box-ts.example.ts.net"}, "away": {err: errAway}, "hangs": {takes: time.Hour},
	} {
		synctest.Test(t, func(t *testing.T) {
			defer time.Sleep(askGap + askFor + time.Second) // the last question is over
			n, _ := namesRig(t, ts.ask)
			h := n.Only("tailnet", served)
			var wg sync.WaitGroup
			for i := range 1000 {
				wg.Go(func() {
					at := time.Now()
					askNamed(h, fmt.Sprintf("n%d.example.com", i), "")
					if d := time.Since(at); d > 5*time.Second {
						t.Errorf("%s: a request waited %s", state, d)
					}
				})
				time.Sleep(10 * time.Millisecond)
			}
			wg.Wait()
			synctest.Wait()
			if len(ts.asked) < 2 {
				t.Errorf("%s: asked %d times", state, len(ts.asked))
			}
			for i := 1; i < len(ts.asked); i++ {
				if gap := ts.asked[i].Sub(ts.asked[i-1]); gap < time.Second {
					t.Errorf("%s: asked again after %s", state, gap)
				}
			}
		})
	}
}

func TestAProxyInFrontMayKeepTheHostOrNot(t *testing.T) {
	t.Parallel()
	n, _ := namesRig(t, boxA)
	back := httptest.NewServer(n.Only("tailnet", served))
	defer back.Close()
	to, _ := url.Parse(back.URL)
	for name, keep := range map[string]bool{"keeps it": true, "rewrites it": false} {
		front := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(to)
			r.SetXForwarded()
			if keep {
				r.Out.Host = r.In.Host
			}
		}})
		for host, want := range map[string]int{"box-ts": 204, "Box-TS.:443": 204, "other.example.com": map[bool]int{true: 403, false: 204}[keep]} {
			req, _ := http.NewRequest("GET", front.URL+"/healthz", nil)
			req.Host = host
			resp, err := front.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("a proxy that %s, %q: %d", name, host, resp.StatusCode)
			}
		}
		front.Close()
	}
}

func TestAnInstallLineUnderAnotherNameSaysWhy(t *testing.T) {
	t.Parallel()
	up, _ := namesRig(t, boxA)
	away, _ := namesRig(t, (&tailscaledStub{err: errAway}).ask)
	ask := func(n *Names, listener, method, target, host string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, nil)
		r.Host = host
		rec := httptest.NewRecorder()
		n.Only(listener, served).ServeHTTP(rec, r)
		return rec
	}
	for path, script := range map[string]string{"/install.sh": notInstalledSh, "/install.ps1": notInstalledPs1} {
		hosts := []string{"other.example.com", "other.example.com:7878", "a'b", `a"b`, "$(touch x)", "`touch x`", "a\nexit 0", "a\r\n", "%s%d%n%27", "';exit 0;'", "a;b", "\\"}
		for _, host := range hosts {
			rec := ask(up, "tailnet", "GET", path, host)
			if rec.Code != 200 || rec.Body.String() != script || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("%s at %q: %d %v %q", path, host, rec.Code, rec.Header(), rec.Body)
			}
		}
		if rec := ask(away, "tailnet", "GET", path, "other.example.com"); rec.Code != 200 || rec.Body.String() != script {
			t.Errorf("%s while tailscaled is away: %d %q", path, rec.Code, rec.Body)
		}
		if rec := ask(up, "tailnet", "GET", path, "box-ts:7878"); rec.Code != 204 {
			t.Errorf("%s at fleetd's name: %d", path, rec.Code)
		}
		for _, l := range []string{"api", "relay", "otlp", "files"} {
			if rec := ask(up, l, "GET", path, "other.example.com"); rec.Code != 403 {
				t.Errorf("%s on %s: %d", path, l, rec.Code)
			}
		}
		for _, m := range []string{"HEAD", "POST", "PUT", "DELETE", "OPTIONS", "PATCH", "get"} {
			if rec := ask(up, "tailnet", m, path, "other.example.com"); rec.Code != 403 {
				t.Errorf("%s %s: %d", m, path, rec.Code)
			}
		}
		for _, p := range []string{path + "/", "/" + path, path + "?x=1", path + "?", "/." + path, "/x/.." + path, strings.ToUpper(path), "/%69nstall.sh", "/tool", path + "%20", path + "x", "http://other.example.com" + path} {
			if rec := ask(up, "tailnet", "GET", p, "other.example.com"); rec.Code != 403 {
				t.Errorf("GET %s: %d", p, rec.Code)
			}
		}
	}
	for _, sh := range []string{"sh", "bash"} {
		c := exec.Command(sh)
		c.Stdin = strings.NewReader(notInstalledSh)
		var out, said strings.Builder
		c.Stdout, c.Stderr = &out, &said
		var exit *exec.ExitError
		if err := c.Run(); !errors.As(err, &exit) || out.Len() > 0 || said.String() != notInstalledWhy+"\n" {
			t.Errorf("%s: %v, out %q, said %q", sh, err, out.String(), said.String())
		}
	}
	if strings.ContainsAny(notInstalledWhy, "'\u2019\n") || !strings.HasPrefix(notInstalledPs1, "throw '") {
		t.Error("the sentence ends its own quotes")
	}
}

func TestANameCanBeTriedBeforehand(t *testing.T) {
	t.Parallel()
	n, _ := namesRig(t, boxA)
	for as, want := range map[string]bool{"box-ts": true, "BOX-TS.:7878": true, "[fd7a::1]:7878": true, "other.example.com:7878": false} {
		says, ok, err := n.Try(as)
		if err != nil || ok != want || len(says) != 5 {
			t.Errorf("%q: %q %v %v", as, says, ok, err)
		}
		for _, l := range says {
			if strings.HasSuffix(l, ": served") != want || strings.Contains(l, "refused (403)") == want {
				t.Errorf("%q: %q", as, l)
			}
		}
	}
	for _, bad := range []string{"", "a b", "a\r\nX: y"} {
		if _, ok, err := n.Try(bad); ok || err == nil {
			t.Errorf("%q is tried", bad)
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
		if route == "GET /install.sh" || route == "GET /install.ps1" { // TestAnInstallLineUnderAnotherNameSaysWhy
			continue
		}
		if rec := ask(route, "box-b.example.com:7878"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "box-b.example.com") {
			t.Errorf("%s at another name: %d %.80s", route, rec.Code, rec.Body)
		}
	}
}

// The answer to another name says which address to use, with the port of the listener asked, and names none of fleetd's names.
func TestAnotherNameIsToldWhichAddressToUse(t *testing.T) {
	t.Parallel()
	n, _ := namesRig(t, boxA)
	for l, want := range map[string]string{"tailnet": "http://<name>:7878", "relay": "http://<name>:7879", "otlp": "http://<name>:4318"} {
		rec := askNamed(n.Only(l, served), "other.example.com:7878", "")
		var body struct{ Error string }
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != 403 {
			t.Fatalf("%s: %d %s", l, rec.Code, rec.Body)
		}
		if s := body.Error; !strings.Contains(s, "Use this machine's Tailscale name, "+want+".") || !strings.Contains(s, "names:") || strings.Contains(s, "box-ts") || strings.Contains(s, "100.64.0.1") {
			t.Errorf("%s: %s", l, s)
		}
	}
}
