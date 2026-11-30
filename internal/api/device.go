package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// Paired devices.
//
// A phone pairs once: the operator runs `karmax device pair`, which asks the
// daemon (with the full token) for a one-time code; the phone checks the
// daemon knows that code (identity.go), sends it to POST /api/device/pair and
// gets back a token of its own. That token is accepted only on the routes
// wrapped in appAuth and refused on every other route, the tool and
// configuration routes above all.
//
// It is NOT a harmless token. A phone that may chat (api.device.chat, on by
// default) talks to the agent with the operator's authority, the way their
// WhatsApp chat does, and the agent can use every tool it has, shell
// included. It can also approve pending proposals that are not on the hard
// floor. A lost phone must be revoked at once: `karmax device revoke` refuses
// its token, cancels its in-flight chats and the tasks its requests became,
// and drops its push tokens.

// deviceState is the API's in-memory bookkeeping for paired devices.
type deviceState struct {
	mu sync.Mutex
	// lastTouch throttles last_seen_at writes to one a minute per device.
	lastTouch map[string]time.Time
	// failures are recent failed pairing attempts per client address.
	failures map[string][]time.Time
	// inflight are the cancel functions of chat turns running for a device,
	// so revoking it stops them.
	inflight map[string]map[int]context.CancelFunc
	nextID   int
	// revoked are devices revoked since this process started: a running
	// stream checks it on every event.
	revoked map[string]bool
}

func newDeviceState() *deviceState {
	return &deviceState{
		lastTouch: map[string]time.Time{},
		failures:  map[string][]time.Time{},
		inflight:  map[string]map[int]context.CancelFunc{},
		revoked:   map[string]bool{},
	}
}

// pairFailureLimit failed pairing attempts from one client within
// pairFailureWindow and that client gets 429 until the window moves on.
// Only failures count, and only the failing client is held back: a valid
// code from anyone else always works. A code is ~44 bits and lives minutes,
// so guessing is out of reach even without this.
const (
	pairFailureLimit  = 10
	pairFailureWindow = 10 * time.Minute
)

func (d *deviceState) pairBlocked(client string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	kept := d.failures[client][:0]
	for _, t := range d.failures[client] {
		if now.Sub(t) < pairFailureWindow {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(d.failures, client)
	} else {
		d.failures[client] = kept
	}
	return len(kept) >= pairFailureLimit
}

func (d *deviceState) pairFailed(client string, now time.Time) {
	d.mu.Lock()
	d.failures[client] = append(d.failures[client], now)
	d.mu.Unlock()
}

func (d *deviceState) shouldTouch(id string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if now.Sub(d.lastTouch[id]) < time.Minute {
		return false
	}
	d.lastTouch[id] = now
	return true
}

// watch derives a context that is cancelled when the device is revoked.
func (d *deviceState) watch(ctx context.Context, deviceID string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	if d.revoked[deviceID] {
		d.mu.Unlock()
		cancel()
		return ctx, func() {}
	}
	id := d.nextID
	d.nextID++
	if d.inflight[deviceID] == nil {
		d.inflight[deviceID] = map[int]context.CancelFunc{}
	}
	d.inflight[deviceID][id] = cancel
	d.mu.Unlock()
	return ctx, func() {
		d.mu.Lock()
		delete(d.inflight[deviceID], id)
		d.mu.Unlock()
		cancel()
	}
}

// revoke cancels everything running for a device and remembers it.
func (d *deviceState) revoke(deviceID string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.revoked[deviceID] = true
	n := 0
	for _, cancel := range d.inflight[deviceID] {
		cancel()
		n++
	}
	delete(d.inflight, deviceID)
	return n
}

func (d *deviceState) isRevoked(deviceID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.revoked[deviceID]
}

type deviceCtxKey struct{}

// deviceFromContext is the paired device a request was authenticated as;
// false for a request made with the full or browser token.
func deviceFromContext(ctx context.Context) (store.Device, bool) {
	d, ok := ctx.Value(deviceCtxKey{}).(store.Device)
	return d, ok
}

// errDeviceLookup is a store failure while checking a device token. It is
// answered 503, never 401: a phone deletes its token on a verified 401, and a
// database hiccup must not unpair it.
var errDeviceLookup = errors.New("could not check the device token")

// lookupDevice resolves a bearer token to a live paired device.
func (s *Server) lookupDevice(token string) (store.Device, bool, error) {
	if s.store == nil || !strings.HasPrefix(token, store.DeviceTokenPrefix) {
		return store.Device{}, false, nil
	}
	d, ok, err := s.store.DeviceByToken(token)
	if err != nil {
		s.log.Warn("device token lookup failed", zap.Error(err))
		return store.Device{}, false, errDeviceLookup
	}
	if ok && s.devices.isRevoked(d.ID) {
		return store.Device{}, false, nil
	}
	if ok && s.devices.shouldTouch(d.ID, time.Now()) {
		_ = s.store.TouchDevice(d.ID)
	}
	return d, ok, nil
}

// appAuth is auth for the routes a paired phone may use. The full and
// browser tokens pass exactly as they do through auth; a live device token
// passes too, tagged scopeDevice and carrying its device. A device speaks as
// the operator it was paired by and nothing else, so ?agent= and ?as= are
// refused from it on every route.
func (s *Server) appAuth(next http.HandlerFunc) http.HandlerFunc {
	full := s.auth(next)
	return func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" {
			header := r.Header.Get("Authorization")
			if strings.HasPrefix(header, "Bearer ") {
				supplied := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
				d, ok, err := s.lookupDevice(supplied)
				if err != nil {
					writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
					return
				}
				if ok {
					q := r.URL.Query()
					if q.Get("agent") != "" || q.Get("as") != "" {
						writeJSON(w, http.StatusForbidden, map[string]any{"error": "a paired device speaks as the operator only: agent and as are not accepted"})
						return
					}
					ctx := context.WithValue(r.Context(), scopeCtxKey{}, scopeDevice)
					ctx = context.WithValue(ctx, deviceCtxKey{}, d)
					next(w, r.WithContext(ctx))
					return
				}
			}
		}
		full(w, r)
	}
}

