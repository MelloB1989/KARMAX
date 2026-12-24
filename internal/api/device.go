package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/selfcare"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// Paired devices.
//
// A phone pairs once (`karmax device pair`), receives a device key, and signs
// every request with it (identity.go); there is no bearer token. A signed
// request is accepted only on the routes wrapped in appAuth and refused on
// every other route, the tool and configuration routes above all.
//
// It is NOT a harmless credential. A phone that may chat (api.device.chat,
// on by default) talks to the agent with the operator's authority, the way
// their WhatsApp chat does, and the agent can use every tool it has, shell
// included. It can also approve pending proposals recorded as off the hard
// floor. A lost phone must be revoked at once: `karmax device revoke`
// refuses it, cancels its in-flight chats and the tasks its requests became,
// and drops its push tokens.

// deviceState is the API's in-memory bookkeeping for paired devices.
type deviceState struct {
	mu sync.Mutex
	// lastTouch throttles last_seen_at writes to one a minute per device.
	lastTouch map[string]time.Time
	// failures are recent failed pairing attempts per client address;
	// challenges are recent pairing challenges per client address.
	failures   map[string][]time.Time
	challenges map[string][]time.Time
	// inflight are the cancel functions of chat turns running for a device,
	// so revoking it stops them.
	inflight map[string]map[int]context.CancelFunc
	nextID   int
	// revoked are devices revoked since this process started: a running
	// stream checks it on every event.
	revoked map[string]bool

	replay  replayGuard
	pairing pairChallenges
	// baseline is, per device, the latest timestamp accepted before this
	// process started (the persisted high-water mark as first read). A
	// request stamped at or below it may have been accepted by an earlier
	// run, whose nonces this run never saw, so it is refused.
	baseline map[string]int64

	tailnetOn bool
	tailnetAt time.Time
}

func newDeviceState() *deviceState {
	return &deviceState{
		lastTouch:  map[string]time.Time{},
		failures:   map[string][]time.Time{},
		challenges: map[string][]time.Time{},
		inflight:   map[string]map[int]context.CancelFunc{},
		revoked:    map[string]bool{},
		baseline:   map[string]int64{},
	}
}

// Pairing limits per client address: failed redemptions, and challenges
// asked for. Only the client over a limit is held back; a valid pairing
// from anyone else always works.
const (
	pairFailureLimit   = 10
	pairChallengeLimit = 30
	pairLimitWindow    = 10 * time.Minute
)

