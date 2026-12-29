package hosts

import (
	"context"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestAHostThatIsNotThereIsSaidInPlainWords(t *testing.T) {
	was := Program
	t.Cleanup(func() { Program = was })
	for _, c := range []struct {
		err  error
		want string
	}{
		{&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, "nothing answers at that address"},
		{&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}, "no way to that machine"},
		{&net.DNSError{Err: "no such host", Name: "pc9"}, "no machine is found under the name pc9"},
		{context.DeadlineExceeded, "did not answer in time"},
		{errors.New("something else"), "something else"},
	} {
		in := &url.Error{Op: "Get", URL: "http://192.0.2.1:7878/v1/desk", Err: c.err}
		if s, why := stateOf(in); s != StateOff || !strings.Contains(why, c.want) {
			t.Errorf("stateOf(%v) = %s, %q", in, s, why)
		}
		a := &away{"http://192.0.2.1:7878", in}
		if !errors.Is(a, c.err) {
			t.Errorf("%v is lost in %v", c.err, a)
		}
		Program = "fleetctl"
		if got, want := a.Error(), "fleetd unreachable at http://192.0.2.1:7878: "+in.Error(); got != want {
			t.Errorf("fleetctl says %q, not %q", got, want)
		}
		Program = "fleetdesk"
		if got := a.Error(); !strings.HasPrefix(got, "192.0.2.1:7878 does not answer: ") || !strings.Contains(got, c.want) || strings.Contains(got, "Get ") {
			t.Errorf("fleetdesk says %q", got)
		}
	}
}

func TestThisMachineIsNotAddedByItsTailnetName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	ts := newTailscale(t, "a.example", map[string][]device{"a.example": nil})
	b, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{"laptop.a.example", "http://laptop:7878", "100.64.9.9:7878"} {
		_, err := b.Add(context.Background(), Host{URL: at})
		if err == nil || !strings.Contains(err.Error(), "is this machine itself") || !strings.HasSuffix(err.Error(), "hosts add 127.0.0.1:7878") {
			t.Errorf("%s: %v", at, err)
		}
	}
	if l := b.List(); len(l) != 0 {
		t.Errorf("saved all the same: %v", l)
	}
	if ts.asked == 0 {
		t.Error("Tailscale was not asked")
	}
}
