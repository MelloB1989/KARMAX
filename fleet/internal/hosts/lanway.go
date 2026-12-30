package hosts

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/lan"
)

// The local network (docs/FLEET-LAN.md), fleetctl's side. A saved host on a
// tailnet that told this machine its local addresses and its key is asked
// there first, over TLS whose certificate must have that key, and over
// Tailscale when no local address proves it within lanPickWait. Nothing that
// is a credential goes the local way: the host knows this machine by its own
// key (lan.LoadKey, beside the saved hosts), given in over Tailscale.

// The words for the way a host is reached, as the desk's line says them.
const (
	WayLAN     = "local network"
	WayTailnet = "Tailscale"
)

var (
	// lanPickWait is how long the local addresses have, all at once, to prove the host.
	lanPickWait = time.Second
	// lanRetry is how long after a pick that found nothing one is tried again,
	// in the background, while the network stays as it was.
	lanRetry = time.Minute
	// lanRenew is how often the host's local addresses are asked for again over Tailscale.
	lanRenew = 10 * time.Minute
	// lanIfaces is this machine's interface addresses (tests replace it).
	lanIfaces = net.InterfaceAddrs
	// lanHeaders is how long the host has to answer a read once it is sent
	// (and a held answer its hold besides, heldRoutes): then the address is
	// dropped and the read goes over Tailscale. A write keeps the caller's
	// own timeout.
	lanHeaders = knob(15 * time.Second)
	// lanStall is how long one write to the local address may take.
	lanStall = knob(15 * time.Second)
	// lanKeepAlive is the TCP keep-alive of the local connections.
	lanKeepAlive = 15 * time.Second
	// lanContinue is how long a request with a body waits for the host's go
	// before it sends the body anyway.
	lanContinue = knob(2 * time.Second)
	// lanRegive is how often a key that the host forgot is given in again.
	lanRegive = 10 * time.Minute
	// lanAddrOK says that an address the host names may be dialled: a private
	// IPv4 address, as fleetd listens on no other (tests add theirs).
	lanAddrOK = privateV4
)

// lanKnob is a duration that tests change while connections of an earlier test may still read it.
type lanKnob struct{ v atomic.Int64 }

func knob(d time.Duration) *lanKnob { k := &lanKnob{}; k.v.Store(int64(d)); return k }

func (k *lanKnob) get() time.Duration  { return time.Duration(k.v.Load()) }
func (k *lanKnob) set(d time.Duration) { k.v.Store(int64(d)) }

// privateV4 is an address of 10/8, 172.16/12 or 192.168/16 with a port.
func privateV4(a string) bool {
	ap, err := netip.ParseAddrPort(a)
	return err == nil && ap.Port() != 0 && ap.Addr().Is4() && ap.Addr().IsPrivate()
}

// lanRecord is what a saved host keeps of its local network.
type lanRecord struct {
	Key   string   `json:"key,omitempty"`   // the hex SHA-256 of the host's public key
	Addrs []string `json:"addrs,omitempty"` // where it listens, ip:port
	// Given is the KeyID of this machine's key when the host took it.
	Given string `json:"given,omitempty"`
	// Off: the person turned the local way off for this host.
	Off bool `json:"off,omitempty"`
	// device is the saved host's Tailscale device id, for a pick to check.
	device string
}

// usable: there is a key and an address to try.
func (l *lanRecord) usable() bool {
	return l != nil && !l.Off && l.Key != "" && len(l.Addrs) > 0
}

// lanKeyDir is the folder of the key that this machine shows to the saved
// host id, beside the saved hosts: one key per host, so that a host knows only
// its own, and a host that names another's address and key gets a handshake
// that the other breaks off.
func (b *Book) lanKeyDir(id string) string {
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(b.dir, lanKeysDir, hex.EncodeToString(sum[:8]))
}

// lanKeysDir holds a folder per saved host, each with its lan-key.pem.
const lanKeysDir = "lan-keys"

// lanKey is this machine's local network key for the saved host id.
func (b *Book) lanKey(id string) (*ecdsa.PrivateKey, error) {
	dir := b.lanKeyDir(id)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	return lan.LoadKey(dir)
}

// dropLANKey removes the key of a host that is no longer saved.
func (b *Book) dropLANKey(id string) { _ = os.RemoveAll(b.lanKeyDir(id)) }