// chatAuth is appAuth for the chat routes, which a device reaches only while
// api.device.chat is on.
func (s *Server) chatAuth(next http.HandlerFunc) http.HandlerFunc {
	return s.appAuth(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := deviceFromContext(r.Context()); ok && !s.deviceCfg().chat {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "chat from a paired phone is turned off (api.device.chat)"})
			return
		}
		next(w, r)
	})
}

// registerDeviceRoutes adds pairing, device management, location and ping.
func (s *Server) registerDeviceRoutes(mux *http.ServeMux) {
	// Unauthenticated: the daemon proving who it is, and a phone trading a
	// one-time code for its token (rate-limited per client on failures).
	mux.HandleFunc("GET /api/device/hello", s.handleDeviceHello)
	mux.HandleFunc("GET /api/device/pair/challenge", s.handlePairChallenge)
	mux.HandleFunc("POST /api/device/pair", s.handleDevicePair)

	// Operator only (full token): minting codes and managing devices.
	mux.HandleFunc("POST /api/devices/pair", s.auth(s.requireFull(s.handleCreatePairCode)))
	mux.HandleFunc("GET /api/devices", s.auth(s.requireFull(s.handleListDevices)))
	mux.HandleFunc("DELETE /api/devices/{id}", s.auth(s.requireFull(s.handleRevokeDevice)))

	// The phone's own routes.
	mux.HandleFunc("GET /api/device/me", s.appAuth(s.handleDeviceMe))
	mux.HandleFunc("POST /api/device/location", s.appAuth(s.handlePostLocation))
	mux.HandleFunc("GET /api/device/location/latest", s.appAuth(s.handleLatestLocation))
	mux.HandleFunc("POST /api/device/ping", s.appAuth(s.handleDevicePing))
}

// requireFull refuses anything but the operator's full token (or auth
// disabled). The browser token passes auth() but must not mint device
// credentials.
func (s *Server) requireFull(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if scopeFromContext(r.Context()) != scopeFull {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "this needs the operator's own token"})
			return
		}
		next(w, r)
	}
}

type deviceSettings struct {
	urls              []string
	pairCodeTTL       time.Duration
	locationRetention time.Duration
	locationMaxPoints int
	actionMaxAge      time.Duration
	actionsPerSync    int
	chat              bool
	approveHardFloor  bool
}

