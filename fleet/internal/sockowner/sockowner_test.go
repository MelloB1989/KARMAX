package sockowner

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"runtime"
	"testing"
)

func TestTheSystemSaysWhoHoldsAConnection(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("not told on " + runtime.GOOS)
	}
	for _, c := range [][2]string{{"127.0.0.1:0", "127.0.0.1"}, {"[::1]:0", "::1"}, {"[::]:0", "127.0.0.1"}} {
		ln, err := net.Listen("tcp", c[0])
		if err != nil {
			t.Logf("%s: %v", c[0], err)
			continue
		}
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		conn, err := net.Dial("tcp", net.JoinHostPort(c[1], port))
		if err != nil {
			t.Fatal(err)
		}
		l, r := Plain(conn.LocalAddr().(*net.TCPAddr).AddrPort()), Plain(conn.RemoteAddr().(*net.TCPAddr).AddrPort())
		if uid, err := Owner(l, r); runtime.GOOS == "linux" && !errors.Is(err, ErrNotYet) {
			t.Errorf("%v: %d, %v before it is accepted", c, uid, err)
		}
		in, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		if uid, err := Owner(l, r); err != nil || uid != os.Geteuid() {
			t.Errorf("%v: %d, %v", c, uid, err)
		}
		_, _, _ = in.Close(), conn.Close(), ln.Close()
	}
}

func TestTheTablesOfConnections(t *testing.T) {
	local, remote := netip.MustParseAddrPort("127.0.0.1:50000"), netip.MustParseAddrPort("127.0.0.1:7878")
	if binary.NativeEndian.Uint16([]byte{1, 0}) == 1 {
		const (
			head = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
			own  = "   0: 0100007F:C350 0100007F:1EC6 01 00000000:00000000 00:00000000 00000000  1000        0 111 1\n"
			lis  = "   1: 0100007F:1EC6 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 112 1\n"
			end  = "   2: 0100007F:1EC6 0100007F:C350 01 00000000:00000000 00:00000000 00000000  1001        0 113 1\n"
			new  = "   2: 0100007F:1EC6 0100007F:C350 01 00000000:00000000 00:00000000 00000000     0        0 0 1\n"
			six  = "   0: 0000000000000000FFFF00000100007F:1EC6 0000000000000000FFFF00000100007F:C350 01 00000000:00000000 00:00000000 00000000  1002        0 114 1\n"
		)
		if uid, err := tcpOwner(head+own+lis+end, local, remote); err != nil || uid != 1001 {
			t.Errorf("%d, %v", uid, err)
		}
		if uid, err := tcpOwner(head+six, local, remote); err != nil || uid != 1002 {
			t.Errorf("tcp6: %d, %v", uid, err)
		}
		for _, s := range []string{head + own + lis, head + lis + new} { // not taken yet, or gone already
			if uid, err := tcpOwner(s, local, remote); !errors.Is(err, ErrNotYet) {
				t.Errorf("%q: %d, %v", s, uid, err)
			}
		}
		for _, s := range []string{"", head, head + new} { // no socket with an inode at all: WSL1
			if uid, err := tcpOwner(s, local, remote); !errors.Is(err, ErrNoOwner) {
				t.Errorf("%q: %d, %v", s, uid, err)
			}
		}
	}
	// macOS's list, made as xnu's headers have it.
	ne := binary.NativeEndian
	rec := func(n int, kind uint32) []byte {
		b := make([]byte, align8(n))
		ne.PutUint32(b, uint32(n))
		ne.PutUint32(b[4:], kind)
		return b
	}
	conn := func(from, to netip.AddrPort, v6 bool, uid uint32) (out []byte) {
		p, s := rec(104, xsoInpcb), rec(92, xsoSocket)
		binary.BigEndian.PutUint16(p[16:], to.Port())
		binary.BigEndian.PutUint16(p[18:], from.Port())
		p[44] = 1
		if v6 {
			p[44] = 2
		}
		f, l := to.Addr().As16(), from.Addr().As16()
		copy(p[48:], f[:])
		copy(p[64:], l[:])
		ne.PutUint32(s[64:], uid)
		return append(append(append(out, p...), s...), rec(208, 0x020)...)
	}
	l6, r6 := netip.MustParseAddrPort("[::1]:50000"), netip.MustParseAddrPort("[::1]:7878")
	list := rec(24, 3)
	list = append(list, conn(local, remote, false, 501)...)
	list = append(list, conn(remote, local, false, 502)...)
	list = append(list, conn(r6, l6, true, 503)...)
	list = append(list, rec(24, 3)...)
	if uid, err := pcbOwner(list, local, remote); err != nil || uid != 502 {
		t.Errorf("macOS: %d, %v", uid, err)
	}
	if uid, err := pcbOwner(list, l6, r6); err != nil || uid != 503 {
		t.Errorf("macOS, IPv6: %d, %v", uid, err)
	}
	for i := range len(list) { // cut anywhere, it names nobody else
		if uid, err := pcbOwner(list[:i], local, remote); err == nil && uid != 502 {
			t.Fatalf("cut at %d: %d", i, uid)
		}
	}
	if _, err := pcbOwner(list, local, r6); !errors.Is(err, ErrNotYet) {
		t.Errorf("macOS, not listed: %v", err)
	}
}
