package main

import (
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

	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// tailscaled is this machine's: FLEETCTL_TAILSCALED names its LocalAPI (a
// socket path, or host:port), "off" none; unset, tailnet.Find looks.
func tailscaled() (tailnet.Statuser, error) {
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

// currentTailnet is the tailnet this machine is on now, with its peers when asked.
func currentTailnet(peers bool) (*tailnet.Status, error) {
	ts, err := tailscaled()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return upStatus(ctx, ts, peers)
}

func upStatus(ctx context.Context, ts tailnet.Statuser, peers bool) (*tailnet.Status, error) {
	st, err := ts.Status(ctx, peers)
	if err != nil {
		return nil, err
	}
	if !st.Running || st.Tailnet == "" {
		return nil, errors.New("Tailscale is not up")
	}
	return st, nil
}

// fleetFor is the fleetd for the tailnet st is on: the one saved for it;
// else the one an older fleetctl saved, when it answers here; else one found
// on the tailnet, saved, and said on say.
func fleetFor(st *tailnet.Status, say io.Writer) (savedFleet, error) {
	if f, ok := fleetOn(st.Tailnet); ok {
		return f, nil
	}
	if f, ok := migrateServer(st); ok {
		return f, nil
	}
	return discoverFleet(st, say, "")
}

// migrateServer takes the single fleetd an older fleetctl saved as the
// current tailnet's, when it answers here and no tailnet has it yet.
func migrateServer(st *tailnet.Status) (savedFleet, bool) {
	u := savedServer()
	if u == "" {
		return savedFleet{}, false
	}
	for _, f := range loadFleets() {
		if f.URL == u {
			return savedFleet{}, false
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := probeWhoami(ctx, u); err != nil {
		return savedFleet{}, false
	}
	f := savedFleet{Tailnet: st.Tailnet, URL: u, Host: hostOf(st, u), Reached: time.Now()}
	if err := saveFleet(f); err != nil {
		return savedFleet{}, false
	}
	return f, true
}

// hostOf is the name of the peer u is on, else u's host.
func hostOf(st *tailnet.Status, u string) string {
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
	probeURL     = func(ip netip.Addr) string { return "http://" + netip.AddrPortFrom(ip, 7878).String() }
)

// whoAnswer is GET /v1/whoami: a fleetd that knows this device.
type whoAnswer struct{ Scope, Name, Lent string }

// probeWhoami asks base who this device is; an error unless it is a fleetd
// that knows it.
func probeWhoami(ctx context.Context, base string) (whoAnswer, error) {
	var w whoAnswer
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/whoami", nil)
	if err != nil {
		return w, err
	}
	hc := &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{}).DialContext}}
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
	who  whoAnswer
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
			if w, err := probeWhoami(ctx, u); err == nil {
				mu.Lock()
				out = append(out, found{p, u, w})
				mu.Unlock()
			}
		}(p, probeURL(ip))
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].peer.DNSName < out[j].peer.DNSName })
	return out
}

// discoverFleet finds the tailnet's fleetd, other than not, and saves it: the
// one that knows this device, and of several, the one where it is an admin.
func discoverFleet(st *tailnet.Status, say io.Writer, not string) (savedFleet, error) {
	if len(st.Peers) == 0 {
		full, err := currentTailnet(true)
		if err != nil {
			return savedFleet{}, err
		}
		st = full
	}
	var fs []found
	for _, f := range discover(context.Background(), st) {
		if f.url != not {
			fs = append(fs, f)
		}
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
		return savedFleet{}, fmt.Errorf("no fleetd to talk to on tailnet %s: run fleetctl connect http://<fleetd host>:7878 (it is on your tailnet), or set FLEETD_URL", st.Tailnet)
	case 1:
	default:
		var l []string
		for _, f := range fs {
			l = append(l, f.peer.Name()+" "+f.url)
		}
		return savedFleet{}, fmt.Errorf("several fleetds on tailnet %s know this device (%s): run fleetctl connect <url> with the one you want", st.Tailnet, strings.Join(l, ", "))
	}
	f := savedFleet{Tailnet: st.Tailnet, URL: fs[0].url, Host: fs[0].peer.Name(), Reached: time.Now()}
	if err := saveFleet(f); err != nil {
		return savedFleet{}, err
	}
	if say != nil {
		fmt.Fprintf(say, "fleetd on %s: %s\n", f.Tailnet, f.Host)
	}
	return f, nil
}

// tailnetFleet sets c to the fleetd of the tailnet this machine is on; with
// no Tailscale up, the one connect saved, as before there were several.
func (c *client) tailnetFleet() error {
	st, err := currentTailnet(false)
	if err != nil {
		c.base = savedServer()
		if c.base == "" {
			return fmt.Errorf("no fleetd to talk to: run fleetctl connect http://<fleetd host>:7878 (it is on your tailnet), or set FLEETD_URL")
		}
		return nil
	}
	f, err := fleetFor(st, os.Stderr)
	if err != nil {
		return err
	}
	c.base, c.tailnet, c.reached = f.URL, f.Tailnet, f.Reached
	return nil
}

// moved: the tailnet's saved fleetd did not answer at all, so look for it
// again, once; true when another one was found and c now points at it.
func (c *client) moved(err error) bool {
	var op *net.OpError
	if c.tailnet == "" || c.looked || !errors.As(err, &op) || op.Op != "dial" {
		return false
	}
	c.looked = true
	st, serr := currentTailnet(true)
	if serr != nil || st.Tailnet != c.tailnet {
		return false
	}
	f, derr := discoverFleet(st, os.Stderr, c.base)
	if derr != nil {
		return false
	}
	c.base, c.reached = f.URL, f.Reached
	return true
}

// reachedNow records that the tailnet's fleetd answered, at most once a minute.
func (c *client) reachedNow() {
	if c.tailnet == "" || time.Since(c.reached) < time.Minute {
		return
	}
	c.reached = time.Now()
	touchFleet(c.tailnet, c.reached)
}