func countRecent(m map[string][]time.Time, client string, now time.Time) int {
	kept := m[client][:0]
	for _, t := range m[client] {
		if now.Sub(t) < pairLimitWindow {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(m, client)
	} else {
		m[client] = kept
	}
	return len(kept)
}

func (d *deviceState) pairBlocked(client string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return countRecent(d.failures, client, now) >= pairFailureLimit
}

func (d *deviceState) pairFailed(client string, now time.Time) {
	d.mu.Lock()
	d.failures[client] = append(d.failures[client], now)
	d.mu.Unlock()
}

// challengeAllowed counts a challenge and reports whether it is within limit.
func (d *deviceState) challengeAllowed(client string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if countRecent(d.challenges, client, now) >= pairChallengeLimit {
		return false
	}
	d.challenges[client] = append(d.challenges[client], now)
	return true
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

// deviceFromContext is the paired device a request was signed by; false for
// a request made with the full or browser token.
func deviceFromContext(ctx context.Context) (store.Device, bool) {
	d, ok := ctx.Value(deviceCtxKey{}).(store.Device)
	return d, ok
}

// isSigned reports whether a request claims to be a paired device's.
func isSigned(r *http.Request) bool { return r.Header.Get(hdrSignature) != "" }

// maxSignedBody bounds what is read to check a signature.
const maxSignedBody = 4 << 20

// verifySigned checks a device's signed request. On success it returns the
// device, its key and the request's nonce, with r.Body restored. Otherwise
// it has already answered: 401 unsigned for a bad signature (the phone does
// not trust it), 401 signed for a revoked device (the phone does), 409
// signed with the daemon's time for a clock too far off, 503 for a store
// failure — never a 401 the phone could take for revocation.
func (s *Server) verifySigned(w http.ResponseWriter, r *http.Request) (store.Device, []byte, string, bool) {
	id, ts, nonce, sig := r.Header.Get(hdrDevice), r.Header.Get(hdrTime), r.Header.Get(hdrNonce), r.Header.Get(hdrSignature)
	unauthorized := func() { writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"}) }
	if id == "" || !validNonce(nonce) {
		unauthorized()
		return store.Device{}, nil, "", false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxSignedBody+1))
	if err != nil || len(body) > maxSignedBody {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "body too large"})
		return store.Device{}, nil, "", false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	key, err := s.deviceKey(id)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "identity unavailable"})
		return store.Device{}, nil, "", false
	}
	want := hmacBytes(key, requestToSign(r.Method, r.URL.RequestURI(), ts, nonce, body))
	got, err := hex.DecodeString(sig)
	if err != nil || !hmac.Equal(got, want) {
		unauthorized()
		return store.Device{}, nil, "", false
	}
	// The signature is the device key's. Everything from here is answered
	// signed, so the phone can tell it came from its daemon.
	now := time.Now()
	sec, err := strconv.ParseInt(ts, 10, 64)
	// Stamped before this process started: possibly captured before a
	// restart emptied the nonce cache. The signed 409 makes the phone sign
	// afresh with the daemon's time.
	if err != nil || now.Sub(time.Unix(sec, 0)).Abs() > signatureWindow || sec < s.startedAt.Unix() {
		writeSigned(w, key, nonce, http.StatusConflict, map[string]any{"error": "clock skew", "server_time": now.Unix()})
		return store.Device{}, nil, "", false
	}
	// Replays: this run's nonces, and — for what an earlier run accepted —
	// the persisted high-water mark as it stood when this run first saw the
	// device. A stamp at or below it is refused with the daemon's time, and
	// the phone signs afresh.
	base, err := s.signedBaseline(id)
	if err != nil {
		writeSigned(w, key, nonce, http.StatusServiceUnavailable, map[string]any{"error": "could not check the device"})
		return store.Device{}, nil, "", false
	}
	if sec <= base {
		// server_time is always the daemon's own clock; not_before is the
		// first stamp it will take from this phone. The two are at most the
		// window apart (signedBaseline clamps), so a phone that waits until
		// not_before is inside the window gets through.
		writeSigned(w, key, nonce, http.StatusConflict, map[string]any{"error": "clock skew", "server_time": now.Unix(), "not_before": base + 1})
		return store.Device{}, nil, "", false
	}
	if !s.devices.replay.fresh(id, nonce, now) {
		writeSigned(w, key, nonce, http.StatusConflict, map[string]any{"error": "replayed request"})
		return store.Device{}, nil, "", false
	}
	if err := s.store.RaiseSignedHighWater(id, sec); err != nil {
		writeSigned(w, key, nonce, http.StatusServiceUnavailable, map[string]any{"error": "could not record the request"})
		return store.Device{}, nil, "", false
	}
	d, ok, err := s.store.DeviceByID(id)
	if err != nil {
		s.log.Warn("device lookup failed", zap.Error(err))
		writeSigned(w, key, nonce, http.StatusServiceUnavailable, map[string]any{"error": "could not check the device"})
		return store.Device{}, nil, "", false
	}
	if !ok || d.RevokedAt != nil || s.devices.isRevoked(id) {
		writeSigned(w, key, nonce, http.StatusUnauthorized, map[string]any{"error": "this device is not paired", "revoked": true})
		return store.Device{}, nil, "", false
	}
	if s.deviceCfg().privateOnly && !s.privateTransport(r) {
		writeSigned(w, key, nonce, http.StatusForbidden, map[string]any{
			"error":   "this daemon answers paired phones only over the tailnet or https (api.device.require_private_transport)",
			"private": true,
		})
		return store.Device{}, nil, "", false
	}
	if s.devices.shouldTouch(d.ID, now) {
		_ = s.store.TouchDevice(d.ID)
	}
	return d, key, nonce, true
}

