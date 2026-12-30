package sockowner

import (
	"encoding/binary"
	"encoding/hex"
	"net/netip"
	"strconv"
	"strings"
)

// tcpOwner finds in a table of /proc/net/tcp or tcp6 the account that holds
// the end at remote of the connection from local.
// A table that lists no socket with an inode at all (WSL1 lists every one
// with 0) says nothing of whose they are: ErrNoOwner. Anywhere else, a
// connection whose end is not listed with an inode (not taken yet, or closed
// already) is ErrNotYet, which is never proof.
func tcpOwner(table string, local, remote netip.AddrPort) (int, error) {
	inodes := false
	for line := range strings.Lines(table) {
		f := strings.Fields(line)
		if len(f) >= 10 && strings.HasSuffix(f[0], ":") && f[9] != "0" { // a row, not the head
			inodes = true
		}
		if len(f) < 10 || f[3] != "01" { // established
			continue
		}
		if a, ok := procAddr(f[1]); !ok || a != remote {
			continue
		}
		if a, ok := procAddr(f[2]); !ok || a != local {
			continue
		}
		if f[9] == "0" { // no inode: not accepted, or closed, and its uid 0 is not root
			continue
		}
		return strconv.Atoi(f[7])
	}
	if !inodes {
		return 0, ErrNoOwner
	}
	return 0, ErrNotYet
}

// procAddr reads an address of those tables: words of 32 bits as the machine has them.
func procAddr(s string) (netip.AddrPort, bool) {
	h, p, _ := strings.Cut(s, ":")
	b, err := hex.DecodeString(h)
	port, perr := strconv.ParseUint(p, 16, 16)
	if err != nil || perr != nil || len(b)%4 != 0 {
		return netip.AddrPort{}, false
	}
	for i := 0; i < len(b); i += 4 {
		binary.NativeEndian.PutUint32(b[i:], binary.BigEndian.Uint32(b[i:]))
	}
	ip, ok := netip.AddrFromSlice(b)
	return netip.AddrPortFrom(ip.Unmap(), uint16(port)), ok
}

// The records of macOS's net.inet.tcp.pcblist_n (xnu, bsd/netinet/in_pcb.h and
// bsd/sys/socketvar.h): each begins with its length and kind, and the socket's
// record follows its connection's.
const (
	xsoSocket = 0x001
	xsoInpcb  = 0x010
)

// pcbOwner is tcpOwner for that list.
func pcbOwner(b []byte, local, remote netip.AddrPort) (int, error) {
	ne := binary.NativeEndian
	if len(b) < 24 {
		return 0, ErrNoOwner
	}
	found := false
	for at := align8(int(ne.Uint32(b))); at >= 24 && at+8 <= len(b); {
		n, kind := int(ne.Uint32(b[at:])), ne.Uint32(b[at+4:])
		if n <= 24 || at+n > len(b) { // the list ends with a head like its first
			break
		}
		r := b[at : at+n]
		switch {
		case kind == xsoInpcb && n >= 80:
			end := func(ip4, ip6, port int) netip.AddrPort {
				ip := netip.AddrFrom16([16]byte(r[ip6 : ip6+16])).Unmap()
				if r[44]&1 != 0 { // INP_IPV4
					ip = netip.AddrFrom4([4]byte(r[ip4 : ip4+4]))
				}
				return netip.AddrPortFrom(ip, binary.BigEndian.Uint16(r[port:]))
			}
			found = end(76, 64, 18) == remote && end(60, 48, 16) == local
		case kind == xsoSocket && found:
			if n < 68 {
				return 0, ErrNoOwner
			}
			return int(ne.Uint32(r[64:])), nil
		}
		at += align8(n)
	}
	return 0, ErrNotYet
}

func align8(n int) int { return (n + 7) &^ 7 }
