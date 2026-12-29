package hosts

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// accountHere stands in a place's fix for the account that holds the port.
const accountHere = "\x00"

var errNotHere = errors.New("--account is only for a host on this machine")

func accountFix(base string) string {
	return fmt.Sprintf("; if that account runs your host, type: %s hosts add %s --account %s", Program, base, accountHere)
}

func accountName(uid int) string {
	if u, err := user.LookupId(strconv.Itoa(uid)); err == nil && u.Username != "" {
		return said(u.Username)
	}
	return strconv.Itoa(uid)
}

// accountOf is the number of the account that a person named, by its name or number.
func accountOf(name string) (int, error) {
	if u, err := user.Lookup(name); err == nil {
		name = u.Uid
	}
	uid, err := strconv.Atoi(name)
	if err != nil || uid < 0 {
		return 0, fmt.Errorf("this machine knows no account %q", said(name))
	}
	return uid, nil
}

// fleetdGuard is guard for fleetctl on a fleet host with nothing saved: base
// is where fleet.yaml has fleetd listen. An address that is not this
// machine's is another host's, and is used as it is.
func fleetdGuard(base string) func(ctx context.Context, token bool) (place, error) {
	return func(ctx context.Context, _ bool) (place, error) {
		ip, err := listenIP(ctx, base)
		if err != nil {
			return place{}, err
		}
		return place{Addr: ip, own: LocalIP(ip), also: yamlOwner(ConfigPath()),
			fix: fmt.Sprintf("; if fleetd runs as %s, that account has to own %s, and nobody else may be able to write that file or its folder; or set FLEETD_URL=%s", accountHere, ConfigPath(), base)}, nil
	}
}

// listenIP is where to reach a server that listens at base.
func listenIP(ctx context.Context, base string) (netip.Addr, error) {
	if ip, ok := loopback(base); ok {
		return ip, nil
	}
	u, err := url.Parse(base)
	if err != nil {
		return netip.Addr{}, err
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if u.Hostname() == "" || err == nil && ip.IsUnspecified() {
		return netip.AddrFrom4([4]byte{127, 0, 0, 1}), nil
	}
	if err == nil {
		return ip.Unmap(), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
	if err != nil {
		return netip.Addr{}, err
	}
	for _, ip := range ips {
		if LocalIP(ip) {
			return ip.Unmap(), nil
		}
	}
	return ips[0].Unmap(), nil
}

// yamlOwner is the account that owns fleet.yaml at p, when nobody else (but
// root, and whoever asks) can put another file in its place; else 0, which
// allows nobody more.
func yamlOwner(p string) int {
	p, err := filepath.Abs(p)
	if err != nil {
		return 0
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return 0
	}
	uid, ok := soleOwner(real)
	if at, ok2 := soleOwner(p); !ok || !ok2 || at != uid {
		return 0
	}
	return uid
}

func soleOwner(p string) (int, bool) {
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o022 != 0 {
		return 0, false
	}
	uid, ok := fileOwner(fi)
	for dir := filepath.Dir(p); ok; dir = filepath.Dir(dir) {
		fi, err := os.Stat(dir)
		if err != nil {
			return 0, false
		}
		of, known := fileOwner(fi)
		if !known || of != uid && of != 0 && of != os.Geteuid() {
			return 0, false
		}
		// In a sticky folder further up, as /tmp, nobody can rename another's.
		if fi.Mode().Perm()&0o022 != 0 && (dir == filepath.Dir(p) || fi.Mode()&os.ModeSticky == 0) {
			return 0, false
		}
		if strings.TrimRight(dir, "/") == "" {
			return uid, true
		}
	}
	return 0, false
}