// signedBaseline is the device's persisted high-water mark as it stood when
// this process first checked it: what earlier runs accepted. A mark further
// ahead than the signature window (the daemon's clock was fast when it
// accepted something) is clamped to now plus the window: no stamp beyond that
// passes the window check anyway, so the clamp lets no replay through, and
// it keeps that phone from being refused until real time catches up.
func (s *Server) signedBaseline(deviceID string) (int64, error) {
	s.devices.mu.Lock()
	b, ok := s.devices.baseline[deviceID]
	s.devices.mu.Unlock()
	if ok {
		return b, nil
	}
	b, err := s.store.SignedHighWater(deviceID)
	if err != nil {
		return 0, err
	}
	if limit := time.Now().Add(signatureWindow).Unix(); b > limit {
		b = limit
	}
	s.devices.mu.Lock()
	if prev, ok := s.devices.baseline[deviceID]; ok {
		b = prev
	} else {
		s.devices.baseline[deviceID] = b
	}
	s.devices.mu.Unlock()
	return b, nil
}

// appAuth is auth for the routes a paired phone may use. The full and
// browser tokens pass exactly as they do through auth; a validly signed
// device request passes too, tagged scopeDevice, carrying its device, and
// answered signed. A device speaks as the operator it was paired by and
// nothing else, so ?agent= and ?as= are refused from it on every route.
func (s *Server) appAuth(next http.HandlerFunc) http.HandlerFunc {
	full := s.auth(s.notASession(next))
	return func(w http.ResponseWriter, r *http.Request) {
		if s.token == "" || !isSigned(r) {
			full(w, r)
			return
		}
		d, key, nonce, ok := s.verifySigned(w, r)
		if !ok {
			return
		}
		sw := &signedWriter{ResponseWriter: w, key: key, nonce: nonce}
		defer sw.finish()
		q := r.URL.Query()
		if q.Get("agent") != "" || q.Get("as") != "" {
			writeJSON(sw, http.StatusForbidden, map[string]any{"error": "a paired device speaks as the operator only: agent and as are not accepted"})
			return
		}
		ctx := context.WithValue(r.Context(), scopeCtxKey{}, scopeDevice)
		ctx = circle.Own(ctx, circle.ByApp)
		ctx = context.WithValue(ctx, deviceCtxKey{}, d)
		next(sw, r.WithContext(ctx))
	}
}

// notASession keeps the browser token, which every Claude session KARMAX starts
// is given, away from the operator's routes while KARMAX may ship itself: with
// it a session could approve its own ship, or say so in the operator's chat.
func (s *Server) notASession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if selfcare.ShipsAllowed() && scopeFromContext(r.Context()) == scopeBrowserOnly {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "not available with the browser token"})
			return
		}
		next(w, r)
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
	// Unauthenticated pairing, rate-limited per client address.
	mux.HandleFunc("GET /api/device/pair/challenge", s.handlePairChallenge)
	mux.HandleFunc("POST /api/device/pair", s.handleDevicePair)
	mux.HandleFunc("POST /api/device/pair/code", s.handleDevicePairCode)

	// Operator only (full token): minting pairings and managing devices.
	mux.HandleFunc("POST /api/devices/pair", s.auth(s.requireFull(s.handleCreatePairCode)))
	mux.HandleFunc("GET /api/devices", s.auth(s.requireFull(s.handleListDevices)))
	mux.HandleFunc("DELETE /api/devices/{id}", s.auth(s.requireFull(s.handleRevokeDevice)))
	mux.HandleFunc("POST /api/devices/{id}/primary", s.auth(s.requireFull(s.handlePrimaryDevice)))

	// The phone's own routes.
	mux.HandleFunc("GET /api/device/me", s.appAuth(s.handleDeviceMe))
	mux.HandleFunc("POST /api/device/location", s.appAuth(s.handlePostLocation))
	mux.HandleFunc("GET /api/device/location/latest", s.appAuth(s.handleLatestLocation))
	mux.HandleFunc("POST /api/device/ping", s.appAuth(s.handleDevicePing))
}

