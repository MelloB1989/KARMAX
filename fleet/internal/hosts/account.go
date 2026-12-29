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
	"slices"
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
// is where fleet.yaml has fleetd listen. That is an address of this machine by
// its meaning: one that no interface has now may be anybody's.
func fleetdGuard(base string) func(ctx context.Context, token bool) (place, error) {
	return func(ctx context.Context, token bool) (place, error) {
		ip, err := listenIP(ctx, base)
		if err != nil {
			return place{}, err
		}
		own := LocalIP(ip)
		if !own && token {
			return place{}, &heldBack{StateDenied, fmt.Sprintf("%s has fleetd listen at %s, and no interface of this machine has %s now (is Tailscale down?), so no token is sent there; if fleetd is on another machine, set FLEETD_URL=%s", ConfigPath(), base, ip, base)}
		}
		also, open := yamlOwner(ConfigPath())
		return place{Addr: ip, own: own, also: also,
			fix: fmt.Sprintf("; if fleetd runs as %s, that account has to own %s, and nobody else may be able to write that file or its folder%s; or set FLEETD_URL=%s", accountHere, ConfigPath(), open, base)}, nil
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
// allows nobody more. open says which files and folders others can write, when
// that is all that is in the way, and what to type.
func yamlOwner(p string) (uid int, open string) {
	p, err := filepath.Abs(p)
	if err != nil {
		return 0, ""
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return 0, ""
	}
	uid, loose, ok := soleOwner(p)
	at, more, ok2 := soleOwner(real)
	if !ok || !ok2 || at != uid {
		return 0, ""
	}
	for _, l := range more {
		if !slices.ContainsFunc(loose, func(o loosePath) bool { return os.SameFile(o.fi, l.fi) }) {
			loose = append(loose, l)
		}
	}
	if len(loose) == 0 {
		return uid, ""
	}
	var names, theirs []string
	who := "g-w"
	for _, l := range loose {
		names = append(names, l.path)
		if l.theirs {
			theirs = append(theirs, "'"+strings.ReplaceAll(l.path, "'", `'\''`)+"'")
			if l.all {
				who = "go-w"
			}
		}
	}
	open = " (others can write " + strings.Join(names, " and ")
	if len(theirs) > 0 {
		open += "; type: chmod " + who + " " + strings.Join(theirs, " ")
	}
	return 0, open + ")"
}

// loosePath is a file or folder that others can write. all: everybody, not
// only its group. theirs: it is fleet.yaml's owner's or the caller's own, not
// one that the system shares, as /tmp.
type loosePath struct {
	path        string
	fi          os.FileInfo
	all, theirs bool
}

// soleOwner is the account that owns the file p, when each folder above it is
// that account's too, root's or the caller's; loose are those of them that
// others can write.
func soleOwner(p string) (uid int, loose []loosePath, ok bool) {
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return 0, nil, false
	}
	uid, ok = fileOwner(fi)
	if !ok {
		return 0, nil, false
	}
	look := func(at string, fi os.FileInfo, of int) {
		w := fi.Mode().Perm() & 0o022
		if w == 0 || w == 0o020 && ownGroup(at, fi, uid) {
			return
		}
		loose = append(loose, loosePath{at, fi, w&0o002 != 0, of == uid || of != 0 && of == os.Geteuid()})
	}
	look(p, fi, uid)
	for dir := filepath.Dir(p); ; dir = filepath.Dir(dir) {
		fi, err := os.Stat(dir)
		if err != nil {
			return 0, nil, false
		}
		of, known := fileOwner(fi)
		if !known || of != uid && of != 0 && of != os.Geteuid() {
			return 0, nil, false
		}
		// In a sticky folder further up, as /tmp, nobody can rename another's.
		if dir == filepath.Dir(p) || fi.Mode()&os.ModeSticky == 0 {
			look(dir, fi, of)
		}
		if dir == filepath.Dir(dir) {
			return uid, loose, true
		}
	}
}

// onlyIn: gid is the first group of the account uid, and that account is the
// only one in it, by the texts of /etc/passwd and /etc/group. An account or
// group that they do not list is not known to be alone.
func onlyIn(passwd, group string, uid, gid int) bool {
	u, g := strconv.Itoa(uid), strconv.Itoa(gid)
	names, first := map[string]bool{}, false
	for line := range strings.Lines(passwd) {
		f := strings.Split(strings.TrimSpace(line), ":")
		switch {
		case strings.HasPrefix(line, "+"):
			return false // a directory service has more
		case len(f) < 4:
		case f[2] == u:
			names[f[0]] = true
			first = first || f[3] == g
		case f[3] == g:
			return false
		}
	}
	listed := false
	for line := range strings.Lines(group) {
		f := strings.Split(strings.TrimSpace(line), ":")
		if strings.HasPrefix(line, "+") {
			return false
		}
		if len(f) < 4 || f[2] != g {
			continue
		}
		listed = true
		for _, m := range strings.Split(f[3], ",") {
			if m = strings.TrimSpace(m); m != "" && !names[m] {
				return false
			}
		}
	}
	return first && listed
}