// lanFor is h's local way, shared by every Conn to h; nil for a host off the tailnets.
func (b *Book) lanFor(h *record) *lanPath {
	if h.Reach != ReachTailnet {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.lans[h.ID]
	if p == nil {
		p = &lanPath{b: b, id: h.ID}
		b.lans[h.ID] = p
	}
	return p
}

// lanPath is the local way to one host: the address picked, and for which
// network and which of the host's keys.
type lanPath struct {
	b  *Book
	id string

	mu      sync.Mutex
	rec     lanRecord // what the pick was made for
	key     *ecdsa.PrivateKey
	tr      *http.Transport // connections to at, nil until a pick
	at      string          // the address that proved the host; "" for Tailscale
	net     string          // the interface addresses at the pick
	picked  time.Time       // when it was made; zero: none yet, or dropped
	picking bool            // one runs in the background
}

// Way is the way that the next request takes, for the desk's line.
func (p *lanPath) Way() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at != "" {
		return WayLAN
	}
	return WayTailnet
}

// netNow is the interface addresses, as one string to compare.
func netNow() string {
	addrs, err := lanIfaces()
	if err != nil {
		return ""
	}
	s := make([]string, 0, len(addrs))
	for _, a := range addrs {
		s = append(s, a.String())
	}
	slices.Sort(s)
	return strings.Join(s, " ")
}

// choose is the local address for a request, "" for Tailscale. A first pick,
// or one after the network changed or a call failed on the way, waits for at
// most lanPickWait; a later one after nothing was found runs in the background,
// so the local way comes back only between requests.
func (p *lanPath) choose(ctx context.Context) (string, *http.Transport) {
	h, err := p.b.saved(p.id)
	if err != nil || h.Reach != ReachTailnet || !h.LAN.usable() {
		p.drop("")
		return "", nil
	}
	key, err := p.b.lanKey(p.id)
	if err != nil || h.Device == "" {
		return "", nil // no key, or no word of Tailscale's to check the host's own against
	}
	rec := lanRecord{Key: h.LAN.Key, Addrs: slices.Clone(h.LAN.Addrs), device: h.Device}
	now := netNow()
	p.mu.Lock()
	same := p.rec.Key == rec.Key && p.rec.device == rec.device && slices.Equal(p.rec.Addrs, rec.Addrs) && p.key != nil && p.key.Equal(key) && p.net == now
	switch {
	case same && !p.picked.IsZero() && p.at != "":
		at, tr := p.at, p.tr
		p.mu.Unlock()
		return at, tr
	case same && !p.picked.IsZero():
		if time.Since(p.picked) >= lanRetry && !p.picking {
			p.picking = true
			go p.pickAgain(rec, key, now)
		}
		p.mu.Unlock()
		return "", nil
	}
	p.mu.Unlock()
	pctx, cancel := context.WithTimeout(ctx, lanPickWait)
	defer cancel()
	at, tr, forgot := pick(pctx, rec, key)
	if forgot {
		p.b.lanForgotten(p.id)
	}
	if ctx.Err() != nil {
		if tr != nil {
			tr.CloseIdleConnections()
		}
		return "", nil // the caller's end, not the host's answer
	}
	return p.set(rec, key, now, at, tr)
}

func (p *lanPath) pickAgain(rec lanRecord, key *ecdsa.PrivateKey, network string) {
	ctx, cancel := context.WithTimeout(context.Background(), lanPickWait)
	defer cancel()
	at, tr, forgot := pick(ctx, rec, key)
	if forgot {
		p.b.lanForgotten(p.id)
	}
	p.set(rec, key, network, at, tr)
}

// set keeps a pick and its connections, tr, in place of the last.
func (p *lanPath) set(rec lanRecord, key *ecdsa.PrivateKey, network, at string, tr *http.Transport) (string, *http.Transport) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tr != nil {
		p.tr.CloseIdleConnections()
	}
	if at == "" {
		tr = nil
	}
	p.tr = tr
	p.rec, p.key, p.net, p.at, p.picked, p.picking = rec, key, network, at, time.Now(), false
	return p.at, p.tr
}