// requireFull refuses anything but the operator's full token (or auth
// disabled). auth() already refuses the browser token on these routes; this
// holds even if one of them is ever added to browserScopedRoutes.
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
	privateOnly       bool
}

func (s *Server) deviceCfg() deviceSettings {
	out := deviceSettings{
		pairCodeTTL:       10 * time.Minute,
		locationRetention: 30 * 24 * time.Hour,
		locationMaxPoints: 20000,
		actionMaxAge:      24 * time.Hour,
		actionsPerSync:    20,
		chat:              true,
		privateOnly:       true,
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
	if c.RequirePrivateTransport != nil {
		out.privateOnly = *c.RequirePrivateTransport
	}
	return out
}

// clientAddr is who is asking, for the pairing limits. Behind a local
// reverse proxy (`tailscale serve`) every request comes from loopback, so
// there — and only there — X-Forwarded-For is read, and only its LAST
// element: the one the proxy itself appended. Anything before it the client
// wrote.
func clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
			return last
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

// viaTailscaleHTTPS: a request `tailscale serve` relayed from a tailnet peer
// over https — loopback, the proxy's https and identity headers, and not a
// Funnel request from the internet. The phone checked the certificate.
func viaTailscaleHTTPS(r *http.Request, ip net.IP) bool {
	return ip.IsLoopback() && r.Header.Get("Tailscale-Funnel-Request") == "" &&
		r.Header.Get("Tailscale-User-Login") != "" && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func remoteIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return nil
	}
	return net.ParseIP(host)
}

// typedCodeChannelOK decides whether a typed pairing code may be accepted:
// a typed code carries no proof of who receives it, so only over https
// (tailscale serve, where the phone checked the certificate) or on the
// daemon's own machine (loopback, not proxied). Never over http, not even
// to a tailnet address — the phone cannot tell that Tailscale is carrying
// it. Do not put a plain-http proxy in front of the daemon on loopback: it
// would look like the daemon's own machine.
func typedCodeChannelOK(r *http.Request) bool {
	ip := remoteIP(r)
	if ip == nil {
		return false
	}
	return (ip.IsLoopback() && !isForwarded(r)) || viaTailscaleHTTPS(r, ip)
}

// privateTransport: a request nobody on the phone's network can read — the
// daemon's own machine, https through tailscale serve, or a tailnet peer
// reaching the daemon directly. A 100.64.0.0/10 source counts only when this
// machine is itself on a tailnet (otherwise that range can be anyone's LAN).
func (s *Server) privateTransport(r *http.Request) bool {
	ip := remoteIP(r)
	if ip == nil {
		return false
	}
	if (ip.IsLoopback() && !isForwarded(r)) || viaTailscaleHTTPS(r, ip) {
		return true
	}
	return ip.To4() != nil && isTailnetIP(ip) && !isForwarded(r) && s.onTailnet()
}

// onTailnet reports whether this machine has a tailnet address, cached for
// a minute (tailnetSelf may run the tailscale CLI).
func (s *Server) onTailnet() bool {
	s.devices.mu.Lock()
	if time.Since(s.devices.tailnetAt) < time.Minute {
		on := s.devices.tailnetOn
		s.devices.mu.Unlock()
		return on
	}
	s.devices.mu.Unlock()
	on := len(tailnetSelf(context.Background()).IPs) > 0
	s.devices.mu.Lock()
	s.devices.tailnetOn, s.devices.tailnetAt = on, time.Now()
	s.devices.mu.Unlock()
	return on
}

// ---- Pairing ----

// pairLink is what the QR code holds: a link the phone's camera opens in the
// app, carrying the pairing id, its secret and where to reach the daemon.
// Opening it only fills in the pairing screen; the person confirms there.
func pairLink(pairID, secret string, urls []string, private bool) string {
	q := url.Values{}
	q.Set("p", pairID)
	q.Set("s", secret)
	q.Set("urls", strings.Join(urls, ","))
	if private {
		q.Set("t", "private")
	} else {
		q.Set("t", "any")
	}
	return "karmax://pair?" + q.Encode()
}

