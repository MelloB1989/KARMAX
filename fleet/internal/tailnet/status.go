package tailnet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Status is what tailscaled says of this device's tailnet: which one it is
// on now, and its peers.
type Status struct {
	Running bool   // logged in and up
	Tailnet string // the tailnet's name, e.g. example.com
	Suffix  string // its MagicDNS suffix, e.g. tail1234.ts.net
	Self    Peer
	Peers   []Peer // sorted by DNSName; empty when asked without peers
}

// Peer is a device on the tailnet, and how traffic to it flows.
type Peer struct {
	ID        string // its StableID (Who)
	HostName  string
	DNSName   string // build-1.tail1234.ts.net, no trailing dot
	OS        string
	IPs       []netip.Addr
	Online    bool
	CurAddr   string // the direct address in use (ip:port), "" when relayed
	Relay     string // the DERP region it relays through
	PeerRelay string
	Login     string   // who owns it, e.g. you@example.com; "" when tagged
	Tags      []string // set by the tailnet's admins; a tagged device is no person's
}

// Trusted: the peer is this device's owner's, or the tailnet's admins'
// (tagged), so a fleetd on it is not someone else's.
func (s *Status) Trusted(p Peer) bool {
	return len(p.Tags) > 0 || (p.Login != "" && strings.EqualFold(p.Login, s.Self.Login))
}

// Name is the peer's short name: its MagicDNS name's first label.
func (p Peer) Name() string {
	if n, _, _ := strings.Cut(p.DNSName, "."); n != "" {
		return n
	}
	return p.HostName
}

// IPv4 is the peer's first IPv4 tailnet address, else its first one.
func (p Peer) IPv4() (netip.Addr, bool) {
	for _, ip := range p.IPs {
		if ip.Is4() {
			return ip, true
		}
	}
	if len(p.IPs) > 0 {
		return p.IPs[0], true
	}
	return netip.Addr{}, false
}

// Has: host (an address or a name) is this peer.
func (p Peer) Has(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		for _, a := range p.IPs {
			if a == ip.Unmap() {
				return true
			}
		}
		return false
	}
	dns := strings.ToLower(p.DNSName)
	return host != "" && (host == dns || host == strings.ToLower(p.Name()) || host == strings.ToLower(p.HostName))
}

// Path is how traffic to the peer flows: "direct, LAN" (its address in use
// is a private one), "direct", "peer relay", "relay <DERP region>", or ""
// before any traffic.
func (p Peer) Path() string {
	if p.CurAddr != "" {
		ap, err := netip.ParseAddrPort(p.CurAddr)
		if err == nil {
			ip := ap.Addr().Unmap()
			if ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLoopback() {
				return "direct, LAN"
			}
		}
		return "direct"
	}
	if p.PeerRelay != "" {
		return "peer relay"
	}
	if p.Relay != "" {
		return "relay " + p.Relay
	}
	return ""
}

// People are the owners of the devices, one for each device; a tagged one has none.
func (s *Status) People() (out []Who) {
	for _, p := range append([]Peer{s.Self}, s.Peers...) {
		if p.Login != "" {
			out = append(out, Who{Login: p.Login, Node: p.DNSName, StableID: p.ID,
				Shared: s.Suffix != "" && !strings.HasSuffix(strings.ToLower(p.DNSName), "."+strings.ToLower(s.Suffix))})
		}
	}
	return out
}

// Find returns the peer that is host, if any.
func (s *Status) Find(host string) (Peer, bool) {
	for _, p := range s.Peers {
		if p.Has(host) {
			return p, true
		}
	}
	return Peer{}, false
}

// Statuser reads this device's tailnet status.
type Statuser interface {
	Status(ctx context.Context, peers bool) (*Status, error)
}