func (s *Server) deviceCfg() deviceSettings {
	out := deviceSettings{
		pairCodeTTL:       10 * time.Minute,
		locationRetention: 30 * 24 * time.Hour,
		locationMaxPoints: 20000,
		actionMaxAge:      24 * time.Hour,
		actionsPerSync:    20,
		chat:              true,
	}
	if s.cfg == nil {
		return out
	}
	c := s.cfg.API.Device
	out.urls = c.URLs
	if c.PairCodeMinutes > 0 {
		out.pairCodeTTL = time.Duration(c.PairCodeMinutes) * time.Minute
	}
	if c.LocationRetentionDays > 0 {
		out.locationRetention = time.Duration(c.LocationRetentionDays) * 24 * time.Hour
	}
	if c.LocationMaxPoints > 0 {
		out.locationMaxPoints = c.LocationMaxPoints
	}
	if c.ActionMaxAgeHours > 0 {
		out.actionMaxAge = time.Duration(c.ActionMaxAgeHours) * time.Hour
	}
	if c.ActionsPerSync > 0 {
		out.actionsPerSync = c.ActionsPerSync
	}
	if c.Chat != nil {
		out.chat = *c.Chat
	}
	out.approveHardFloor = c.ApproveHardFloor
	return out
}

// clientAddr is who is asking, for the pairing limiter. Behind a local
// reverse proxy (`tailscale serve`) every request comes from loopback, so
// there — and only there — the proxy's X-Forwarded-For is believed.
func clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if xff := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]); xff != "" {
			return xff
		}
	}
	return host
}

// isForwarded reports whether a request came through a proxy: loopback
// then says nothing about who the caller is.
func isForwarded(r *http.Request) bool {
	for _, h := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded", "Tailscale-User-Login", "Tailscale-Funnel-Request"} {
		if r.Header.Get(h) != "" {
			return true
		}
	}
	return false
}

// ---- Identity ----

// handleDeviceHello answers a paired device's challenge (identity.go).
func (s *Server) handleDeviceHello(w http.ResponseWriter, r *http.Request) {
	id, nonce := r.URL.Query().Get("device"), r.URL.Query().Get("nonce")
	if id == "" || !validNonce(nonce) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "device and a 32-128 hex-digit nonce are required"})
		return
	}
	if _, ok, err := s.store.DeviceByID(id); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "store unavailable"})
		return
	} else if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown device"})
		return
	}
	key, err := s.deviceServerKey(id)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "identity unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"service": "karmax", "proof": helloProof(key, id, nonce)})
}

// handlePairChallenge proves knowledge of the live pairing codes without
// revealing them: one proof per live code, the phone looks for its own.
func (s *Server) handlePairChallenge(w http.ResponseWriter, r *http.Request) {
	nonce := r.URL.Query().Get("nonce")
	if !validNonce(nonce) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "a 32-128 hex-digit nonce is required"})
		return
	}
	hashes, err := s.store.LivePairCodeHashes()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "store unavailable"})
		return
	}
	proofs := make([]string, 0, len(hashes))
	for _, h := range hashes {
		proofs = append(proofs, pairProof(h, nonce))
	}
	writeJSON(w, http.StatusOK, map[string]any{"service": "karmax", "proofs": proofs})
}

// ---- Pairing ----

// pairLink is what the QR code holds: a link the phone's camera opens in the
// app, carrying the code and where to reach the daemon. Opening it only
// fills in the pairing screen; the person confirms the host there.
func pairLink(code string, urls []string) string {
	q := url.Values{}
	q.Set("code", code)
	q.Set("urls", strings.Join(urls, ","))
	return "karmax://pair?" + q.Encode()
}

func (s *Server) handleCreatePairCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string `json:"name"`
		Minutes int    `json:"minutes"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	ttl := s.deviceCfg().pairCodeTTL
	if req.Minutes > 0 && req.Minutes <= 60 {
		ttl = time.Duration(req.Minutes) * time.Minute
	}
	code, expires, err := s.store.CreatePairCode(strings.TrimSpace(req.Name), ttl)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	urls := s.deviceURLs(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"code":       code,
		"expires_at": expires.UTC().Format(time.RFC3339),
		"urls":       urls,
		"link":       pairLink(code, urls),
		"chat":       s.deviceCfg().chat,
	})
}

func (s *Server) handleDevicePair(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	client := clientAddr(r)
	if s.devices.pairBlocked(client, now) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many failed pairing attempts from this address; wait a few minutes"})
		return
	}
	var req struct {
		Code     string `json:"code"`
		Name     string `json:"name"`
		Platform string `json:"platform"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || strings.TrimSpace(req.Code) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "code is required"})
		return
	}
	d, token, err := s.store.RedeemPairCode(req.Code, req.Name, req.Platform)
	if errors.Is(err, store.ErrPairCodeInvalid) {
		s.devices.pairFailed(client, now)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": err.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	key, err := s.deviceServerKey(d.ID)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "identity unavailable"})
		return
	}
	s.log.Info("device paired", zap.String("device", d.ID), zap.String("name", d.Name))
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      token,
		"device":     deviceJSON(d),
		"urls":       s.deviceURLs(r.Context()),
		"server_key": fmt.Sprintf("%x", key),
		"chat":       s.deviceCfg().chat,
	})
}

