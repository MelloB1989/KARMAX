package fleetctl

import (
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// profilesTailscaled is a LocalAPI with accounts a1a1 on A and c3c3 on B, B showing a display name; status on POST is code.
func profilesTailscaled(t *testing.T, code int) (posts func() []string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "ts.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	type network struct{ MagicDNSName, DomainName, DisplayName string }
	type profile struct {
		ID, Name       string
		NetworkProfile network
	}
	ps := []profile{{"a1a1", "alice@example.com", network{"tail-a.ts.net", netA, ""}}, {"c3c3", "carol@example.com", network{"tail-b.ts.net", netB, "Example Org"}}}
	var mu sync.Mutex
	cur := 0
	var got []string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		id, isProfile := strings.CutPrefix(r.URL.Path, "/localapi/v0/profiles/")
		switch {
		case !isProfile:
			_ = json.NewEncoder(w).Encode(map[string]any{"BackendState": "Running", "CurrentTailnet": map[string]string{"Name": ps[cur].NetworkProfile.DomainName}})
		case r.Method == http.MethodPost:
			got = append(got, id)
			if code == http.StatusNoContent {
				cur = slices.IndexFunc(ps, func(p profile) bool { return p.ID == id })
			}
			w.WriteHeader(code)
		case id == "current":
			_ = json.NewEncoder(w).Encode(ps[cur])
		default:
			_ = json.NewEncoder(w).Encode(ps)
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Setenv("FLEETCTL_TAILSCALED", sock)
	return func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(got) }
}

// The LocalAPI knows a tailnet by its domain where the command shows a display name, and needs no command.
func TestFleetsUseSwitchesThroughTheLocalAPI(t *testing.T) {
	onA(t)
	posts := profilesTailscaled(t, http.StatusNoContent)
	out := captureStdout(t, func() error { return run("fleets", []string{"use", netB}) })
	fa, _ := hosts.FleetOn(netA)
	fb, _ := hosts.FleetOn(netB)
	if !strings.Contains(out, "now on tailnet example-b.ts.net") || !slices.Equal(posts(), []string{"c3c3"}) || fa.Profile != "a1a1" || fb.Profile != "c3c3" {
		t.Fatalf("out %q, posts %q, accounts %q %q", out, posts(), fa.Profile, fb.Profile)
	}
}

func TestARefusedLocalAPISwitchTriesTheCommand(t *testing.T) {
	_, _, ts := onA(t)
	_, calls := fakeTailscale(t, ts, abTable, "", nil, 1)
	posts := profilesTailscaled(t, http.StatusForbidden)
	wantErr(t, run("fleets", []string{"use", netB}), "tailscale switch failed", "switch c3c3")
	if !slices.Equal(posts(), []string{"c3c3"}) || !slices.Equal(calls(), []string{"switch c3c3"}) {
		t.Fatalf("posts %q, ran %q", posts(), calls())
	}
}

func TestAMachineRunningASavedFleetIsAFleetHost(t *testing.T) {
	old := hosts.LocalIP
	t.Cleanup(func() { hosts.LocalIP = old })
	hosts.LocalIP = func(ip netip.Addr) bool { return ip == netip.MustParseAddr("192.0.2.10") }
	self := tailnet.Peer{DNSName: "laptop.example-a.ts.net", IPs: []netip.Addr{netip.MustParseAddr("100.64.0.9")}}
	for _, c := range []struct {
		url  string
		here bool
	}{
		{"http://192.0.2.10:7878", true}, {"http://192.0.2.20:7878", false}, {"http://100.64.0.9:7878", true},
		{"http://laptop:7878", true}, {"http://laptop.example-a.ts.net:7878", true}, {"http://localhost:7878", true},
		{"http://build-a.example-a.ts.net:7878", false},
	} {
		if got := hosts.URLIsHere(c.url, self, false); got != c.here {
			t.Errorf("%s here: %v", c.url, got)
		}
	}
	_, _, ts := onA(t)
	_, calls := fakeTailscale(t, ts, abTable, "", nil, 0)
	if err := hosts.SaveFleet(hosts.Fleet{Tailnet: netC, URL: "http://192.0.2.10:7878", Host: "laptop"}); err != nil {
		t.Fatal(err)
	}
	wantErr(t, run("fleets", []string{"use", netB}), "this machine is a fleet host (tailnet example-c.ts.net's fleetd")
	c, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	if got := (tuiFleets{hosts.NewFollower(&tailnet.Local{Socket: ts.sock}, c, "build-a")}).List(); got != nil || len(calls()) != 0 {
		t.Fatalf("offered %+v, ran %q", got, calls())
	}
}

func TestAnIgnoredTokenIsSaidOnce(t *testing.T) {
	a := newAuthFleetd(t, "fleet-a")
	twoFleets(t, a.srv.URL, "http://192.0.2.20:7878")
	t.Setenv(hosts.OperatorTokenEnv, "op-env")
	newSwitchingTailscaled(t, map[string][]fakePeer{netA: nil}, netA)
	old := hosts.TokenNote
	t.Cleanup(func() { hosts.TokenNote = old; hosts.TokenNoted.Clear() })
	hosts.TokenNoted.Clear()
	var said []string
	hosts.TokenNote = func(s string) { said = append(said, s) }
	for range 2 {
		if err := decideOn(&hosts.Conn{Base: a.srv.URL, Tailnet: netA}); err != nil {
			t.Fatal(err)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0], hosts.OperatorTokenTailnetEnv) || strings.Contains(said[0], "op-env") {
		t.Fatalf("said %q", said)
	}
}

// A lock taken on another open of the file, as another process takes it, holds back a save.
func TestASaveWaitsForAnotherProcess(t *testing.T) {
	dir := twoFleets(t, "http://192.0.2.10:7878", "http://192.0.2.20:7878")
	f, err := os.OpenFile(filepath.Join(dir, "cfg", "fleets.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := hosts.LockFile(f); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- hosts.EditFleet(netA, func(f *hosts.Fleet) { f.Label = "home" }) }()
	all := hosts.LoadFleets()
	all[1].Label = "office"
	if err := hosts.SaveFleets(all); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("it did not wait")
	default:
	}
	f.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	fa, _ := hosts.FleetOn(netA)
	fb, _ := hosts.FleetOn(netB)
	if fa.Label != "home" || fb.Label != "office" {
		t.Fatalf("labels %q %q: one save lost the other's", fa.Label, fb.Label)
	}
}
