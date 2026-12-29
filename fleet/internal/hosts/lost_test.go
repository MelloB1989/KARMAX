package hosts

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/identity"
)

func TestAddAsksWhichOfTwoIsMeant(t *testing.T) {
	quiet(t)
	b := emptyBook(t)
	newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "build-1", ip: "100.64.0.1"},
		{id: "n2", name: "build-1", dns: "build-1.other.ts.net", ip: "100.64.0.2", owner: 1}}})
	a, x := newBox(t, desk("", "")), newBox(t, desk("", ""))
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": a, "100.64.0.2:7878": x})
	var out bytes.Buffer
	err := Cmd(soon(t), []string{"add", "build-1"}, &out)
	if err == nil || len(b.List()) != 0 || a.requests()+x.requests() != 0 {
		t.Fatalf("%v, %+v, %d requests", err, b.List(), a.requests()+x.requests())
	}
	for _, want := range []string{"for build-1." + netA + " (100.64.0.1, ada@example.com): " + Program + " hosts add http://build-1." + netA + ":7878",
		"for build-1.other.ts.net (100.64.0.2, grace@example.com): " + Program + " hosts add http://build-1.other.ts.net:7878"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q is not in %q", want, err)
		}
	}
	for _, one := range []string{"http://build-1.other.ts.net:7878", "http://build-1." + netA + ":7878"} {
		if err := Cmd(soon(t), []string{"add", one}, &out); err != nil {
			t.Fatal(err)
		}
	}
	if len(b.List()) != 2 || a.requests() == 0 || x.requests() == 0 {
		t.Fatalf("%+v", b.List())
	}
}

func TestAHostThatTailscaleDoesNotKnowSaysWhatToType(t *testing.T) {
	said := quiet(t)
	const old = "http://build-1.example.com:7878"
	b, id := olderSaved(t, old)
	newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "build-1", ip: "100.64.0.1"}}})
	a, byName := newBox(t, desk("", "")), newBox(t, desk("", ""))
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": a, "build-1.example.com:7878": byName})
	anew := []string{"hosts", "add", "http://build-1." + netA + ":7878"}
	want := Program + " " + strings.Join(anew, " ")
	// The refusal, every command, and the lists.
	if err := askAsOperator(b, id); err == nil || !strings.Contains(err.Error(), want) || byName.requests() != 0 {
		t.Fatalf("%v, %d requests", err, byName.requests())
	}
	c := &Conn{}
	if err := c.TailnetFleet(); err != nil || c.Base != old || len(*said) != 1 || !strings.Contains((*said)[0], want) {
		t.Fatalf("%v, %s, said %q", err, c.Base, *said)
	}
	if st := b.Check(soon(t), id); st.State != StateUp || !strings.Contains(st.Why, want) || byName.saw(tokA) {
		t.Fatalf("%+v, %q", st, byName.tokens())
	}
	var out bytes.Buffer
	if err := Cmd(soon(t), []string{"ls"}, &out); err != nil || !strings.Contains(out.String(), want) {
		t.Fatalf("%v, %s", err, out.String())
	}
	m := b.Watch(soon(t))
	until(t, m, "why", func(l map[string]HostDesk) bool {
		for _, h := range l {
			return h.State == StateUp && strings.Contains(h.Why, want)
		}
		return false
	})
	// What it says to type works, and says what changed. Nothing is removed.
	out.Reset()
	if err := Cmd(soon(t), anew[1:], &out); err != nil || !strings.Contains(out.String(), "is still saved") {
		t.Fatalf("%v, %s", err, out.String())
	}
	if l := b.List(); len(l) != 2 || tokenOf(t, b, id) != tokA {
		t.Fatalf("%+v", l)
	}
	if err := c.TailnetFleet(); err != nil || c.Base != anew[2] {
		t.Fatalf("%v, %s", err, c.Base)
	}
}

func TestARenamedDeviceIsNamed(t *testing.T) {
	quiet(t)
	b := emptyBook(t)
	ts := newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "build-1", ip: "100.64.0.1"}}})
	a := newBox(t, desk("", ""))
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": a})
	st, err := b.Add(soon(t), Host{URL: "build-1"})
	if err != nil {
		t.Fatal(err)
	}
	ts.set(netA, device{id: "n1", name: "forge", ip: "100.64.0.1"})
	time.Sleep(seenFor)
	got := b.Check(soon(t), st.ID)
	if got.State != StateOff || !strings.Contains(got.Why, "hosts add http://forge."+netA+":7878") {
		t.Fatalf("%+v", got)
	}
	again, err := b.Add(soon(t), Host{URL: "http://forge." + netA + ":7878"})
	if err != nil || again.ID != st.ID {
		t.Fatalf("%+v, %v", again, err)
	}
}

