package fleetctl

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

func init() {
	os.Setenv("FLEETCTL_TAILSCALE_CLI", "off")             // fail closed: no test reaches a real tailscale
	hosts.LocalIP = func(netip.Addr) bool { return false } // the tests' fleetds are on loopback, and stand for others
}

// fakeTailscale puts a tailscale on FLEETCTL_TAILSCALE_CLI: `switch --list`
// prints table (and with --json, json; "" fails as an older CLI does), and
// `switch <id>` exits code, moving ts to moves[id] when it is 0. calls is
// the arguments it ran with.
func fakeTailscale(t *testing.T, ts *switchingTailscaled, table, json string, moves map[string]string, code int) (cli string, calls func() []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake tailscale is a sh script")
	}
	d := t.TempDir()
	cli = filepath.Join(d, "tailscale")
	putFile(t, filepath.Join(d, "list.txt"), table, 0o644)
	putFile(t, filepath.Join(d, "list.json"), json, 0o644)
	putFile(t, filepath.Join(d, "code"), strconv.Itoa(code), 0o644)
	putFile(t, cli, `#!/bin/sh
d='`+d+`'
echo "$*" >> "$d/calls"
case "$*" in
"switch --list --json")
	[ -s "$d/list.json" ] || { echo 'flag provided but not defined: -json' >&2; exit 2; }
	cat "$d/list.json" ;;
"switch --list") cat "$d/list.txt" ;;
"switch "*) exit "$(cat "$d/code")" ;;
esac
`, 0o755)
	calls = func() []string {
		s := strings.TrimSpace(readOr(filepath.Join(d, "calls")))
		if s == "" {
			return nil
		}
		return strings.Split(s, "\n")
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		done := 0
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			all := calls()
			for _, c := range all[done:] {
				if to := moves[strings.TrimPrefix(c, "switch ")]; code == 0 && to != "" {
					ts.switchTo(to)
				}
			}
			done = len(all)
		}
	}()
	t.Cleanup(func() { close(stop); <-stopped })
	t.Setenv("FLEETCTL_TAILSCALE_CLI", cli)
	return cli, calls
}

// profilesTable is what `tailscale switch --list` prints, in its own tabwriter settings.
func profilesTable(rows ...[3]string) string {
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 2, 2, 2, ' ', 0)
	for _, r := range append([][3]string{{"ID", "Tailnet", "Account"}}, rows...) {
		fmt.Fprintln(tw, strings.Join(r[:], "\t"))
	}
	tw.Flush()
	return b.String()
}

var abTable = profilesTable([3]string{"a1a1", netA, "alice@example.com*"}, [3]string{"b2b2", netB, "alice@example.org"})

// onA is laptopEnv with fleetds A (build-a) and B (runner-b) saved, and Tailscale on A.
func onA(t *testing.T) (a, b *tailnetFleetdFake, ts *switchingTailscaled) {
	t.Helper()
	a, b = newTailnetFleetd(t, "home", "full"), newTailnetFleetd(t, "office", "full")
	twoFleets(t, a.srv.URL, b.srv.URL)
	ts = newSwitchingTailscaled(t, map[string][]fakePeer{
		netA: {{name: "build-a", ip: "192.0.2.10"}}, netB: {{name: "runner-b", ip: "192.0.2.20"}}, netC: nil}, netA)
	return a, b, ts
}

func setSwitchWait(t *testing.T, wait, poll time.Duration) {
	w, p := hosts.SwitchWait, hosts.SwitchPoll
	hosts.SwitchWait, hosts.SwitchPoll = wait, poll
	t.Cleanup(func() { hosts.SwitchWait, hosts.SwitchPoll = w, p })
}

func wantErr(t *testing.T, err error, words ...string) {
	t.Helper()
	for _, w := range words {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Fatalf("err %v\nwant %q", err, w)
		}
	}
}

func TestNoTestRunsTheRealTailscale(t *testing.T) {
	if _, err := hosts.TailscaleCLI(); !errors.Is(err, tailnet.ErrNoCLI) {
		t.Fatalf("tests may reach a real tailscale: %v", err)
	}
}

func TestFindFleetByTailnetNameOrHost(t *testing.T) {
	all := []hosts.Fleet{{Tailnet: netA, Host: "build-a", Label: "home"}, {Tailnet: netB, Host: "runner-b", Label: "office"}, {Tailnet: netC, Host: "runner-b"}}
	for _, c := range []struct{ q, want, err string }{
		{"EXAMPLE-A.TS.NET", netA, ""}, {"office", netB, ""}, {"build-a", netA, ""},
		{"runner-b", "", `"runner-b" is several fleets (example-b.ts.net, example-c.ts.net): name its tailnet`},
		{"nowhere", "", `no saved fleet is "nowhere": fleetctl fleets lists them`},
	} {
		f, err := hosts.FindFleet(all, c.q)
		if f.Tailnet != c.want || (err == nil) != (c.err == "") || err != nil && err.Error() != c.err {
			t.Errorf("findFleet(%q) = %+v, %v", c.q, f, err)
		}
	}
}