func deviceJSON(d store.Device) map[string]any {
	out := map[string]any{
		"id":         d.ID,
		"name":       d.Name,
		"platform":   d.Platform,
		"created_at": d.CreatedAt.UTC().Format(time.RFC3339),
	}
	if d.LastSeenAt != nil {
		out["last_seen_at"] = d.LastSeenAt.UTC().Format(time.RFC3339)
	}
	if d.RevokedAt != nil {
		out["revoked_at"] = d.RevokedAt.UTC().Format(time.RFC3339)
	}
	return out
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	devs, err := s.store.ListDevices()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(devs))
	for _, d := range devs {
		out = append(out, deviceJSON(d))
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out})
}

// handleRevokeDevice refuses the device's token, cuts its in-flight chats,
// cancels the tasks its requests turned into and drops its push tokens.
func (s *Server) handleRevokeDevice(w http.ResponseWriter, r *http.Request) {
	d, ok, err := s.store.RevokeDevice(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no single device matches that id"})
		return
	}
	stopped := s.devices.revoke(d.ID)
	tasks, terr := s.store.CancelDeviceTasks(d.ID)
	if terr != nil {
		s.log.Warn("cancelling a revoked device's tasks failed", zap.String("device", d.ID), zap.Error(terr))
	}
	s.log.Info("device revoked", zap.String("device", d.ID), zap.Int("chats_stopped", stopped), zap.Int("tasks_cancelled", len(tasks)))
	out := map[string]any{"revoked": deviceJSON(d), "chats_stopped": stopped, "tasks_cancelled": tasks}
	if terr != nil {
		out["tasks_error"] = terr.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDeviceMe(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"urls": s.deviceURLs(r.Context()), "chat": s.deviceCfg().chat}
	if d, ok := deviceFromContext(r.Context()); ok {
		out["device"] = deviceJSON(d)
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- Where to reach the daemon ----

// deviceURLs is the list of base URLs a paired phone may try: configured
// ones (e.g. an https MagicDNS name behind `tailscale serve`), the tailnet
// address and MagicDNS name, which work from anywhere the phone is on the
// tailnet, then the LAN addresses. The mDNS name is not handed out: a paired
// phone does not look for karmax.local on networks it knows nothing about.
// Only private and tailnet addresses are ever listed — a public interface
// address is left out, because nothing here is meant to be reached from the
// internet.
func (s *Server) deviceURLs(ctx context.Context) []string {
	var out []string
	seen := map[string]bool{}
	add := func(u string) {
		u = strings.TrimRight(strings.TrimSpace(u), "/")
		if u != "" && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	for _, u := range s.deviceCfg().urls {
		add(u)
	}
	ts := tailnetSelf(ctx)
	for _, ip := range ts.IPs {
		add(fmt.Sprintf("http://%s:%d", ip, s.port))
	}
	if ts.DNSName != "" {
		add(fmt.Sprintf("http://%s:%d", ts.DNSName, s.port))
	}
	for _, ip := range localIPv4s() {
		if parsed := net.ParseIP(ip); parsed != nil && parsed.IsPrivate() {
			add(fmt.Sprintf("http://%s:%d", ip, s.port))
		}
	}
	return out
}

// tailnet is this machine's place on the tailnet.
type tailnet struct {
	IPs     []string
	DNSName string
}

// tailnetSelf finds this machine's tailnet addresses: from the tailscale CLI
// when it is installed (which also knows the MagicDNS name), else from any
// interface holding a 100.64.0.0/10 address. A var so tests can fix it.
var tailnetSelf = defaultTailnetSelf

func defaultTailnetSelf(ctx context.Context) tailnet {
	var t tailnet
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "tailscale", "status", "--json").Output(); err == nil {
		var st struct {
			Self struct {
				DNSName      string   `json:"DNSName"`
				TailscaleIPs []string `json:"TailscaleIPs"`
			} `json:"Self"`
		}
		if json.Unmarshal(out, &st) == nil {
			t.DNSName = strings.TrimSuffix(st.Self.DNSName, ".")
			for _, ip := range st.Self.TailscaleIPs {
				if p := net.ParseIP(ip); p != nil && p.To4() != nil && isTailnetIP(p) {
					t.IPs = append(t.IPs, ip)
				}
			}
		}
	}
	if len(t.IPs) == 0 {
		t.IPs = interfaceTailnetIPs()
	}
	return t
}

var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

func isTailnetIP(ip net.IP) bool { return cgnat.Contains(ip) }

// interfaceTailnetIPs is the fallback for a machine without the tailscale
// CLI on PATH: the 100.64.0.0/10 addresses mdns.go's localIPv4s skips on
// purpose (mDNS is link-local; a paired phone is not).
func interfaceTailnetIPs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP.To4() != nil && isTailnetIP(ipnet.IP) {
				out = append(out, ipnet.IP.To4().String())
			}
		}
	}
	return out
}

