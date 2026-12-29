package hosts

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"

	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// Tailscaled is this machine's: FLEETCTL_TAILSCALED names its LocalAPI (a
// socket path, or host:port), "off" none; unset, tailnet.Find looks.
func Tailscaled() (tailnet.Statuser, error) {
	switch v := os.Getenv("FLEETCTL_TAILSCALED"); {
	case v == "off":
		return nil, tailnet.ErrNoTailscale
	case v == "":
		return tailnet.Find()
	case strings.Contains(v, "/"):
		return &tailnet.Local{Socket: v}, nil
	default:
		return &tailnet.Local{Addr: v}, nil
	}
}

// CurrentTailnet is the tailnet this machine is on now, with its peers when asked.
func CurrentTailnet(peers bool) (*tailnet.Status, error) {
	ts, err := Tailscaled()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return UpStatus(ctx, ts, peers)
}

func UpStatus(ctx context.Context, ts tailnet.Statuser, peers bool) (*tailnet.Status, error) {
	st, err := ts.Status(ctx, peers)
	if err != nil {
		return nil, err
	}
	if !st.Running || st.Tailnet == "" {
		return nil, errors.New("Tailscale is not up")
	}
	return st, nil
}

// FleetFor is the fleetd for the tailnet st is on: the one saved for it;
// else the one an older fleetctl saved, when it answers here; else one found
// on the tailnet, saved, and said on say.
func FleetFor(st *tailnet.Status, say io.Writer, ask bool) (Fleet, error) {
	if f, ok := FleetOn(st.Tailnet); ok {
		return f, nil
	}
	if f, ok := migrateServer(st); ok {
		return f, nil
	}
	return DiscoverFleet(st, say, Fleet{}, ask)
}

// migrateServer takes the single fleetd an older fleetctl saved as the
// current tailnet's, when it answers here and no tailnet has it yet.
func migrateServer(st *tailnet.Status) (Fleet, bool) {
	u := SavedServer()
	if u == "" {
		return Fleet{}, false
	}
	for _, f := range LoadFleets() {
		if f.URL == u {
			return Fleet{}, false
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := ProbeWhoami(ctx, u); err != nil {
		return Fleet{}, false
	}
	f := FleetAt(st, u)
	if err := SaveFleet(f); err != nil {
		return Fleet{}, false
	}
	return f, true
}

// FleetAt is the fleetd at u, that answered now, as a fleet to save.
func FleetAt(st *tailnet.Status, u string) Fleet {
	f := Fleet{Tailnet: st.Tailnet, URL: u, Host: HostOf(st, u), Reached: time.Now()}
	if p, ok := peerAt(st, u); ok {
		f.Device, f.Trusted = p.ID, st.Trusted(p)
	}
	return f
}

// peerAt is the device that u names, by its tailnet name or address.
func peerAt(st *tailnet.Status, u string) (tailnet.Peer, bool) {
	pu, err := url.Parse(u)
	if err != nil {
		return tailnet.Peer{}, false
	}
	if st.Self.Has(pu.Hostname()) {
		return st.Self, true
	}
	return st.Find(pu.Hostname())
}

// HostOf is the name of the peer u is on, else u's host.
func HostOf(st *tailnet.Status, u string) string {
	pu, err := url.Parse(u)
	if err != nil {
		return u
	}
	if p, ok := st.Find(pu.Hostname()); ok {
		return p.Name()
	}
	return pu.Hostname()
}

// Discovery: how many peers, how long each may take, and where fleetd
// listens on one (tests point it elsewhere).
var (
	probePeers   = 64
	probeTimeout = 1500 * time.Millisecond
	ProbeURL     = func(ip netip.Addr) string { return "http://" + netip.AddrPortFrom(ip, 7878).String() }
)

// Who is GET /v1/whoami: a fleetd that knows this device.
type Who struct{ Scope, Name, Lent string }

// ProbeWhoami asks base who this device is; an error unless it is a fleetd
// that knows it.
func ProbeWhoami(ctx context.Context, base string) (Who, error) {
	var w Who
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/whoami", nil)
	if err != nil {
		return w, err
	}
	hc := &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{}).DialContext, DisableKeepAlives: true}}
	resp, err := hc.Do(req)
	if err != nil {
		return w, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return w, fmt.Errorf("%s: %s", base, resp.Status)
	}
	if err := json.Unmarshal(b, &w); err != nil || w.Scope == "" {
		return w, fmt.Errorf("%s is not fleetd", base)
	}
	return w, nil
}

// found is a fleetd discovery reached that knows this device.
type found struct {
	peer tailnet.Peer
	url  string
	who  Who
}

