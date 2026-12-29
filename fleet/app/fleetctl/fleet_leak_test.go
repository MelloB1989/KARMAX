package fleetctl

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

// `fleets use B`, then a new process: a token in the environment is no fleet's until its tailnet is named.
func TestAnEnvTokenGoesOnlyToTheTailnetItNames(t *testing.T) {
	for _, c := range []struct {
		name, names, on string
		want            string
	}{
		{"tied to none", "", netB, ""},
		{"tied to A, on B", netA, netB, ""},
		{"tied to A, on A", netA, netA, "Bearer op-env"},
		{"tied to A, any case", "EXAMPLE-A.ts.net", netA, "Bearer op-env"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newAuthFleetd(t, "fleet")
			twoFleets(t, f.srv.URL, f.srv.URL)
			t.Setenv(hosts.OperatorTokenEnv, "op-env")
			t.Setenv("FLEET_OPERATOR_TOKEN_TAILNET", c.names)
			newSwitchingTailscaled(t, map[string][]fakePeer{netA: nil, netB: nil}, c.on)
			if err := decideCmd("approve", []string{"3"}); err != nil || f.last() != c.want {
				t.Fatalf("%v, sent %q, want %q", err, f.last(), c.want)
			}
		})
	}
}

// sharedFleetd answers at both fleets' one address, and records what came while Tailscale was not on A.
func sharedFleetd(t *testing.T) (url string, watch func(ts *switchingTailscaled), offA func() []string) {
	var mu sync.Mutex
	var got []string
	var ts *switchingTailscaled
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		if ts != nil && r.URL.Path != "/v1/whoami" {
			ts.mu.Lock()
			if ts.on != netA {
				got = append(got, r.URL.Path+" "+r.Header.Get("Authorization"))
			}
			ts.mu.Unlock()
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"scope":"full","name":"alice@example.com"}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func(s *switchingTailscaled) { mu.Lock(); ts = s; mu.Unlock() }, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

// Both tailnets call their fleetd by one short name: from the switch until
// the follower has landed, nothing of A's may go to that address.
func TestNothingIsSentWhileTailscaleSwitches(t *testing.T) {
	url, watch, offA := sharedFleetd(t)
	ac, _, _ := followingApp(t, url)
	if err := hosts.SaveFleet(hosts.Fleet{Tailnet: netB, URL: url, Host: "runner-b"}); err != nil {
		t.Fatal(err)
	}
	noEnvToken(t)
	writeToken(t, netA, "op-token-a\n", 0o600)
	ts := newSwitchingTailscaled(t, map[string][]fakePeer{netA: nil, netB: nil}, netA)
	watch(ts)
	ac.F.TS = &tailnet.Local{Socket: ts.sock}
	fakeTailscale(t, ts, abTable, "", map[string]string{"b2b2": netB}, 0)
	setSwitchWait(t, 1500*time.Millisecond, 10*time.Millisecond)
	bound := ac.OnFleet()
	before := tuiFleets{ac.F}.Changed()
	done := make(chan error, 1)
	go func() { done <- tuiFleets{ac.F}.Switch(context.Background(), netB) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		ts.mu.Lock()
		on := ts.on
		ts.mu.Unlock()
		if on == netB {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Tailscale never moved")
		}
	}
	for _, c := range fleetCalls {
		if err := c.call(context.Background(), bound); !errors.Is(err, tui.ErrFleetChanged) {
			t.Errorf("%s, bound to A: %v", c.name, err)
		}
		if err := c.call(context.Background(), ac); err == nil {
			t.Errorf("%s was sent mid-switch", c.name)
		}
	}
	if err := ac.Decide(context.Background(), 7, true, ""); err == nil {
		t.Error("a decision was sent mid-switch")
	}
	select {
	case <-before:
	default:
		t.Error("the old fleet's generation goes on")
	}
	if got := offA(); len(got) != 0 {
		t.Errorf("B got %q", got)
	}
	<-done
}

// A switch that fails puts the TUI back on the fleet it was on.
func TestAFailedSwitchComesBackToItsFleet(t *testing.T) {
	a, _, ts := onA(t)
	fakeTailscale(t, ts, abTable, "", nil, 1)
	c, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	f := hosts.NewFollower(&tailnet.Local{Socket: ts.sock}, c, "build-a")
	wantErr(t, tuiFleets{f}.Switch(context.Background(), netB), "tailscale switch failed")
	if got := f.Client(); got.Base != a.srv.URL || got.Tailnet != netA {
		t.Fatalf("on %+v", got)
	}
}

// A CLI started while tailscaled does not say where it is falls back to the last fleet, with no token.
func TestTheLastFleetFallbackCarriesNoToken(t *testing.T) {
	a := newAuthFleetd(t, "fleet-a")
	twoFleets(t, a.srv.URL, "http://192.0.2.20:7878")
	writeToken(t, netA, "op-token-a\n", 0o600)
	hosts.SaveLast(netA)
	for _, env := range []string{"", "op-env"} {
		noEnvToken(t)
		if env != "" {
			t.Setenv(hosts.OperatorTokenEnv, env)
			t.Setenv("FLEET_OPERATOR_TOKEN_TAILNET", netA)
		}
		if err := decideCmd("approve", []string{"3"}); err != nil || a.last() != "" {
			t.Fatalf("env %q: %v, sent %q", env, err, a.last())
		}
	}
}

// A client on A while tailscaled is already on B decides nothing: its address may be B's.
func TestADecisionNeedsTailscaleOnItsFleet(t *testing.T) {
	a := newAuthFleetd(t, "fleet-a")
	twoFleets(t, a.srv.URL, "http://192.0.2.20:7878")
	noEnvToken(t)
	writeToken(t, netA, "op-token-a\n", 0o600)
	newSwitchingTailscaled(t, map[string][]fakePeer{netA: nil, netB: nil}, netB)
	if err := decideOn(&hosts.Conn{Base: a.srv.URL, Tailnet: netA}); err == nil || a.requests() != 0 {
		t.Fatalf("err %v, sent %q", err, a.auth)
	}
}

func TestADecisionInFlightEndsWithItsFleet(t *testing.T) {
	urlA, began := stuckFleetd(t)
	ac, b, toB := followingApp(t, urlA)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := make(chan error, 1)
	go func() { res <- ac.Decide(ctx, 7, true, "") }()
	select {
	case <-began:
	case err := <-res:
		t.Fatalf("it never reached A: %v", err)
	}
	toB()
	if err := <-res; !errors.Is(err, tui.ErrFleetChanged) {
		t.Fatalf("err %v", err)
	}
	if got := b.all(); len(got) != 0 {
		t.Fatalf("B got %q", got)
	}
}

// Off a fleet host the single token is nobody's: not FLEETD_URL's, and set aside once its fleet has it.
func TestTheSingleTokenIsAFleetHostsOnly(t *testing.T) {
	b := newAuthFleetd(t, "fleet-b")
	dir := twoFleets(t, "http://192.0.2.10:7878", b.srv.URL)
	legacyFiles(t, dir)
	noEnvToken(t)
	t.Setenv("FLEETD_URL", b.srv.URL)
	if err := decideCmd("approve", []string{"3"}); err != nil || b.last() != "" {
		t.Fatalf("before the migration: %v, sent %q", err, b.last())
	}
	t.Setenv("FLEETD_URL", "")
	writeServer(t, dir, "http://192.0.2.10:7878")
	migrate(t)
	if got := readOr(fileOf(t, netA, hosts.TokenFile)); got != "op-legacy\n" {
		t.Fatalf("A's token %q", got)
	}
	single := hosts.LegacyTokenFile()
	if readOr(single) != "" || readOr(single+".migrated") != "op-legacy\n" {
		t.Fatalf("the single token is still live: %q, aside %q", readOr(single), readOr(single+".migrated"))
	}
	t.Setenv("FLEETD_URL", b.srv.URL)
	if err := decideCmd("approve", []string{"4"}); err != nil || b.sawToken("op-legacy") {
		t.Fatalf("after it: %v, sent %q", err, b.auth)
	}
}

// A fleet.yaml that cannot be looked at counts as one.
func TestAFleetYAMLThatCannotBeReadIsAFleetHosts(t *testing.T) {
	_, _, ts := onA(t)
	_, calls := fakeTailscale(t, ts, abTable, "", map[string]string{"b2b2": netB}, 0)
	p := filepath.Join(t.TempDir(), "file")
	putFile(t, p, "", 0o600)
	t.Setenv("FLEET_CONFIG", filepath.Join(p, "fleet.yaml")) // not a directory
	wantErr(t, run("fleets", []string{"use", netB}), "this machine is a fleet host (")
	if got := calls(); len(got) != 0 {
		t.Fatalf("ran %q", got)
	}
}

// The account in use is the one of the tailnet tailscaled is on, not of the one the TUI last saw.
func TestAStaleTUIDoesNotSaveAnotherTailnetsAccount(t *testing.T) {
	_, _, ts := onA(t)
	if err := hosts.SaveFleet(hosts.Fleet{Tailnet: netC, URL: "http://192.0.2.30:7878", Host: "runner-c"}); err != nil {
		t.Fatal(err)
	}
	c, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	f := hosts.NewFollower(&tailnet.Local{Socket: ts.sock}, c, "build-a")
	ts.switchTo(netC) // the follower has not seen it
	setSwitchWait(t, 200*time.Millisecond, 10*time.Millisecond)
	fakeTailscale(t, ts, profilesTable([3]string{"a1a1", netA, "alice@example.com"}, [3]string{"b2b2", netB, "alice@example.org"},
		[3]string{"c3c3", "Example Org", "carol@example.com*"}), "", nil, 0)
	_ = tuiFleets{f}.Switch(context.Background(), netB)
	fa, _ := hosts.FleetOn(netA)
	fc, _ := hosts.FleetOn(netC)
	if fa.Profile != "" || fc.Profile != "c3c3" {
		t.Fatalf("A's account %q, C's %q", fa.Profile, fc.Profile)
	}
}

func TestAnAccountThatDidNotMoveTailscaleIsForgotten(t *testing.T) {
	_, b, ts := onA(t)
	if err := hosts.SaveFleet(hosts.Fleet{Tailnet: netB, URL: b.srv.URL, Host: "runner-b", Profile: "a1a1"}); err != nil {
		t.Fatal(err)
	}
	setSwitchWait(t, 200*time.Millisecond, 10*time.Millisecond)
	fakeTailscale(t, ts, abTable, "", nil, 0)
	wantErr(t, run("fleets", []string{"use", netB}), "Tailscale did not move")
	if f, _ := hosts.FleetOn(netB); f.Profile != "" {
		t.Fatalf("still remembered: %q", f.Profile)
	}
}

func TestForgettingAFleetTakesItsFiles(t *testing.T) {
	twoFleets(t, "http://192.0.2.10:7878", "http://192.0.2.20:7878")
	writeToken(t, netA, "op-token-a\n", 0o600)
	writeToken(t, netB, "op-token-b\n", 0o600)
	hosts.SaveLast(netA)
	captureStdout(t, func() error { return run("fleets", []string{"forget", netA}) })
	da, _ := hosts.FleetDir(netA)
	if _, err := os.Stat(da); !errors.Is(err, os.ErrNotExist) || readOr(fileOf(t, netB, hosts.TokenFile)) != "op-token-b\n" {
		t.Fatalf("A's files: %v; B's token %q", err, readOr(fileOf(t, netB, hosts.TokenFile)))
	}
}

// A tailnet may be called anything: its files share no path with fleetctl's own.
func TestATailnetNamedAsAMarkerKeepsItsFiles(t *testing.T) {
	twoFleets(t, "http://192.0.2.10:7878", "http://192.0.2.20:7878")
	migrate(t)
	hosts.SaveLast(netA)
	for _, tn := range []string{"legacy", "last"} {
		writeToken(t, tn, "op-"+tn, 0o600)
		if got := readOr(fileOf(t, tn, hosts.TokenFile)); !strings.HasSuffix(got, tn) {
			t.Fatalf("%s's token %q", tn, got)
		}
	}
	if l, ok := hosts.LastFleet(); !ok || l.Tailnet != netA {
		t.Fatalf("last %+v", l)
	}
}
