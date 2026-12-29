package fleetctl

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// authFleetd is a fleetd that records every request's Authorization.
type authFleetd struct {
	srv  *httptest.Server
	mu   sync.Mutex
	auth []string // one per request, in order
}

func newAuthFleetd(t *testing.T, name string) *authFleetd {
	f := &authFleetd{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/whoami":
			_, _ = io.WriteString(w, `{"scope":"full","name":"alice@example.com"}`)
		case fleetapi.PathWatch:
			_ = json.NewEncoder(w).Encode(fleetapi.Snapshot{Seq: 7, Me: fleetapi.Me{Name: name}})
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// last is the last request's Authorization.
func (f *authFleetd) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.auth) == 0 {
		return "no request"
	}
	return f.auth[len(f.auth)-1]
}

func (f *authFleetd) sawToken(tok string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.auth, func(a string) bool { return strings.Contains(a, tok) })
}

func (f *authFleetd) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.auth)
}

func writeToken(t *testing.T, tailnet, tok string, mode os.FileMode) {
	t.Helper()
	putFile(t, fileOf(t, tailnet, hosts.TokenFile), tok, mode)
}

// noEnvToken unsets FLEET_OPERATOR_TOKEN until the test ends.
func noEnvToken(t *testing.T) {
	t.Helper()
	t.Setenv(hosts.OperatorTokenEnv, "")
	os.Unsetenv(hosts.OperatorTokenEnv)
}

func decideOn(c *hosts.Conn) error {
	return (&hosts.API{C: c}).Decide(context.Background(), 7, true, "")
}

func TestAnOperatorTokenGoesOnlyToItsOwnFleet(t *testing.T) {
	a, b := newAuthFleetd(t, "fleet-a"), newAuthFleetd(t, "fleet-b")
	twoFleets(t, a.srv.URL, b.srv.URL)
	noEnvToken(t)
	writeToken(t, netA, "op-token-a\n", 0o600)
	ts := newSwitchingTailscaled(t, map[string][]fakePeer{netA: nil, netB: nil}, netA)
	if err := decideOn(&hosts.Conn{Base: a.srv.URL, Tailnet: netA}); err != nil || a.last() != "Bearer op-token-a" {
		t.Fatalf("A's own: %v %q", err, a.last())
	}
	ts.switchTo(netB)
	if err := decideOn(&hosts.Conn{Base: b.srv.URL, Tailnet: netB}); err != nil || b.last() != "" {
		t.Fatalf("B has none: %v %q", err, b.last())
	}
	if err := decideCmd("approve", []string{"9"}); err != nil || b.sawToken("op-token-a") {
		t.Fatalf("the CLI on B: %v", err)
	}
}

func TestAFollowedSwitchNeverCarriesATokenAcross(t *testing.T) {
	a, b := newAuthFleetd(t, "fleet-a"), newAuthFleetd(t, "fleet-b")
	dir := twoFleets(t, a.srv.URL, b.srv.URL)
	legacyFiles(t, dir)
	writeServer(t, dir, a.srv.URL)
	t.Setenv(hosts.OperatorTokenEnv, "op-env")
	t.Setenv(hosts.OperatorTokenTailnetEnv, netA)
	ts := newSwitchingTailscaled(t, map[string][]fakePeer{netA: nil, netB: nil}, netA)
	c, err := newClient() // the single token is A's
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ac := &hosts.API{C: c, F: hosts.NewFollower(&tailnet.Local{Socket: ts.sock}, c, "build-a")}
	decide := func(on *authFleetd, want string) {
		t.Helper()
		if err := ac.Decide(ctx, 7, true, ""); err != nil || on.last() != want {
			t.Errorf("%v, sent %q, want %q", err, on.last(), want)
		}
	}
	decide(a, "Bearer op-env")
	ts.switchTo(netB)
	ac.F.Poll(ctx)
	decide(b, "")
	os.Unsetenv(hosts.OperatorTokenEnv)
	decide(b, "")
	for _, tok := range []string{"op-env", "op-legacy"} {
		if b.sawToken(tok) {
			t.Fatalf("%s reached B", tok)
		}
	}
	ts.switchTo(netA)
	ac.F.Poll(ctx)
	decide(a, "Bearer op-legacy")
}

