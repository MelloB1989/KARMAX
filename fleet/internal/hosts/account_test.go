package hosts

import (
	"bytes"
	"context"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// ownIP is an address of this machine that is not a loopback one.
func ownIP(t *testing.T) string {
	t.Helper()
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && !p.Addr().IsLoopback() {
			return p.Addr().String()
		}
	}
	t.Skip("this machine has only loopback addresses")
	return ""
}

// heldBy makes the system name one account for every port.
func heldBy(t *testing.T, uid int) *atomic.Int64 {
	t.Helper()
	var n atomic.Int64
	n.Store(int64(uid))
	owned(t, func(_, _ netip.AddrPort) (int, error) { return int(n.Load()), nil })
	return &n
}

func TestThisMachinesOwnTailnetAddressIsProven(t *testing.T) {
	ip := ownIP(t)
	for _, name := range []string{"laptop", "laptop." + netA, ip} {
		t.Run(name, func(t *testing.T) {
			quiet(t)
			ts := newTailscale(t, netA, map[string][]device{netA: nil})
			ts.ip = ip
			a := boxAt(t, net.JoinHostPort(ip, "0"), desk("", ""))
			_, port, _ := net.SplitHostPort(a.Listener.Addr().String())
			base := "http://" + net.JoinHostPort(name, port)
			b, id := olderSaved(t, base)
			uid := heldBy(t, stranger)
			if err := askAsOperator(b, id); err == nil || !strings.Contains(err.Error(), "hosts add "+base+" --account 54321") || a.requests() != 0 {
				t.Fatalf("%v, %d requests", err, a.requests())
			}
			if st := b.Check(soon(t), id); st.State != StateDenied || a.requests() != 0 {
				t.Fatalf("%+v", st)
			}
			eachCall(t, func(t *testing.T, call func(context.Context, *Conn) error) {
				if err := call(soon(t), &Conn{Base: base, Tailnet: netA, Token: tokA}); err == nil || a.requests() != 0 {
					t.Fatalf("%v, %d requests", err, a.requests())
				}
			})
			uid.Store(int64(os.Geteuid()))
			if err := askAsOperator(b, id); err != nil || !a.saw(tokA) {
				t.Fatalf("%v, %q", err, a.tokens())
			}
		})
	}
}

// A request without a token leaves no connection that one with it could use.
func TestARequestWithoutATokenProvesNothing(t *testing.T) {
	ip := ownIP(t)
	quiet(t)
	newTailscale(t, netA, map[string][]device{netA: nil}).ip = ip
	a := boxAt(t, net.JoinHostPort(ip, "0"), desk("", ""))
	emptyBook(t)
	if err := SaveFleet(Fleet{Tailnet: netA, URL: a.URL, Host: "laptop"}); err != nil {
		t.Fatal(err)
	}
	heldBy(t, stranger)
	if _, err := (&API{C: &Conn{Base: a.URL, Tailnet: netA}}).DeskWatch(soon(t), ""); err != nil {
		t.Fatal(err)
	}
	n := a.requests()
	if _, err := (&API{C: &Conn{Base: a.URL, Tailnet: netA, Token: tokA}}).DeskWatch(soon(t), ""); err == nil || a.requests() != n {
		t.Fatalf("%v, %d requests", err, a.requests()-n)
	}
}

func TestAnAddressThatNoInterfaceHasIsNotUsed(t *testing.T) {
	quiet(t)
	b, id := olderSaved(t, "http://laptop:7878")
	newTailscale(t, netA, map[string][]device{netA: nil})
	x := newBox(t, nil)
	onTailnetAs(t, map[string]*box{"100.64.9.9:7878": x, "laptop:7878": x})
	if err := askAsOperator(b, id); err == nil || !strings.Contains(err.Error(), "hosts add http://127.0.0.1:7878") || x.requests() != 0 {
		t.Fatalf("%v, %d requests", err, x.requests())
	}
}