func TestATokenLeftInTheOlderFolderIsSaid(t *testing.T) {
	said := quiet(t)
	b, id := olderSaved(t, atA)
	newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "box-a", ip: "100.64.0.1"}}})
	a := newBox(t, nil)
	onTailnetAs(t, map[string]*box{"100.64.0.1:7878": a})
	file, _ := b.StateFile(id, TokenFile)
	put(t, filepath.Join(b.dir, fleetsJSON), `{"fleets":[{"tailnet":"`+netA+`","url":"http://box-c:7878","host":"box-c"}]}`)
	for range 2 {
		if err := askAsOperator(b, id); err != nil || a.saw(tokA) {
			t.Fatalf("%v, %q", err, a.tokens())
		}
	}
	if len(*said) != 1 || !strings.Contains((*said)[0], file) {
		t.Fatalf("said %q, not of %s", *said, file)
	}
}

func TestADeviceWithOnlyIPv6GetsItsToken(t *testing.T) {
	quiet(t)
	b, id := olderSaved(t, "http://build-1:7878")
	newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "build-1", ip: "fd7a:115c:a1e0::1"}}})
	a := newBox(t, nil)
	onTailnetAs(t, map[string]*box{"[fd7a:115c:a1e0::1]:7878": a})
	if err := askAsOperator(b, id); err != nil || !a.saw(tokA) {
		t.Fatalf("%v, %q", err, a.tokens())
	}
}

func TestANameThatCannotBeToldSaysHowToFindIt(t *testing.T) {
	quiet(t)
	b, id := olderSaved(t, "http://desk.example.com:7878")
	newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "box-a", ip: "100.64.0.1"}}})
	if err := askAsOperator(b, id); err == nil || !strings.Contains(err.Error(), "tailscale status") || !strings.Contains(err.Error(), "hosts add http://NAME:7878") {
		t.Fatal(err)
	}
	// Two that call themselves so: asked, not taken.
	newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "box-a-1", host: "box-a", ip: "100.64.0.1"}, {id: "n2", name: "box-a-2", host: "box-a", ip: "100.64.0.2"}}})
	time.Sleep(seenFor)
	st, err := b.Add(soon(t), Host{URL: "box-a"})
	if err == nil || len(b.List()) != 1 || !strings.Contains(err.Error(), "box-a-1."+netA) || !strings.Contains(err.Error(), "box-a-2."+netA) {
		t.Fatalf("%+v, %v", st, err)
	}
}

// FLEETD_URL and a token given together go together. No other address has that.
func TestOnlyTheGivenAddressGetsTheGivenToken(t *testing.T) {
	quiet(t)
	emptyBook(t)
	given, other := newBox(t, nil), newBox(t, nil)
	t.Setenv(OperatorTokenEnv, tokA)
	ask := func(c *Conn) error {
		op, err := c.AsOperator()
		if err != nil {
			return err
		}
		return op.Do("GET", "/v1/x", nil, nil)
	}
	t.Run("given", func(t *testing.T) {
		t.Setenv("FLEETD_URL", given.URL)
		if err := ask(&Conn{Base: given.URL}); err != nil || !given.saw(tokA) {
			t.Fatalf("%v, %q", err, given.tokens())
		}
	})
	t.Run("saved", func(t *testing.T) { // by an older fleetctl, on no known tailnet
		p, _ := ServerFile()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		put(t, p, other.URL)
		c := &Conn{Agent: identity.Value("agent-01", agentKey)}
		if err := c.TailnetFleet(); err != nil || c.Base != other.URL {
			t.Fatalf("%v, %q", err, c.Base)
		}
		if err := ask(c); err == nil || other.requests() != 0 {
			t.Fatalf("%v, %d requests", err, other.requests())
		}
		c.Agent = ""
		t.Setenv("FLEETD_URL", given.URL)
		if err := ask(c); err != nil || other.saw(tokA) {
			t.Fatalf("%v, %q", err, other.tokens())
		}
	})
	t.Run("link", func(t *testing.T) {
		t.Setenv("FLEETD_URL", given.URL)
		c := LinkConn(other.URL)
		if err := ask(c); err != nil || other.saw(tokA) {
			t.Fatalf("%v, %q", err, other.tokens())
		}
		c.Token = tokA
		if err := c.Do("GET", "/v1/x", nil, nil); err == nil || !strings.Contains(err.Error(), "no saved host") || other.saw(tokA) {
			t.Fatalf("%v, %q", err, other.tokens())
		}
	})
	t.Run("redirect", func(t *testing.T) {
		n := other.requests()
		from := newBox(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL+"/v1/x", 307) })
		t.Setenv("FLEETD_URL", from.URL)
		if err := ask(&Conn{Base: from.URL}); err == nil || other.requests() != n || !from.saw(tokA) {
			t.Fatalf("%v, %d requests", err, other.requests()-n)
		}
	})
}