// drop forgets the pick, so the next request picks anew; at, when not "",
// only if that is still the one picked.
func (p *lanPath) drop(at string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if at != "" && p.at != at {
		return
	}
	if p.tr != nil {
		p.tr.CloseIdleConnections()
	}
	p.tr, p.at, p.picked = nil, "", time.Time{}
}

// pick tries every address at once; the first where the host proves rec.Key
// and names itself as Tailscale does (GET /v1/about's device, rec.device)
// wins, with its connections. A certificate with another key ends the
// handshake before anything is sent. The host refuses a device key it does
// not know only after the client's side of the TLS 1.3 handshake is done, so
// that answer shows that it took this one. forgot: an address proved the host's
// key and then refused this machine's (the host has forgotten it).
func pick(ctx context.Context, rec lanRecord, key *ecdsa.PrivateKey) (at string, tr *http.Transport, forgot bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type win struct {
		at string
		tr *http.Transport
	}
	won := make(chan win, len(rec.Addrs))
	var refusedKey atomic.Bool
	var wg sync.WaitGroup
	for _, a := range rec.Addrs {
		if !lanAddrOK(a) {
			continue
		}
		wg.Go(func() {
			tr := lanTransport(key, rec.Key)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+a+fleetapi.PathAbout, nil)
			if err != nil {
				return
			}
			resp, err := tr.RoundTrip(req)
			if err != nil {
				if strings.Contains(err.Error(), "remote error: tls:") { // our side checked the host's key; it refused ours
					refusedKey.Store(true)
				}
				tr.CloseIdleConnections()
				return
			}
			var about struct {
				Device string `json:"device"`
			}
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxSmall))
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &about) != nil || about.Device == "" || about.Device != rec.device {
				tr.CloseIdleConnections() // not the saved host as Tailscale names it
				return
			}
			won <- win{a, tr}
		})
	}
	go func() {
		wg.Wait()
		close(won)
	}()
	var first win
	select {
	case first = <-won:
	case <-ctx.Done():
	}
	cancel()
	go func() { // the others' connections, should they have answered too
		for w := range won {
			if w.tr != first.tr {
				w.tr.CloseIdleConnections()
			}
		}
	}()
	return first.at, first.tr, first.at == "" && refusedKey.Load()
}

// dialLAN is a TLS connection to addr that proved hostKey.
func dialLAN(ctx context.Context, addr string, key *ecdsa.PrivateKey, hostKey string) (*tls.Conn, error) {
	conf, err := lan.ClientTLS(key, hostKey)
	if err != nil {
		return nil, err
	}
	raw, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: lanKeepAlive}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c := tls.Client(stallConn{raw}, conf)
	if err := c.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return c, nil
}

// stallConn is a connection whose each write must go within lanStall: a
// local address that went silent ends a paste there, not minutes later.
type stallConn struct{ net.Conn }

func (s stallConn) Write(p []byte) (int, error) {
	_ = s.SetWriteDeadline(time.Now().Add(lanStall.get()))
	return s.Conn.Write(p)
}

// lanTransport is the connections of the local way: TLS that proves hostKey
// on each, no proxy whatever the environment says, HTTP/1.1.
func lanTransport(key *ecdsa.PrivateKey, hostKey string) *http.Transport {
	return &http.Transport{
		Proxy: nil,
		DialTLSContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dialLAN(ctx, addr, key, hostKey)
		},
		MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10,
		ExpectContinueTimeout: lanContinue.get(), // a refusal comes before the body is sent, so the body can go over Tailscale
	}
}

// lanWay sends a request to the host's local address when it has one that
// proved the host, else to tailscale (the carrier, with its checks and its
// credentials). The local way gets no credential, follows no redirect and
// asks no proxy.
type lanWay struct {
	p         *lanPath
	base      *url.URL
	tailscale http.RoundTripper
	creds     bool // the Conn has a token or an agent's key: only Tailscale carries them
}

// lanRefused: a route that the host does not serve over its local network,
// or one that is not the API's.
func lanRefused(req *http.Request) bool {
	p := req.URL.Path
	if p != "/v1" && !strings.HasPrefix(p, "/v1/") {
		return true
	}
	if p == fleetapi.PathLAN || strings.HasPrefix(p, fleetapi.PathLAN+"/") {
		return true
	}
	read := req.Method == http.MethodGet || req.Method == http.MethodHead
	return !read && (p == fleetapi.PathAccess || strings.HasPrefix(p, fleetapi.PathAccess+"/"))
}