func TestAPersonNamesTheAccountOnce(t *testing.T) {
	b := emptyBook(t)
	put(t, filepath.Join(os.Getenv("HOME"), fleetdToken), tokA)
	a := newBox(t, desk(tokA, ""))
	uid := heldBy(t, stranger)
	var out bytes.Buffer
	err := Cmd(soon(t), []string{"add", a.URL}, &out)
	if err == nil || !strings.Contains(err.Error(), "hosts add "+a.URL+" --account 54321") || a.requests() != 0 {
		t.Fatalf("%v, %d requests", err, a.requests())
	}
	if err := Cmd(soon(t), []string{"add", a.URL, "--account", "no such account"}, &out); err == nil || len(b.List()) != 0 {
		t.Fatalf("%v", err)
	}
	if err := Cmd(soon(t), []string{"add", a.URL, "--account", "54321"}, &out); err != nil || !a.saw(tokA) {
		t.Fatalf("%v, %q", err, a.tokens())
	}
	id := b.List()[0].ID
	if st := b.Check(soon(t), id); st.State != StateUp || st.Account != stranger {
		t.Fatalf("%+v", st)
	}
	// Added again without it, for its name, the host keeps the account.
	if err := Cmd(soon(t), []string{"add", a.URL, "--name", "mine"}, &out); err != nil || b.List()[0].Account != stranger {
		t.Fatalf("%v, %+v", err, b.List())
	}
	// A third account is still nobody's.
	uid.Store(stranger + 1)
	b.closeWay(id)
	n := a.requests()
	if st := b.Check(soon(t), id); st.State != StateDenied || a.requests() != n {
		t.Fatalf("%+v", st)
	}
	for _, args := range [][]string{{"add", "--ssh", "box-a", "--account", "54321"}, {"add", "box-a", "--account", "54321"}} {
		newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "box-a", ip: "100.64.0.1"}}})
		if err := Cmd(soon(t), args, &out); err == nil || !strings.Contains(err.Error(), "only for a host on this machine") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestAFleetHostsOwnFleetdIsProven(t *testing.T) {
	quiet(t)
	emptyBook(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := filepath.Join(dir, "fleet.yaml")
	put(t, yaml, "")
	t.Setenv("FLEET_CONFIG", yaml)
	put(t, OperatorTokenFile(), tokA)
	a := newBox(t, nil)
	_, port, _ := net.SplitHostPort(addr(a))
	uid := heldBy(t, stranger)
	refused := func(what string) {
		t.Helper()
		n := a.requests()
		for _, c := range []*Conn{{Base: a.URL, Fleetd: true, Token: tokA}, {Base: a.URL, Fleetd: true}} {
			op, err := c.AsOperator()
			if err != nil {
				t.Fatal(err)
			}
			if err := op.Do("GET", "/v1/x", nil, nil); err == nil || a.requests() != n || !strings.Contains(err.Error(), yaml) || !strings.Contains(err.Error(), "FLEETD_URL="+a.URL) {
				t.Fatalf("%s: %v, %d requests", what, err, a.requests()-n)
			}
		}
	}
	refused("another account")
	for _, at := range []string{addr(a), "localhost:" + port, "0.0.0.0:" + port, ":" + port, "[::]:" + port} {
		uid.Store(int64(os.Geteuid()))
		if err := (&Conn{Base: "http://" + at, Fleetd: true, Token: tokA}).Do("GET", "/v1/x", nil, nil); err != nil {
			t.Errorf("%s: %v", at, err)
		}
	}
	// FLEETD_URL set by hand is used as it is.
	uid.Store(stranger)
	if err := (&Conn{Base: a.URL, Token: tokA}).Do("GET", "/v1/x", nil, nil); err != nil {
		t.Fatal(err)
	}
	// The account that owns fleet.yaml passes, if only it can write there.
	yours, by := fileOwner, map[string]int{"fleet.yaml": stranger}
	fileOwner = func(fi fs.FileInfo) (int, bool) {
		if n, ok := by[fi.Name()]; ok {
			return n, true
		}
		return yours(fi)
	}
	t.Cleanup(func() { fileOwner = yours })
	closeProven()
	if err := (&Conn{Base: a.URL, Fleetd: true, Token: tokA}).Do("GET", "/v1/x", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		p    string
		mode os.FileMode
	}{{yaml, 0o664}, {yaml, 0o646}, {dir, 0o775}, {dir, 0o757}, {dir, 0o777 | os.ModeSticky}, {filepath.Dir(dir), 0o777}} {
		old, err := os.Stat(c.p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(c.p, c.mode); err != nil {
			t.Fatal(err)
		}
		refused(c.p + " " + c.mode.String())
		_, why := yamlOwner(yaml)
		who := "g-w"
		if c.mode&0o002 != 0 {
			who = "go-w"
		}
		if !strings.Contains(why, "others can write "+c.p) || !strings.Contains(why, "chmod "+who+" '"+c.p+"'") {
			t.Fatalf("%s: %q", c.p, why)
		}
		if err := os.Chmod(c.p, old.Mode()); err != nil {
			t.Fatal(err)
		}
	}
	by[filepath.Base(dir)] = stranger + 1
	refused("a third account's folder")
	delete(by, filepath.Base(dir))
	by["fleet.yaml"] = stranger + 1
	refused("a third account's file")
}

// A listen address that this machine does not have now may be anybody's.
func TestAListenAddressThatNoInterfaceHasGetsNoToken(t *testing.T) {
	quiet(t)
	emptyBook(t)
	yaml := filepath.Join(t.TempDir(), "fleet.yaml")
	put(t, yaml, "")
	t.Setenv("FLEET_CONFIG", yaml)
	put(t, OperatorTokenFile(), tokA)
	x := newBox(t, nil)
	onTailnetAs(t, map[string]*box{"100.64.9.9:7878": x})
	was := LocalIP
	LocalIP = func(ip netip.Addr) bool { return ip.IsLoopback() }
	t.Cleanup(func() { LocalIP = was })
	const base = "http://100.64.9.9:7878"
	told := func(err error) {
		t.Helper()
		if err == nil || x.requests() != 0 {
			t.Fatalf("%v, %d requests", err, x.requests())
		}
		for _, want := range []string{yaml, "no interface of this machine has 100.64.9.9", "no token is sent", "FLEETD_URL=" + base} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("%q does not say %q", err, want)
			}
		}
	}
	for _, c := range []*Conn{{Base: base, Fleetd: true, Token: tokA}, {Base: base, Fleetd: true, Agent: "agent-01:made-up-key"}} {
		told(c.Do("GET", "/v1/x", nil, nil))
		_, err := (&API{C: c}).DeskWatch(soon(t), "")
		told(err)
	}
	op, err := (&Conn{Base: base, Fleetd: true}).AsOperator()
	if err != nil {
		t.Fatal(err)
	}
	told(op.Do("GET", "/v1/x", nil, nil))
	at, err := fleetdGuard(base)(soon(t), false)
	if err != nil || at.own || at.String() != "100.64.9.9" {
		t.Fatalf("without a token: %+v, %v", at, err)
	}
}