func (s *Server) handleCreatePairCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string `json:"name"`
		Minutes int    `json:"minutes"`
		Primary bool   `json:"primary"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	ttl := s.deviceCfg().pairCodeTTL
	if req.Minutes > 0 && req.Minutes <= 60 {
		ttl = time.Duration(req.Minutes) * time.Minute
	}
	p, err := s.store.CreatePairing(store.SanitizeName(req.Name, 64), ttl, req.Primary)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	urls := s.deviceURLs(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"code":       p.Code,
		"pair_id":    p.ID,
		"expires_at": p.Expires.UTC().Format(time.RFC3339),
		"urls":       urls,
		"link":       pairLink(p.ID, p.Secret, urls, s.deviceCfg().privateOnly),
		"chat":       s.deviceCfg().chat,
	})
}

// handlePairChallenge: the daemon proves it holds the pairing secret, with a
// fresh server nonce mixed in. One answer whatever the pairing id: an id
// that is not live gets a proof that verifies against nothing, so the
// challenge says neither whether nor how many pairings are live.
func (s *Server) handlePairChallenge(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	if !s.pairTransportOK(w, r) {
		return
	}
	if !s.devices.challengeAllowed(clientAddr(r), now) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many pairing challenges from this address; wait a few minutes"})
		return
	}
	pairID, nonce := r.URL.Query().Get("p"), r.URL.Query().Get("nonce")
	if pairID == "" || len(pairID) > 64 || !validNonce(nonce) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "p and a 32-128 hex-digit nonce are required"})
		return
	}
	key, ok, err := s.store.LivePairingSecretHash(pairID)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "store unavailable"})
		return
	}
	sn := s.devices.pairing.issue(pairID, nonce, now)
	proof := newServerNonce() + newServerNonce() // 32 random bytes: proves nothing
	if ok {
		proof = pairServerProof(key, pairID, nonce, sn)
	}
	writeJSON(w, http.StatusOK, map[string]any{"service": "karmax", "server_nonce": sn, "proof": proof})
}

// pairTransportOK refuses QR pairing over plain LAN http while
// api.device.require_private_transport is on.
func (s *Server) pairTransportOK(w http.ResponseWriter, r *http.Request) bool {
	if s.deviceCfg().privateOnly && !s.privateTransport(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "pair over the tailnet or https (api.device.require_private_transport)"})
		return false
	}
	return true
}

// handleDevicePair completes a pairing from the QR link: the phone proves it
// holds the secret, and gets its device key sealed under it.
func (s *Server) handleDevicePair(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	if !s.pairTransportOK(w, r) {
		return
	}
	_ = s.store.ForgetExpiredPairings()
	client := clientAddr(r)
	if s.devices.pairBlocked(client, now) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many failed pairing attempts from this address; wait a few minutes"})
		return
	}
	var req struct {
		Pair        string `json:"p"`
		Nonce       string `json:"nonce"`
		ServerNonce string `json:"server_nonce"`
		Proof       string `json:"proof"`
		Name        string `json:"name"`
		Platform    string `json:"platform"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req); err != nil || req.Pair == "" || !validNonce(req.Nonce) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "p, nonce, server_nonce and proof are required"})
		return
	}
	fail := func() {
		s.devices.pairFailed(client, now)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": store.ErrPairCodeInvalid.Error()})
	}
	if !s.devices.pairing.take(req.ServerNonce, req.Pair, req.Nonce, now) {
		fail()
		return
	}
	key, ok, err := s.store.LivePairingSecretHash(req.Pair)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "store unavailable"})
		return
	}
	want, _ := hex.DecodeString(pairPhoneProof(key, req.Pair, req.Nonce, req.ServerNonce, req.Name, req.Platform))
	got, derr := hex.DecodeString(req.Proof)
	if !ok || derr != nil || !hmac.Equal(got, want) {
		fail()
		return
	}
	d, err := s.store.RedeemPairing(req.Pair, req.Name, req.Platform)
	if errors.Is(err, store.ErrPairCodeInvalid) {
		fail()
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.answerPaired(w, r, d, key, req.Pair, req.Nonce, req.ServerNonce)
}