func (w *lanWay) RoundTrip(req *http.Request) (*http.Response, error) {
	if w.creds || w.base == nil || !sameOrigin(req.URL, w.base) || req.Host != "" && !strings.EqualFold(req.Host, req.URL.Host) || lanRefused(req) {
		return w.tailscale.RoundTrip(req)
	}
	at, tr := w.p.choose(req.Context())
	if at == "" || tr == nil {
		return w.tailscale.RoundTrip(req)
	}
	// A read has lanHeaders to be answered once it is out (and a long poll its
	// hold besides): an address that went silent is dropped then, and the read
	// goes over Tailscale. A write keeps the caller's own timeout, as the host
	// may take its time to do it; a dead peer ends it by the write stall and
	// keep-alive.
	ctx, cancel := context.WithCancelCause(req.Context())
	var wrote, late atomic.Bool
	var timer atomic.Pointer[time.Timer]
	read := req.Method == http.MethodGet || req.Method == http.MethodHead
	wait := lanHeaders.get() + held(req)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteHeaders: func() { wrote.Store(true) },
		WroteRequest: func(httptrace.WroteRequestInfo) {
			if read {
				timer.Store(time.AfterFunc(wait, func() { late.Store(true); cancel(errLANSilent) }))
			}
		},
	})
	out := req.Clone(ctx)
	u := *req.URL
	u.Scheme, u.Host, u.User = "https", at, nil
	out.URL, out.Host = &u, ""
	for _, h := range []string{"Authorization", "Proxy-Authorization", "Cookie", identity.Header} {
		out.Header.Del(h)
	}
	var body *countedBody
	if req.Body != nil && req.Body != http.NoBody {
		body = &countedBody{r: req.Body}
		out.Body = body
		out.Header.Set("Expect", "100-continue") // a refusal comes before the body goes
	}
	stop := func() {
		if t := timer.Load(); t != nil {
			t.Stop()
		}
	}
	resp, err := tr.RoundTrip(out)
	if err != nil {
		stop()
		cancel(nil)
		if req.Context().Err() != nil {
			return nil, err
		}
		w.p.drop(at) // the next request picks anew
		if late.Load() {
			err = errLANSilent
		}
		if wrote.Load() && !read {
			if body != nil {
				_ = body.r.Close()
			}
			return nil, fmt.Errorf("the local network failed half way through the request, which is not sent again: %w", err)
		}
		return w.again(req, body, err)
	}
	stop()
	if resp.StatusCode == http.StatusForbidden && overTailscale(resp) {
		cancel(nil)
		return w.again(req, body, errors.New("the host does this over Tailscale only"))
	}
	if body != nil {
		_ = body.r.Close()
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.Header.Get("Location") != "" {
		_ = resp.Body.Close()
		cancel(nil)
		return nil, errors.New("it answered with a redirect over the local network, which is not followed")
	}
	if resp.StatusCode != http.StatusSwitchingProtocols { // a websocket's body is its connection, kept as it is
		resp.Body = &lanBody{ReadCloser: resp.Body, end: func() { cancel(nil) }}
	}
	resp.Request = req
	return resp, nil
}

// errLANSilent: the local address took the request and said nothing in time.
var errLANSilent = errors.New("the host's local address did not answer in time")

// again sends req over Tailscale after the local way did not take it: with
// its body anew (GetBody), or the one it had when the local way read none of it.
func (w *lanWay) again(req *http.Request, body *countedBody, why error) (*http.Response, error) {
	again := req.Clone(req.Context())
	if body != nil {
		switch {
		case req.GetBody != nil:
			b, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			again.Body = b
		case body.n.Load() == 0:
			again.Body = body.r
		default:
			return nil, fmt.Errorf("the local network did not take the request, and it cannot be sent again: %w", why)
		}
	}
	return w.tailscale.RoundTrip(again)
}

// overTailscale reads a 403 of the local way: true when the host says the same
// request goes over Tailscale (fleetapi.Refusal.Use), nothing having been done.
// resp's body is closed then; else put back as it was.
func overTailscale(resp *http.Response) bool {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSmall))
	var r fleetapi.Refusal
	if err == nil && json.Unmarshal(raw, &r) == nil && r.Use == fleetapi.UseTailscale {
		_ = resp.Body.Close()
		return true
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), resp.Body), resp.Body}
	return false
}