// ---- Location ----

type locationPoint struct {
	Lat       *float64 `json:"lat"`
	Lon       *float64 `json:"lon"`
	AccuracyM float64  `json:"accuracy_m"`
	Label     string   `json:"label"`
	At        string   `json:"at"`
}

// maxLocationBatch bounds one POST; a phone that was offline for a day at
// one point every 15 minutes has ~100.
const maxLocationBatch = 500

// locationClockSkew is how far ahead of the daemon's clock a point may be
// stamped: phone clocks drift a little, never minutes.
const locationClockSkew = 2 * time.Minute

func (s *Server) handlePostLocation(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "read body"})
		return
	}
	// Either {"points": [...]} or a single point.
	var batch struct {
		Points []locationPoint `json:"points"`
	}
	if err := json.Unmarshal(body, &batch); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "body must be a JSON object"})
		return
	}
	if batch.Points == nil {
		var one locationPoint
		_ = json.Unmarshal(body, &one)
		if one.Lat != nil || one.Lon != nil {
			batch.Points = []locationPoint{one}
		}
	}
	if len(batch.Points) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "no points"})
		return
	}
	if len(batch.Points) > maxLocationBatch {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": fmt.Sprintf("at most %d points per request", maxLocationBatch)})
		return
	}

	// Points are attributed by device id, which is unique; a name is not.
	device := "operator"
	if d, ok := deviceFromContext(r.Context()); ok {
		device = d.ID
	}
	now := time.Now()
	stored, rejected := 0, 0
	for _, p := range batch.Points {
		loc, ok := p.toLocation(device, now)
		if !ok {
			rejected++
			continue
		}
		if err := s.store.SaveLocation(r.Context(), loc); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		stored++
	}

	cfg := s.deviceCfg()
	if _, err := s.store.PruneLocations(r.Context(), now.Add(-cfg.locationRetention), cfg.locationMaxPoints); err != nil {
		s.log.Warn("location prune failed", zap.Error(err))
	}
	writeJSON(w, http.StatusOK, map[string]any{"stored": stored, "rejected": rejected})
}

// toLocation validates one reported point. A point with no time is taken as
// now; one stamped beyond the clock-skew allowance is refused rather than
// left to pin "latest" for good. The label is device text (see
// store.Location.Label): sanitised in the store, never trusted.
func (p locationPoint) toLocation(device string, now time.Time) (store.Location, bool) {
	if p.Lat == nil || p.Lon == nil || *p.Lat < -90 || *p.Lat > 90 || *p.Lon < -180 || *p.Lon > 180 || p.AccuracyM < 0 {
		return store.Location{}, false
	}
	at := now
	if p.At != "" {
		t, err := time.Parse(time.RFC3339Nano, p.At)
		if err != nil || t.After(now.Add(locationClockSkew)) {
			return store.Location{}, false
		}
		at = t
	}
	return store.Location{Lat: *p.Lat, Lon: *p.Lon, AccuracyM: p.AccuracyM, Label: p.Label, At: at, Device: device}, true
}

// handleLatestLocation: a device reads only its own latest point; the
// operator's token reads the latest of all.
func (s *Server) handleLatestLocation(w http.ResponseWriter, r *http.Request) {
	var (
		l   store.Location
		ok  bool
		err error
	)
	if d, isDevice := deviceFromContext(r.Context()); isDevice {
		l, ok, err = s.store.LatestLocationFor(r.Context(), d.ID)
	} else {
		l, ok, err = s.store.LatestLocation(r.Context())
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"location": nil})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"location": map[string]any{
		"lat":        l.Lat,
		"lon":        l.Lon,
		"accuracy_m": l.AccuracyM,
		"label":      l.Label,
		"at":         l.At.UTC().Format(time.RFC3339),
		"device":     l.Device,
	}})
}