func TestFleetsUseRefusesOnAFleetHost(t *testing.T) {
	for _, c := range []struct {
		name, want string
		set        func(t *testing.T)
	}{
		{"fleet.yaml", "fleet.yaml at", func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "fleet.yaml")
			putFile(t, p, "", 0o600)
			t.Setenv("FLEET_CONFIG", p)
		}},
		{"FLEETD_URL", "FLEETD_URL is set", func(t *testing.T) { t.Setenv("FLEETD_URL", "http://192.0.2.30:7878") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, ts := onA(t)
			_, calls := fakeTailscale(t, ts, abTable, "", nil, 0)
			c.set(t)
			wantErr(t, run("fleets", []string{"use", netB}), "this machine is a fleet host ("+c.want, "would cut fleetd off")
			if got := calls(); len(got) != 0 {
				t.Fatalf("ran %q", got)
			}
		})
	}
}

func TestFleetsUseNeedsTwoFleets(t *testing.T) {
	laptopEnv(t)
	wantErr(t, run("fleets", []string{"use", netB}), "no fleets saved")
	if err := hosts.SaveFleet(hosts.Fleet{Tailnet: netA, URL: "http://192.0.2.10:7878", Host: "build-a"}); err != nil {
		t.Fatal(err)
	}
	wantErr(t, run("fleets", []string{"use", netB}), "only one fleet is saved (example-a.ts.net): nothing to switch to")
}

func TestMatchProfile(t *testing.T) {
	netE := "example-e.ts.net"
	ps := []tailnet.Profile{{ID: "a1a1", Tailnet: netA, Account: "alice@example.com", Current: true}, {ID: "c3c3", Tailnet: "Example Org", Account: "carol@example.com"},
		{ID: "e5e5", Tailnet: netE, Account: "erin@example.com"}, {ID: "f6f6", Tailnet: netE, Account: "frank@example.com"}}
	for _, c := range []struct {
		name string
		f    hosts.Fleet
		want string
		byID bool
		err  string
	}{
		{"by tailnet, any case", hosts.Fleet{Tailnet: "EXAMPLE-A.ts.net"}, "a1a1", false, ""},
		{"by the account it was last seen on (a display name)", hosts.Fleet{Tailnet: "org.example.com", Profile: "c3c3"}, "c3c3", true, ""},
		{"a remembered account that is gone", hosts.Fleet{Tailnet: netA, Profile: "zzzz"}, "a1a1", false, ""},
		{"two accounts on one tailnet, one remembered", hosts.Fleet{Tailnet: netE, Profile: "f6f6"}, "f6f6", true, ""},
		{"two accounts on one tailnet", hosts.Fleet{Tailnet: netE}, "", false, "several Tailscale accounts here are on tailnet example-e.ts.net (e5e5 erin@example.com, f6f6 frank@example.com): run tailscale switch <ID> with the one you want"},
		{"none", hosts.Fleet{Tailnet: netB}, "", false, "no Tailscale account here shows tailnet example-b.ts.net (it lists a1a1 example-a.ts.net, c3c3 Example Org, e5e5 example-e.ts.net, f6f6 example-e.ts.net)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, byID, err := hosts.MatchProfile(ps, c.f, "tailscale")
			if p.ID != c.want || byID != c.byID || (err == nil) != (c.err == "") || err != nil && !strings.HasPrefix(err.Error(), c.err) {
				t.Fatalf("got %+v %v %v", p, byID, err)
			}
		})
	}
	if _, _, err := hosts.MatchProfile(nil, hosts.Fleet{Tailnet: netB}, "tailscale"); err == nil || !strings.Contains(err.Error(), "(it lists none)") {
		t.Fatal(err)
	}
}

func TestFleetsUseSwitchesTailscaleAndWaitsForWhoami(t *testing.T) {
	_, b, ts := onA(t)
	_, calls := fakeTailscale(t, ts, abTable, "", map[string]string{"b2b2": netB}, 0)
	out := captureStdout(t, func() error { return run("fleets", []string{"use", netB}) })
	if !strings.Contains(out, "now on tailnet example-b.ts.net: fleetd runner-b, as admin") {
		t.Fatalf("out %q", out)
	}
	if got := calls(); !reflect.DeepEqual(got, []string{"switch --list --json", "switch --list", "switch b2b2"}) {
		t.Fatalf("ran %q", got)
	}
	fa, _ := hosts.FleetOn(netA)
	fb, _ := hosts.FleetOn(netB)
	if fb.Profile != "b2b2" || fa.Profile != "a1a1" || b.count("/v1/whoami") == 0 {
		t.Fatalf("profiles %q %q, whoami %d", fa.Profile, fb.Profile, b.count("/v1/whoami"))
	}
	if l, ok := hosts.LastFleet(); !ok || l.Tailnet != netB {
		t.Fatalf("last %+v", l)
	}
}