// heldRoute is a GET route of fleetd that holds its answer: how the caller
// says how long (param, in seconds or as a duration), how long without it,
// and the most the host holds it.
type heldRoute struct {
	match   func(path string) bool
	param   string
	seconds bool // param is a number of seconds, else a duration such as 50s
	def     time.Duration
	most    time.Duration
}

// heldRoutes are all the GET routes of fleetd that hold the answer, from its
// code (internal/server). A stream (chat or agent stream, a terminal, a file)
// sends its headers at once, and so is not here.
var heldRoutes = map[string]heldRoute{
	// watch.go: a long poll, answered after watchWait (25 s) at most.
	"GET /v1/watch": {match: is(fleetapi.PathWatch), def: 25 * time.Second, most: 25 * time.Second},
	// screens.go: what has not landed by screensAnswer (20 s) is left out.
	"GET /v1/screens": {match: is(fleetapi.PathScreens), def: 20 * time.Second, most: 20 * time.Second},
	// server.go and members.go: a task's or agent's answer, for timeout= (30 min by default).
	"GET /v1/wait": {match: is("/v1/wait"), param: "timeout", def: 30 * time.Minute, most: 30 * time.Minute},
	// gateway.go: a decision on an approval, for wait= (5 min by default, 30 min at most).
	"GET /v1/approvals/{id}": {match: approvalID, param: "wait", def: 5 * time.Minute, most: 30 * time.Minute},
	// approvals.go and notifications.go: held until something changes, for wait=.
	"GET " + fleetapi.PathApprovalBoard: {match: is(fleetapi.PathApprovalBoard), param: "wait", most: fleetapi.ApprovalsMaxWait},
	"GET " + fleetapi.PathNotifications: {match: is(fleetapi.PathNotifications), param: "wait", most: fleetapi.ApprovalsMaxWait},
	// desk.go: the desk's changes, for wait= seconds.
	"GET " + fleetapi.PathDesk: {match: is(fleetapi.PathDesk), param: "wait", seconds: true, most: fleetapi.DeskMaxWait * time.Second},
	// chat.go, agentchat.go and agentwatch.go: a chat's messages, for wait= seconds.
	"GET " + fleetapi.PathChat + "/{id}" + fleetapi.PathChatMessages: {match: messagesOf(fleetapi.PathChat + "/"), param: "wait", seconds: true, most: fleetapi.ChatMaxWait * time.Second},
	"GET " + fleetapi.PathAgentChat + fleetapi.PathChatMessages:      {match: messagesOf("/v1/agents/"), param: "wait", seconds: true, most: fleetapi.ChatMaxWait * time.Second},
	// extensions.go: an extension's own route may take exthost's deadline (90 s).
	"GET /v1/x/...": {match: func(p string) bool { return strings.HasPrefix(p, "/v1/x/") }, def: 90 * time.Second, most: 90 * time.Second},
}

func is(path string) func(string) bool { return func(p string) bool { return p == path } }

// approvalID is /v1/approvals/{id}, not the board nor an approval's detail.
func approvalID(p string) bool {
	id, ok := strings.CutPrefix(p, fleetapi.PathApprovals)
	_, err := strconv.ParseInt(id, 10, 64)
	return ok && err == nil
}

// messagesOf is <prefix>…/messages.
func messagesOf(prefix string) func(string) bool {
	return func(p string) bool {
		return strings.HasPrefix(p, prefix) && strings.HasSuffix(p, fleetapi.PathChatMessages)
	}
}

// held is how long fleetd may hold the answer to req; a write is not timed.
func held(req *http.Request) time.Duration {
	if req.Method != http.MethodGet {
		return 0
	}
	for _, h := range heldRoutes {
		if !h.match(req.URL.Path) {
			continue
		}
		d := h.def
		if q := req.URL.Query().Get(h.param); h.param != "" && q != "" {
			if h.seconds {
				if n, err := strconv.Atoi(q); err == nil && n >= 0 {
					d = time.Duration(n) * time.Second
				}
			} else if v, err := time.ParseDuration(q); err == nil && v >= 0 {
				d = v
			}
		}
		return min(d, h.most, lanMostHeld)
	}
	return 0
}