// handleDevicePairCode completes a pairing from the typed code — only over a
// protected channel (typedCodeChannelOK), so the code is never readable on
// the way and there is no oracle for it anywhere.
func (s *Server) handleDevicePairCode(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	client := clientAddr(r)
	if !typedCodeChannelOK(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "a typed pairing code is accepted only over https (tailscale serve) or on the daemon's own machine; scan the QR code instead"})
		return
	}
	if s.devices.pairBlocked(client, now) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many failed pairing attempts from this address; wait a few minutes"})
		return
	}
	var req struct {
		Code     string `json:"code"`
		Nonce    string `json:"nonce"`
		Name     string `json:"name"`
		Platform string `json:"platform"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || strings.TrimSpace(req.Code) == "" || !validNonce(req.Nonce) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "code and nonce are required"})
		return
	}
	d, err := s.store.RedeemPairCode(req.Code, req.Name, req.Platform)
	if errors.Is(err, store.ErrPairCodeInvalid) {
		s.devices.pairFailed(client, now)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": err.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.answerPaired(w, r, d, store.PairCodeHash(req.Code), "code", req.Nonce, newServerNonce())
}

// NewPhoneWait is how long a phone is paired before it may approve anything:
// time for the operator, who is told of it, to remove one they do not know.
const NewPhoneWait = 24 * time.Hour

// SetOnPaired hears of every phone that was paired, before the phone is given
// its key. Call it before the server starts.
func (s *Server) SetOnPaired(fn func(store.Device)) { s.onPaired = fn }

// answerPaired hands a newly paired device its key, sealed and authenticated
// under the pairing key and both nonces.
func (s *Server) answerPaired(w http.ResponseWriter, r *http.Request, d store.Device, pairKey, pairID, clientNonce, serverNonce string) {
	devKey, err := s.deviceKey(d.ID)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "identity unavailable"})
		return
	}
	urls := s.deviceURLs(r.Context())
	chat, private := s.deviceCfg().chat, s.deviceCfg().privateOnly
	sealed, mac := sealDeviceKey(pairKey, pairID, clientNonce, serverNonce, devKey, d.ID, urls, chat, private)
	s.log.Info("device paired", zap.String("device", d.ID), zap.String("name", d.Name), zap.Bool("primary", d.Primary))
	if s.onPaired != nil {
		s.onPaired(d)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device":       deviceJSON(d),
		"urls":         urls,
		"chat":         chat,
		"private":      private,
		"server_nonce": serverNonce,
		"sealed_key":   sealed,
		"mac":          mac,
	})
}

func deviceJSON(d store.Device) map[string]any {
	out := map[string]any{
		"id":         d.ID,
		"name":       d.Name,
		"platform":   d.Platform,
		"primary":    d.Primary,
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

// handleRevokeDevice refuses the device, cuts its in-flight chats, cancels
// the tasks its requests turned into and drops its push tokens.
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

// handlePrimaryDevice marks the operator's own phone: its location is where
// the operator is.
func (s *Server) handlePrimaryDevice(w http.ResponseWriter, r *http.Request) {
	d, ok, err := s.store.SetPrimaryDevice(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no single live device matches that id"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"primary": deviceJSON(d)})
}

func (s *Server) handleDeviceMe(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"urls": s.deviceURLs(r.Context()), "chat": s.deviceCfg().chat, "private": s.deviceCfg().privateOnly}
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
	// Plain LAN http only when the operator allowed it.
	if !s.deviceCfg().privateOnly {
		for _, ip := range localIPv4s() {
			if parsed := net.ParseIP(ip); parsed != nil && parsed.IsPrivate() {
				add(fmt.Sprintf("http://%s:%d", ip, s.port))
			}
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