func TestFleetsUseShowsTheCommandWhenTheSwitchFails(t *testing.T) {
	_, _, ts := onA(t)
	cli, _ := fakeTailscale(t, ts, abTable, "", map[string]string{"b2b2": netB}, 1)
	wantErr(t, run("fleets", []string{"use", netB}), "tailscale switch failed", cli+" switch b2b2")
	if st, err := hosts.CurrentTailnet(false); err != nil || st.Tailnet != netA {
		t.Fatalf("on %+v %v", st, err)
	}
}

func TestFleetsUseWithoutATailscaleCLI(t *testing.T) {
	onA(t)
	wantErr(t, run("fleets", []string{"use", netB}), "pick tailnet example-b.ts.net in the Tailscale app's account menu", "tailscale switch --list")
}

func TestFleetsUseGivesUpAfterTheWait(t *testing.T) {
	setSwitchWait(t, 300*time.Millisecond, 10*time.Millisecond)
	t.Run("Tailscale does not move", func(t *testing.T) {
		_, _, ts := onA(t)
		cli, _ := fakeTailscale(t, ts, abTable, "", nil, 0)
		wantErr(t, run("fleets", []string{"use", netB}), "Tailscale did not move to tailnet example-b.ts.net in 300ms (it is on example-a.ts.net)", cli+" switch b2b2")
	})
	t.Run("its fleetd refuses", func(t *testing.T) {
		_, b, ts := onA(t)
		b.scope = ""
		fakeTailscale(t, ts, abTable, "", map[string]string{"b2b2": netB}, 0)
		wantErr(t, run("fleets", []string{"use", netB}), "on tailnet example-b.ts.net, but its fleetd", "did not answer in 300ms", "403")
		if f, _ := hosts.FleetOn(netB); f.Profile != "" {
			t.Fatalf("remembered %q before its fleetd answered", f.Profile)
		}
	})
}

func TestASwitchThatLandsElsewhereSaysWhere(t *testing.T) {
	_, b, ts := onA(t)
	if err := hosts.SaveFleet(hosts.Fleet{Tailnet: netB, URL: b.srv.URL, Host: "runner-b", Profile: "b2b2"}); err != nil {
		t.Fatal(err)
	}
	fakeTailscale(t, ts, abTable, "", map[string]string{"b2b2": netC}, 0)
	setSwitchWait(t, 10*time.Second, 10*time.Millisecond)
	start := time.Now()
	wantErr(t, run("fleets", []string{"use", netB}), "Tailscale moved to tailnet example-c.ts.net, not example-b.ts.net")
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("waited %v", d)
	}
	if f, _ := hosts.FleetOn(netB); f.Profile != "" {
		t.Fatalf("an account that lands elsewhere is still remembered: %q", f.Profile)
	}
}

func TestFleetsUseWhenAlreadyThere(t *testing.T) {
	_, _, ts := onA(t)
	_, calls := fakeTailscale(t, ts, abTable, "", nil, 0)
	ts.switchTo(netB)
	out := captureStdout(t, func() error { return run("fleets", []string{"use", netB}) })
	if !strings.Contains(out, "already on tailnet example-b.ts.net: fleetd runner-b") || len(calls()) != 0 {
		t.Fatalf("out %q, ran %q", out, calls())
	}
}

func TestFleetsNameLabelsAFleetAndConnectKeepsIt(t *testing.T) {
	_, b, ts := onA(t)
	_, calls := fakeTailscale(t, ts, abTable, "", map[string]string{"b2b2": netB}, 0)
	out := captureStdout(t, func() error { return run("fleets", []string{"name", netB, "office"}) })
	if f, _ := hosts.FleetOn(netB); !strings.Contains(out, "tailnet example-b.ts.net is now called office") || f.Label != "office" {
		t.Fatalf("%q %+v", out, f)
	}
	if err := hosts.SaveFleet(hosts.Fleet{Tailnet: netB, URL: "http://192.0.2.21:7878", Host: "runner-b"}); err != nil {
		t.Fatal(err)
	}
	if f, _ := hosts.FleetOn(netB); f.Label != "office" || f.URL != "http://192.0.2.21:7878" {
		t.Fatalf("after connect %+v", f)
	}
	if out := captureStdout(t, func() error { return run("fleets", nil) }); !strings.Contains(out, "office") {
		t.Fatalf("fleets:\n%s", out)
	}
	if err := hosts.SaveFleet(hosts.Fleet{Tailnet: netB, URL: b.srv.URL, Host: "runner-b"}); err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() error { return run("fleets", []string{"use", "office"}) })
	if got := calls(); len(got) == 0 || got[len(got)-1] != "switch b2b2" {
		t.Fatalf("ran %q", got)
	}
	out = captureStdout(t, func() error { return run("fleets", []string{"name", netB, ""}) })
	if f, _ := hosts.FleetOn(netB); !strings.Contains(out, "tailnet example-b.ts.net has no name now") || f.Label != "" {
		t.Fatalf("%q %+v", out, f)
	}
}