// lanMostHeld is the longest hold that held grants: the longest that fleetd
// holds an answer (an approval, GET /v1/wait).
const lanMostHeld = 30 * time.Minute

// countedBody is a request's body that says how much of it was read, and
// that the local way does not close: Tailscale may still send it.
type countedBody struct {
	r io.ReadCloser
	n atomic.Int64
}

func (c *countedBody) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func (c *countedBody) Close() error { return nil }

// lanBody calls end once its reader is closed.
type lanBody struct {
	io.ReadCloser
	end  func()
	once sync.Once
}

func (e *lanBody) Close() error {
	err := e.ReadCloser.Close()
	e.once.Do(e.end)
	return err
}

// CloseIdleConnections closes both ways' idle connections.
func (w *lanWay) CloseIdleConnections() {
	w.p.mu.Lock()
	tr := w.p.tr
	w.p.mu.Unlock()
	if tr != nil {
		tr.CloseIdleConnections()
	}
	if c, ok := w.tailscale.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// Way is the way c's requests take now: WayLAN or WayTailnet for a host on
// a tailnet, "" for one reached otherwise.
func (c *Conn) Way() string {
	if c.lan != nil {
		return c.lan.Way()
	}
	if c.Tailnet != "" && !c.remote && c.book != nil {
		if h, err := c.book.saved(c.id); err == nil && h.Reach == ReachTailnet {
			return WayTailnet
		}
	}
	return ""
}

// lanAbout is the part of GET /v1/about that says the local network is
// offered to this device (an admin's).
type lanAbout struct {
	LAN int `json:"lan"`
}

// lanContact gives this machine's key to c's host and keeps where its local
// network is, when the host offers it; over Tailscale only, at most once in
// lanRenew unless force. A host that no longer offers it loses its record.
func (b *Book) lanContact(ctx context.Context, c *Conn, force bool) error {
	if c.id == "" {
		return nil
	}
	h, err := b.saved(c.id)
	if err != nil || h.Reach != ReachTailnet || h.LAN != nil && h.LAN.Off && !force {
		return err
	}
	b.mu.Lock()
	if !force && time.Since(b.lanAsked[c.id]) < lanRenew {
		b.mu.Unlock()
		return nil
	}
	b.lanAsked[c.id] = time.Now()
	b.mu.Unlock()
	ts := *c // Tailscale only, as a person, with no credential of an agent
	ts.lan, ts.Agent, ts.Token = nil, "", ""
	ctx, cancel := context.WithTimeout(ctx, checkWait)
	defer cancel()
	var about lanAbout
	if err := ts.get(ctx, fleetapi.PathAbout, maxSmall, nil, &about); err != nil {
		return err
	}
	if about.LAN != 1 {
		return b.setLAN(c.id, func(l *lanRecord) *lanRecord {
			if l != nil && l.Off {
				return l
			}
			return nil
		})
	}
	key, err := b.lanKey(c.id)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return err
	}
	id, err := lan.KeyID(&key.PublicKey)
	if err != nil {
		return err
	}
	if h.LAN == nil || h.LAN.Given != id {
		var given fleetapi.LANKey
		if err := ts.call(ctx, http.MethodPut, fleetapi.PathLANKey, fleetapi.LANKey{Key: base64.StdEncoding.EncodeToString(der)}, &given); err != nil {
			return err
		}
		if given.Key != id {
			return errors.New("the host took another key than this machine's")
		}
		if err := b.setLAN(c.id, func(l *lanRecord) *lanRecord {
			if l == nil {
				l = &lanRecord{}
			}
			l.Given, l.Off = id, false
			return l
		}); err != nil {
			return err
		}
	}
	var info fleetapi.LANInfo
	if err := ts.get(ctx, fleetapi.PathLAN, maxSmall, nil, &info); err != nil {
		return err
	}
	addrs, err := soundLAN(info)
	if err != nil {
		return err
	}
	return b.setLAN(c.id, func(l *lanRecord) *lanRecord {
		if l == nil {
			l = &lanRecord{}
		}
		l.Key, l.Addrs, l.Off = info.Key, addrs, false
		return l
	})
}