// Status asks tailscaled's LocalAPI; without peers it is a cheap call.
func (l *Local) Status(ctx context.Context, peers bool) (*Status, error) {
	u := "http://" + localAPIHost + "/localapi/v0/status"
	if !peers {
		u += "?peers=false"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := l.do(req)
	if err != nil {
		return nil, fmt.Errorf("tailscaled: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tailscaled status: %s", resp.Status)
	}
	return parseStatus(resp.Body)
}

// CLI reads the status from the tailscale command, where no LocalAPI is
// reachable directly (Windows, or a macOS app with no file to find it by).
type CLI struct{ Path string }

func (c CLI) Status(ctx context.Context, peers bool) (*Status, error) {
	args := []string{"status", "--json"}
	if !peers {
		args = append(args, "--peers=false")
	}
	out, err := exec.CommandContext(ctx, c.Path, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("tailscale status: %w", err)
	}
	return parseStatus(strings.NewReader(string(out)))
}

func parseStatus(r io.Reader) (*Status, error) {
	type peer struct {
		ID, HostName, DNSName, OS string
		TailscaleIPs              []netip.Addr
		Online                    bool
		CurAddr, Relay, PeerRelay string
		UserID                    json.Number
		Tags                      []string
	}
	var raw struct {
		BackendState   string
		Self           *peer
		CurrentTailnet *struct{ Name, MagicDNSSuffix string }
		Peer           map[string]*peer
		User           map[string]struct{ LoginName string }
	}
	if err := json.NewDecoder(r).Decode(&raw); err != nil {
		return nil, fmt.Errorf("tailscaled status: %w", err)
	}
	conv := func(p *peer) Peer {
		return Peer{ID: p.ID, HostName: p.HostName, DNSName: strings.TrimSuffix(p.DNSName, "."), OS: p.OS, IPs: p.TailscaleIPs,
			Online: p.Online, CurAddr: p.CurAddr, Relay: p.Relay, PeerRelay: p.PeerRelay, Tags: p.Tags}
	}
	login := func(p *peer, q *Peer) {
		if len(p.Tags) == 0 && p.UserID != "" {
			q.Login = raw.User[p.UserID.String()].LoginName
		}
	}
	s := &Status{Running: raw.BackendState == "Running"}
	if t := raw.CurrentTailnet; t != nil {
		s.Tailnet, s.Suffix = t.Name, t.MagicDNSSuffix
		if s.Tailnet == "" {
			s.Tailnet = t.MagicDNSSuffix
		}
	}
	if raw.Self != nil {
		s.Self = conv(raw.Self)
		login(raw.Self, &s.Self)
	}
	for _, p := range raw.Peer {
		if p != nil {
			q := conv(p)
			login(p, &q)
			s.Peers = append(s.Peers, q)
		}
	}
	sort.Slice(s.Peers, func(i, j int) bool { return s.Peers[i].DNSName < s.Peers[j].DNSName })
	return s, nil
}

// ErrNoTailscale is a machine where no tailscaled could be found.
var ErrNoTailscale = errors.New("no Tailscale found on this machine")

// Find is this machine's tailscaled: its LocalAPI socket; on macOS the
// app's LocalAPI port and token; else the tailscale command.
func Find() (Statuser, error) {
	for _, s := range []string{"/var/run/tailscale/tailscaled.sock", "/run/tailscale/tailscaled.sock", "/var/run/tailscaled.socket"} {
		if fi, err := os.Stat(s); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return &Local{Socket: s}, nil
		}
	}
	if runtime.GOOS == "darwin" {
		if port, tok, ok := macAppLocalAPI(); ok {
			return &Local{Addr: "127.0.0.1:" + strconv.Itoa(port), Token: tok}, nil
		}
	}
	if p, err := FindCLI(); err == nil {
		return CLI{Path: p}, nil
	}
	return nil, ErrNoTailscale
}

// macAppLocalAPI is the Tailscale app's LocalAPI on macOS: the standalone
// app names its port in /Library/Tailscale, the App Store one leaves a
// sameuserproof-<port>-<token> file in its group container.
func macAppLocalAPI() (int, string, bool) {
	if dest, err := os.Readlink("/Library/Tailscale/ipnport"); err == nil {
		if port, err := strconv.Atoi(dest); err == nil {
			if b, err := os.ReadFile(filepath.Join("/Library/Tailscale", "sameuserproof-"+dest)); err == nil {
				return port, strings.TrimSpace(string(b)), true
			}
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return 0, "", false
	}
	files, _ := filepath.Glob(filepath.Join(home, "Library", "Group Containers", "*io.tailscale.ipn.macos", "sameuserproof-*-*"))
	var newest time.Time
	var port int
	var tok string
	for _, f := range files {
		p, t, ok := strings.Cut(strings.TrimPrefix(filepath.Base(f), "sameuserproof-"), "-")
		n, err := strconv.Atoi(p)
		fi, serr := os.Stat(f)
		if !ok || err != nil || serr != nil || !fi.ModTime().After(newest) {
			continue
		}
		newest, port, tok = fi.ModTime(), n, t
	}
	return port, tok, port != 0
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// dial reaches the LocalAPI: the app's port (the request's host), else the unix socket.
func (l *Local) dial(ctx context.Context, _, address string) (net.Conn, error) {
	if address != localAPIHost+":80" {
		return (&net.Dialer{}).DialContext(ctx, "tcp", address)
	}
	return (&net.Dialer{}).DialContext(ctx, "unix", l.Socket)
}