func TestOnlyIn(t *testing.T) {
	const passwd = "root:x:0:0::/root:/bin/sh\nop:x:1000:1000::/home/op:/bin/sh\nada:x:1001:1001::/home/ada:/bin/sh\n"
	for _, c := range []struct {
		what, passwd, group string
		want                bool
	}{
		{"nobody named", passwd, "op:x:1000:\n", true},
		{"the owner named", passwd, "op:x:1000:op\n", true},
		{"another named", passwd, "op:x:1000:op,ada\n", false},
		{"another in a second line", passwd, "op:x:1000:\nteam:x:1000:ada\n", false},
		{"another's first group", passwd + "ben:x:1002:1000::/home/ben:/bin/sh\n", "op:x:1000:\n", false},
		{"not the owner's first group", passwd, "op:x:1000:\n", false},
		{"a group that is not listed", passwd, "ada:x:1001:\n", false},
		{"an owner who is not listed", "root:x:0:0::/root:/bin/sh\n", "op:x:1000:\n", false},
		{"accounts of a directory service", passwd + "+::::::\n", "op:x:1000:\n", false},
		{"groups of a directory service", passwd, "op:x:1000:\n+:::\n", false},
	} {
		uid := 1000
		if strings.HasPrefix(c.what, "not the owner's") {
			uid = 1001
		}
		if got := onlyIn(c.passwd, c.group, uid, 1000); got != c.want {
			t.Errorf("%s: %v", c.what, got)
		}
	}
}