// lanForgotten: the host proved its key and refused this machine's, so it
// has forgotten it. It is given in again at the next contact over Tailscale,
// at most once in lanRegive.
func (b *Book) lanForgotten(id string) {
	b.mu.Lock()
	if b.lanRegiven == nil {
		b.lanRegiven = map[string]time.Time{}
	}
	if time.Since(b.lanRegiven[id]) < lanRegive {
		b.mu.Unlock()
		return
	}
	b.lanRegiven[id] = time.Now()
	delete(b.lanAsked, id) // the next contact asks at once
	b.mu.Unlock()
	_ = b.setLAN(id, func(l *lanRecord) *lanRecord {
		if l != nil {
			l.Given = ""
		}
		return l
	})
}

// soundLAN is info's addresses, when it is an answer this fleetctl knows.
func soundLAN(info fleetapi.LANInfo) ([]string, error) {
	if info.Version != fleetapi.LANVersion {
		return nil, fmt.Errorf("the host's local network is of version %d, which this %s does not know", info.Version, Program)
	}
	if k, err := hex.DecodeString(info.Key); err != nil || len(k) != 32 {
		return nil, errors.New("the host's key is not a SHA-256 in hex")
	}
	var addrs []string
	for _, a := range info.Addrs {
		ap, err := netip.ParseAddrPort(a)
		if err != nil || !lanAddrOK(a) {
			continue // only a private IPv4 address, as fleetd listens on: no name, loopback, link-local, multicast or public one
		}
		if len(addrs) < 16 && !slices.Contains(addrs, ap.String()) {
			addrs = append(addrs, ap.String())
		}
	}
	return addrs, nil
}

// setLAN changes the saved host's local network record.
func (b *Book) setLAN(id string, do func(l *lanRecord) *lanRecord) error {
	return b.edit(func(f *bookFile) error {
		h := f.byID(id)
		if h == nil {
			return errNoHost
		}
		var was *lanRecord
		if h.LAN != nil {
			c := *h.LAN
			c.Addrs = slices.Clone(c.Addrs)
			was = &c
		}
		now := do(was)
		if now != nil && now.Key != "" {
			for i := range f.Hosts {
				if o := &f.Hosts[i]; o.ID != id && o.LAN != nil && strings.EqualFold(o.LAN.Key, now.Key) {
					return fmt.Errorf("%s names the local key of %s as its own: its local way is not used", h.Name, o.Name)
				}
			}
		}
		h.LAN = now
		return nil
	})
}

// call sends in as JSON and reads a JSON answer of at most maxSmall bytes into out.
func (c *Conn) call(ctx context.Context, method, path string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSmall+1))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return refused(resp, raw)
	}
	if out == nil || method == http.MethodDelete && len(raw) == 0 {
		return nil
	}
	if json.Unmarshal(raw, out) != nil {
		return errors.New("it answered, but not as a desk does")
	}
	return nil
}

// LAN turns the local way to a saved host on (it is asked at once, over
// Tailscale) or off (its key is taken out on the host, and the record forgotten).
func (b *Book) LAN(ctx context.Context, id string, on bool) error {
	h, err := b.saved(id)
	if err != nil {
		return err
	}
	if h.Reach != ReachTailnet {
		return fmt.Errorf("%s is not reached over a tailnet, so it has no local network way", h.Name)
	}
	c, err := b.Conn(id)
	if err != nil {
		return err
	}
	if on {
		if err := b.setLAN(id, func(l *lanRecord) *lanRecord {
			if l != nil {
				l.Off = false
			}
			return l
		}); err != nil {
			return err
		}
		return b.lanContact(ctx, c, true)
	}
	if err := b.setLAN(id, func(*lanRecord) *lanRecord { return &lanRecord{Off: true} }); err != nil {
		return err
	}
	if p := b.lanFor(h); p != nil {
		p.drop("")
	}
	ts := *c
	ts.lan, ts.Agent, ts.Token = nil, "", ""
	ctx, cancel := context.WithTimeout(ctx, checkWait)
	defer cancel()
	if err := ts.call(ctx, http.MethodDelete, fleetapi.PathLANKey, nil, nil); err != nil {
		return fmt.Errorf("the local way is off here, but the host did not take this machine's key out: %w", err)
	}
	return nil
}