func TestATailnetWithNoFleetdGetsNoCall(t *testing.T) {
	a := newAuthFleetd(t, "fleet-a")
	twoFleets(t, a.srv.URL, "http://192.0.2.20:7878")
	noEnvToken(t)
	writeToken(t, netA, "op-token-a\n", 0o600)
	ts := newSwitchingTailscaled(t, map[string][]fakePeer{netA: nil, netC: nil}, netA)
	probes(t, nil)
	c, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ac := &hosts.API{C: c, F: hosts.NewFollower(&tailnet.Local{Socket: ts.sock}, c, "build-a")}
	n := a.requests()
	ts.switchTo(netC)
	ac.F.Poll(ctx)
	if err := ac.Decide(ctx, 5, true, ""); err == nil || !strings.Contains(err.Error(), "no fleetd for this device on tailnet example-c.ts.net") {
		t.Fatalf("err %v", err)
	}
	if a.requests() != n {
		t.Fatal("A was asked from another tailnet")
	}
}

func TestAFleetsOwnTokenMustBePrivate(t *testing.T) {
	a := newAuthFleetd(t, "fleet-a")
	dir := twoFleets(t, a.srv.URL, "http://192.0.2.20:7878")
	legacyFiles(t, dir)
	noEnvToken(t)
	writeToken(t, netA, "op-token-a\n", 0o644)
	err := decideOn(&hosts.Conn{Base: a.srv.URL, Tailnet: netA})
	if err == nil || !strings.Contains(err.Error(), "chmod 600") || !strings.Contains(err.Error(), filepath.Join("fleets", netA, "operator.token")) {
		t.Fatalf("err %v", err)
	}
	if a.requests() != 0 {
		t.Fatalf("sent %q", a.auth)
	}
}

func TestAFleetHostStillUsesItsSingleToken(t *testing.T) {
	a := newAuthFleetd(t, "fleet-a")
	dir := laptopEnv(t)
	t.Setenv("HOME", dir)
	noEnvToken(t)
	putFile(t, filepath.Join(dir, ".karmax", "fleet", "operator.token"), "op-legacy\n", 0o600)
	t.Setenv("FLEETD_URL", a.srv.URL)
	t.Setenv("FLEET_TOKEN", "the-full-token")
	t.Setenv("FLEET_CONFIG", filepath.Join(dir, "fleet.yaml"))
	putFile(t, filepath.Join(dir, "fleet.yaml"), "", 0o600)
	old := hosts.LocalIP
	hosts.LocalIP = func(ip netip.Addr) bool { return ip.IsLoopback() }
	t.Cleanup(func() { hosts.LocalIP = old })
	c, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	if err := decideOn(c); err != nil || a.last() != "Bearer op-legacy" {
		t.Fatalf("a fleet host: %v %q", err, a.last())
	}
	t.Setenv("FLEETD_URL", "http://192.0.2.20:7878")
	if tok, err := (&hosts.Conn{Base: "http://192.0.2.20:7878"}).FleetOperatorToken(); err != nil || tok != "" {
		t.Fatalf("a fleet host pointed at another fleetd: %q %v", tok, err)
	}
	t.Setenv("FLEETD_URL", "")
	t.Setenv("FLEET_CONFIG", filepath.Join(dir, "none.yaml"))
	if err := decideOn(&hosts.Conn{Base: a.srv.URL}); err != nil || a.last() != "" {
		t.Fatalf("no fleet known: %v %q", err, a.last())
	}
}

func TestTwoFleetsOnOneURLSendNoTokenWithoutTailscale(t *testing.T) {
	a := newAuthFleetd(t, "fleet-a")
	dir := twoFleets(t, a.srv.URL, a.srv.URL)
	legacyFiles(t, dir)
	noEnvToken(t)
	writeServer(t, dir, a.srv.URL)
	c, err := newClient()
	if err != nil || c.Tailnet != "" {
		t.Fatalf("%+v %v", c, err)
	}
	if err := decideOn(c); err != nil || a.last() != "" || a.sawToken("op-legacy") {
		t.Fatalf("%v %q", err, a.last())
	}
}