// discover asks the tailnet's online peers, at once, which run a fleetd that
// knows this device.
func discover(ctx context.Context, st *tailnet.Status) []found {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var (
		mu  sync.Mutex
		out []found
		wg  sync.WaitGroup
	)
	n := 0
	for _, p := range st.Peers {
		ip, ok := p.IPv4()
		if !p.Online || !ok {
			continue
		}
		if n++; n > probePeers {
			break
		}
		wg.Add(1)
		go func(p tailnet.Peer, u string) {
			defer wg.Done()
			if w, err := ProbeWhoami(ctx, u); err == nil {
				mu.Lock()
				out = append(out, found{p, u, w})
				mu.Unlock()
			}
		}(p, ProbeURL(ip))
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].peer.DNSName < out[j].peer.DNSName })
	return out
}

// DiscoverFleet finds the tailnet's fleetd and saves it: of those that know
// this device, one on a peer it trusts (its owner's or a tagged one, or
// prev's host at a new address), and of several, the one where it is an
// admin. A fleetd on someone else's device is asked about when ask is set
// and there is a terminal, else refused.
func DiscoverFleet(st *tailnet.Status, say io.Writer, prev Fleet, ask bool) (Fleet, error) {
	if len(st.Peers) == 0 {
		full, err := CurrentTailnet(true)
		if err != nil {
			return Fleet{}, err
		}
		st = full
	}
	var trusted, other []found
	for _, f := range discover(context.Background(), st) {
		switch {
		case f.url == prev.URL:
		case st.Trusted(f.peer) || prev.Host != "" && f.peer.Name() == prev.Host:
			trusted = append(trusted, f)
		default:
			other = append(other, f)
		}
	}
	fs := trusted
	if len(fs) == 0 {
		fs = other
	}
	if len(fs) > 1 {
		var admin []found
		for _, f := range fs {
			if f.who.Scope == "full" {
				admin = append(admin, f)
			}
		}
		if len(admin) > 0 {
			fs = admin
		}
	}
	switch len(fs) {
	case 0:
		return Fleet{}, fmt.Errorf("no fleetd to talk to on tailnet %s: run fleetctl connect http://<fleetd host>:7878 (it is on your tailnet), or set FLEETD_URL", st.Tailnet)
	case 1:
	default:
		var l []string
		for _, f := range fs {
			l = append(l, f.peer.Name()+" "+f.url)
		}
		return Fleet{}, fmt.Errorf("several fleetds on tailnet %s know this device (%s): run fleetctl connect <url> with the one you want", st.Tailnet, strings.Join(l, ", "))
	}
	if len(trusted) == 0 {
		p, who := fs[0].peer, fs[0].who
		owner, as := p.Login, who.Scope
		if owner == "" {
			owner = "someone else"
		}
		if as == "full" {
			as = "admin"
		}
		refuse := fmt.Errorf("fleetd on %s is on a device owned by %s, not you or the tailnet's admins: to use it, fleetctl connect %s", p.Name(), owner, fs[0].url)
		if !ask {
			return Fleet{}, refuse
		}
		yes, asked := Confirm(fmt.Sprintf("fleetd on %s (owned by %s) knows you as %s. Use it for tailnet %s?", p.Name(), owner, as, st.Tailnet))
		if !asked || !yes {
			return Fleet{}, refuse
		}
	}
	f := Fleet{Tailnet: st.Tailnet, URL: fs[0].url, Host: fs[0].peer.Name(), Reached: time.Now(), Device: fs[0].peer.ID, Trusted: st.Trusted(fs[0].peer),
		Named: len(trusted) == 0} // then the person was asked
	if err := SaveFleet(f); err != nil {
		return Fleet{}, err
	}
	if say != nil {
		fmt.Fprintf(say, "fleetd on %s: %s\n", f.Tailnet, f.Host)
	}
	return f, nil
}

// Confirm asks q on the terminal; asked is false off one (tests replace it).
var Confirm = func(q string) (yes, asked bool) {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stderr.Fd())) {
		return false, false
	}
	fmt.Fprint(os.Stderr, q+" [y/N] ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "y" || a == "yes", true
}

// PathTo is how traffic flows to the peer base is on (or, by name, host).
func PathTo(st *tailnet.Status, base, host string) string {
	if u, err := url.Parse(base); err == nil {
		if p, ok := st.Find(u.Hostname()); ok {
			return p.Path()
		}
	}
	if p, ok := st.Find(host); ok && host != "" {
		return p.Path()
	}
	return ""
}