// ---- Ping ----

// pingScreens are the screens a ping may open; anything else opens settings.
var pingScreens = map[string]bool{"settings": true, "inbox": true, "chat": true, "notifications": true}

// handleDevicePing sends a "ping" push: from the phone it is the settings
// screen's test button and goes to that phone alone; from the operator's
// token it goes to every phone, or to ?device=<id>.
func (s *Server) handleDevicePing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title  string `json:"title"`
		Body   string `json:"body"`
		Screen string `json:"screen"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req)
	target := r.URL.Query().Get("device")
	if d, ok := deviceFromContext(r.Context()); ok {
		target = d.ID
	}
	if !pingScreens[req.Screen] {
		req.Screen = "settings"
	}
	if req.Title == "" {
		req.Title = "KARMAX"
	}
	if req.Body == "" {
		req.Body = "Ping — push reaches this phone."
	}
	n, _, err := builtin.SendExpoPushToDevice(s.store, target, builtin.ExpoMessage{
		Title:      req.Title,
		Body:       req.Body,
		Priority:   "high",
		CategoryID: "ping",
		Data:       map[string]any{"type": "ping", "screen": req.Screen},
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "devices": n})
		return
	}
	if n == 0 {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "no live push token registered for that device", "devices": 0})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true, "devices": n})
}

// isLiveDevice reports whether token is a paired, unrevoked device's; the
// error is a store failure (answer 503, see errDeviceLookup).
func isLiveDevice(s *Server, token string) (bool, error) {
	_, ok, err := s.lookupDevice(token)
	return ok, err
}

// ---- Hard floor ----

// hardFloorWords screen a proposal that names no floor rule for the things
// the operating policy keeps on the hard floor. Proposals the runtime's
// classifier put on the floor are not marked as such in the store, so a
// phone is kept from approving anything that reads like one: a false
// positive sends that approval to WhatsApp or the full token, a false
// negative would let a phone approve a payment.
var hardFloorWords = []string{
	"pay", "payment", "invoice", "transfer", "wire", "refund", "purchase", "buy", "subscribe", "charge", "billing",
	"upi", "bank", "credit card", "debit card", "money", "₹", "$", "€", "£",
	"delete", "deleting", "deletion", "remove", "removing", "erase", "erasing", "wipe", "wiping", "drop", "destroy",
	"terminate", "terminating", "purge", "purging", "trash", "unsubscribe", "paying", "transferring",
	"secret", "password", "passphrase", "token", "credential", "api key", "apikey", "private key", "ssh key", "2fa", "otp",
	"share access", "grant access", "make public",
}

// onHardFloor: named by its raiser, or reads like one.
func onHardFloor(p store.StoredProposal) bool {
	if strings.TrimSpace(p.Floor) != "" {
		return true
	}
	text := strings.ToLower(p.Kind + " " + p.Title + " " + p.Summary + " " + p.ProposedAction)
	for _, w := range hardFloorWords {
		if containsWord(text, w) {
			return true
		}
	}
	return false
}

// containsWord matches w at a word start, allowing a plain inflection after
// it (delete, deletes, deleted, deleting) but not a longer word ("pay" is not
// found in "display" or "payload"). A symbol matches anywhere.
func containsWord(text, w string) bool {
	isWord := func(r byte) bool {
		return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_'
	}
	if len(w) == 0 || !isWord(w[0]) {
		return strings.Contains(text, w)
	}
	for i := 0; i < len(text); {
		j := strings.Index(text[i:], w)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(w)
		before := start == 0 || !isWord(text[start-1])
		after := end == len(text) || !isWord(text[end]) || inflectionAt(text, end)
		if before && after {
			return true
		}
		i = start + 1
	}
	return false
}

func inflectionAt(text string, at int) bool {
	for _, suf := range []string{"s", "d", "ed", "es", "ing", "ment", "ments"} {
		if strings.HasPrefix(text[at:], suf) {
			end := at + len(suf)
			if end == len(text) || !(text[end] >= 'a' && text[end] <= 'z') {
				return true
			}
		}
	}
	return false
}
