package hosts

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Only Tailscale's own name for a device says which one an address means.

// olderSaved is a book with what an older fleetctl kept: hosts without a
// device, and the operator's token of the tailnet.
func olderSaved(t *testing.T, url string) (*Book, string) {
	t.Helper()
	b := emptyBook(t)
	raw, _ := json.Marshal(map[string]any{"fleets": []Fleet{{Tailnet: netA, URL: url, Host: "build-1"}}})
	if err := os.MkdirAll(b.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.dir, fleetsJSON), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	l := b.List()
	if len(l) != 1 {
		t.Fatalf("%+v", l)
	}
	p, err := b.StateFile(l[0].ID, TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	put(t, p, tokA)
	return b, l[0].ID
}

func askAsOperator(b *Book, id string) error {
	c, err := b.Conn(id)
	if err != nil {
		return err
	}
	op, err := c.AsOperator()
	if err != nil {
		return err
	}
	return op.Do("GET", "/v1/x", nil, nil)
}

func TestTheTokenGoesToTheDeviceThatTailscaleNames(t *testing.T) {
	const right, wrong = "100.64.0.1", "100.64.0.2"
	me := device{id: "n1", name: "build-1", ip: right}
	for what, other := range map[string]device{
		"set up again, sorted before": {id: "n2", name: "build-1-1", host: "build-1", ip: wrong},
		"set up again, sorted after":  {id: "n2", name: "zz", host: "build-1", ip: wrong},
		"another person's":            {id: "n2", name: "a-box", host: "build-1", ip: wrong, owner: 1},
		"claims the full name":        {id: "n2", name: "a-box", host: "build-1." + netA, ip: wrong, owner: 1},
		"shared in":                   {id: "n2", name: "build-1", dns: "build-1.a-tail.ts.net", ip: wrong, owner: 1},
		"this machine":                {},
	} {
		for _, at := range []string{"build-1", "BUILD-1", "build-1.", "build-1." + netA, "Build-1." + strings.ToUpper(netA), "build-1." + netA + ".", right} {
			for _, port := range []string{"", ":7878"} {
				t.Run(fmt.Sprintf("%s/%s%s", what, at, port), func(t *testing.T) {
					quiet(t)
					b, id := olderSaved(t, "http://"+at+port)
					devices := []device{me}
					if other.id != "" {
						devices = append(devices, other)
					}
					ts := newTailscale(t, netA, map[string][]device{netA: devices})
					if other.id == "" {
						ts.self = "build-1"
					}
					a, x := newBox(t, nil), newBox(t, nil)
					onTailnetAs(t, map[string]*box{right + ":80": a, right + ":7878": a, wrong + ":80": x, wrong + ":7878": x,
						"100.64.9.9:80": x, "100.64.9.9:7878": x})
					for range 2 { // the first request keeps the device, the next compares it
						if err := askAsOperator(b, id); err != nil || x.requests() != 0 {
							t.Fatalf("%v; the other machine got %d requests, with %q", err, x.requests(), x.tokens())
						}
					}
					if !a.saw(tokA) {
						t.Fatalf("the device got %q", a.tokens())
					}
				})
			}
		}
	}
}

func TestATwinThatComesLaterChangesNothing(t *testing.T) {
	quiet(t)
	b, id := olderSaved(t, "http://build-1:7878")
	me := device{id: "n1", name: "build-1", ip: "100.64.0.1"}
	ts := newTailscale(t, netA, map[string][]device{netA: {me}})
	a := newBox(t, nil)
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": a})
	if err := askAsOperator(b, id); err != nil {
		t.Fatal(err)
	}
	ts.set(netA, me, device{id: "n2", name: "build-1-1", host: "build-1", ip: "100.64.0.2"})
	time.Sleep(seenFor)
	if err := askAsOperator(b, id); err != nil || a.requests() != 2 {
		t.Fatalf("%v, %d requests", err, a.requests())
	}
}

func TestANameThatOnlyTheMachineItselfClaimsGetsNoToken(t *testing.T) {
	for what, d := range map[string]device{
		"its own name": {id: "n2", name: "box-z", host: "build-1", ip: "100.64.0.2"},
		"shared in":    {id: "n2", name: "build-1", dns: "build-1.other.ts.net", ip: "100.64.0.2", owner: 1},
	} {
		t.Run(what, func(t *testing.T) {
			quiet(t)
			b, id := olderSaved(t, "http://build-1:7878")
			newTailscale(t, netA, map[string][]device{netA: {d}})
			x := newBox(t, nil)
			onTailnetAs(t, map[string]*box{"100.64.0.2:7878": x, "build-1:7878": x})
			if err := askAsOperator(b, id); err == nil || !strings.Contains(err.Error(), "hosts add") || x.requests() != 0 {
				t.Fatalf("%v, %d requests", err, x.requests())
			}
		})
	}
}

func TestAddTakesTheDeviceThatTailscaleNames(t *testing.T) {
	quiet(t)
	b := emptyBook(t)
	newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "build-1", ip: "100.64.0.1"}, {id: "n2", name: "build-1-1", host: "build-1", ip: "100.64.0.2"}}})
	a, x := newBox(t, desk("", "")), newBox(t, desk("", ""))
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": a, "100.64.0.2:7878": x})
	st, err := b.Add(soon(t), Host{URL: "build-1"})
	if err != nil || a.requests() == 0 || x.requests() != 0 {
		t.Fatalf("%+v, %v, the other machine got %d requests", st, err, x.requests())
	}
	if h, _ := b.saved(st.ID); h == nil || h.Device != "n1" {
		t.Fatalf("%+v", h)
	}
}

func TestAStrangerWithTheSavedNameIsNotTaken(t *testing.T) {
	quiet(t)
	emptyBook(t)
	newTailscale(t, netA, map[string][]device{netA: {{id: "n2", name: "build-1", dns: "build-1.other.ts.net", ip: "100.64.0.2", owner: 1}}})
	x := newBox(t, desk("", ""))
	old := ProbeURL
	t.Cleanup(func() { ProbeURL = old })
	ProbeURL = func(ip netip.Addr) string { return x.URL }
	st, err := CurrentTailnet(true)
	if err != nil {
		t.Fatal(err)
	}
	if f, err := DiscoverFleet(st, nil, Fleet{URL: "http://100.64.0.1:7878", Host: "build-1", Device: "n1"}, false); err == nil {
		t.Fatalf("taken: %+v", f)
	}
}
