package lan

import (
	"errors"
	"net"
	"strings"
	"testing"
)

func addrs(t *testing.T, cidrs ...string) func() ([]net.Addr, error) {
	var out []net.Addr
	for _, c := range cidrs {
		ip, n, err := net.ParseCIDR(c)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		out = append(out, n)
	}
	return func() ([]net.Addr, error) { return out, nil }
}

func TestCheckListen(t *testing.T) {
	inside := addrs(t, "127.0.0.1/8", "::1/128", "10.1.2.3/24", "192.168.1.20/24", "172.17.0.1/16",
		"100.64.0.7/32", "fd7a:115c:a1e0::7/128", "fe80::1/64", "169.254.3.4/16")
	public := addrs(t, "127.0.0.1/8", "192.168.1.20/24", "203.0.113.5/24")
	public6 := addrs(t, "192.168.1.20/24", "2001:db8::5/64")
	broken := func() ([]net.Addr, error) { return nil, errors.New("no interfaces") }
	for _, c := range []struct {
		addr   string
		ifaces func() ([]net.Addr, error)
		want   string // "" is allowed
	}{
		{"192.168.1.20:7879", broken, ""},
		{"10.0.0.5:7879", broken, ""},
		{"172.16.4.4:7879", broken, ""},
		{"172.31.255.1:443", broken, ""},
		{":7879", inside, ""},
		{"0.0.0.0:7879", inside, ""},
		{"[::]:7879", inside, ""},
		{":7879", public, "203.0.113.5 is not private"},
		{"0.0.0.0:7879", public, "203.0.113.5 is not private"},
		{"[::]:7879", public6, "2001:db8::5 is not private"},
		{":7879", broken, "no interfaces"},
		{"127.0.0.1:7879", inside, "loopback"},
		{"203.0.113.5:7879", inside, "not a private address"},
		{"192.0.2.10:7879", inside, "not a private address"},
		{"100.64.0.7:7879", inside, "not a private address"},
		{"172.32.0.1:7879", inside, "not a private address"},
		{"[fd00::1]:7879", inside, "IPv6"},
		{"[::1]:7879", inside, "IPv6"},
		{"[::ffff:10.0.0.1]:7879", inside, "IPv6"},
		{"box-a.example.ts.net:7879", inside, "not a name"},
		{"localhost:7879", inside, "not a name"},
		{"10.0.0.5", inside, "not an address and port"},
		{"10.0.0.5:0", inside, "port"},
		{"10.0.0.5:70000", inside, "port"},
		{"10.0.0.5:http", inside, "port"},
		{"10.0.0.5:", inside, "port"},
	} {
		err := CheckListen(c.addr, c.ifaces)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: refused: %v", c.addr, err)
		case c.want != "" && err == nil:
			t.Errorf("%s: allowed", c.addr)
		case c.want != "" && !strings.Contains(err.Error(), c.want):
			t.Errorf("%s: %v, want %q", c.addr, err, c.want)
		}
	}
}
