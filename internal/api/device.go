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
// daemon (with the full token) for a one-time code; the phone sends that code
// to POST /api/device/pair and gets back a token of its own. That token is
// accepted only on the routes wrapped in appAuth — the ones the app needs —
// and refused on every other route, the tool routes above all. It is never
// the operator's KARMAX_API_TOKEN, which can run anything.

// deviceState is the API's in-memory bookkeeping for paired devices.
type deviceState struct {
	mu sync.Mutex
	// lastTouch throttles last_seen_at writes to one a minute per device.
	lastTouch map[string]time.Time
	// failures are the times of recent failed pairing attempts, for the
	// limiter in allowPairAttempt.
	failures []time.Time
}

func newDeviceState() *deviceState {
	return &deviceState{lastTouch: map[string]time.Time{}}
}

// pairFailureLimit failed pairing attempts within pairFailureWindow and the
// exchange answers 429 until the window has moved on. A code is ~44 bits and
// lives minutes; this keeps guessing one far out of reach.
const (
	pairFailureLimit  = 10
	pairFailureWindow = 10 * time.Minute
)

func (d *deviceState) allowPairAttempt(now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	kept := d.failures[:0]
	for _, t := range d.failures {
		if now.Sub(t) < pairFailureWindow {
			kept = append(kept, t)
		}
	}
	d.failures = kept
	return len(d.failures) < pairFailureLimit
}

func (d *deviceState) pairFailed(now time.Time) {
	d.mu.Lock()
	d.failures = append(d.failures, now)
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

type deviceCtxKey struct{}

// deviceFromContext is the paired device a request was authenticated as;
// false for a request made with the full or browser token.
func deviceFromContext(ctx context.Context) (store.Device, bool) {
	d, ok := ctx.Value(deviceCtxKey{}).(store.Device)
	return d, ok
}

// lookupDevice resolves a bearer token to a live paired device.
func (s *Server) lookupDevice(token string) (store.Device, bool) {
	if s.store == nil || !strings.HasPrefix(token, store.DeviceTokenPrefix) {
		return store.Device{}, false
	}
	d, ok, err := s.store.DeviceByToken(token)
	if err != nil {
		s.log.Warn("device token lookup failed", zap.Error(err))
		return store.Device{}, false
	}
	if ok && s.devices.shouldTouch(d.ID, time.Now()) {
		_ = s.store.TouchDevice(d.ID)
	}
	return d, ok
}

// appAuth is auth for the routes a paired phone may use. The full and
// browser tokens pass exactly as they do through auth; a live device token
// passes too, tagged scopeDevice and carrying its device.
func (s *Server) appAuth(next http.HandlerFunc) http.HandlerFunc {
	full := s.auth(next)
	return func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" {
			header := r.Header.Get("Authorization")
			if strings.HasPrefix(header, "Bearer ") {
				supplied := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
				if d, ok := s.lookupDevice(supplied); ok {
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

// registerDeviceRoutes adds pairing, device management, location and ping.
func (s *Server) registerDeviceRoutes(mux *http.ServeMux) {
	// The one unauthenticated write: a phone trading a one-time code for its
	// token. Rate-limited on failures (allowPairAttempt).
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

func (s *Server) deviceCfg() deviceSettings {
	out := deviceSettings{
		pairCodeTTL:       10 * time.Minute,
		locationRetention: 30 * 24 * time.Hour,
		locationMaxPoints: 20000,
		actionMaxAge:      24 * time.Hour,
		actionsPerSync:    20,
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
	return out
}

type deviceSettings struct {
	urls              []string
	pairCodeTTL       time.Duration
	locationRetention time.Duration
	locationMaxPoints int
	actionMaxAge      time.Duration
	actionsPerSync    int
}

// ---- Pairing ----

// pairLink is what the QR code holds: a link the phone's camera opens in the
// app, carrying the code and where to reach the daemon.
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
	})
}

func (s *Server) handleDevicePair(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	if !s.devices.allowPairAttempt(now) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many failed pairing attempts; wait a few minutes"})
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
		s.devices.pairFailed(now)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": err.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.log.Info("device paired", zap.String("device", d.ID), zap.String("name", d.Name))
	writeJSON(w, http.StatusOK, map[string]any{
		"token":  token,
		"device": deviceJSON(d),
		"urls":   s.deviceURLs(r.Context()),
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
	writeJSON(w, http.StatusOK, map[string]any{"revoked": deviceJSON(d)})
}

func (s *Server) handleDeviceMe(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"urls": s.deviceURLs(r.Context())}
	if d, ok := deviceFromContext(r.Context()); ok {
		out["device"] = deviceJSON(d)
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- Where to reach the daemon ----

// deviceURLs is the list of base URLs a paired phone tries in order:
// configured ones (e.g. an https MagicDNS name behind `tailscale serve`),
// the LAN addresses, the mDNS name, then the tailnet address and MagicDNS
// name, which work from anywhere the phone is on the tailnet. Only private
// and tailnet addresses are ever listed — a public interface address is
// left out, because nothing here is meant to be reached from the internet.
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
	for _, ip := range localIPv4s() {
		if parsed := net.ParseIP(ip); parsed != nil && parsed.IsPrivate() {
			add(fmt.Sprintf("http://%s:%d", ip, s.port))
		}
	}
	add(fmt.Sprintf("http://%s.local:%d", mdnsHost(), s.port))
	ts := tailnetSelf(ctx)
	for _, ip := range ts.IPs {
		add(fmt.Sprintf("http://%s:%d", ip, s.port))
	}
	if ts.DNSName != "" {
		add(fmt.Sprintf("http://%s:%d", ts.DNSName, s.port))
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

	device := "operator"
	if d, ok := deviceFromContext(r.Context()); ok {
		device = d.Name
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
// now; one stamped more than ten minutes in the future (a phone clock gone
// wrong) is refused rather than left to pin "latest" for good.
func (p locationPoint) toLocation(device string, now time.Time) (store.Location, bool) {
	if p.Lat == nil || p.Lon == nil || *p.Lat < -90 || *p.Lat > 90 || *p.Lon < -180 || *p.Lon > 180 || p.AccuracyM < 0 {
		return store.Location{}, false
	}
	at := now
	if p.At != "" {
		t, err := time.Parse(time.RFC3339Nano, p.At)
		if err != nil || t.After(now.Add(10*time.Minute)) {
			return store.Location{}, false
		}
		at = t
	}
	label := strings.TrimSpace(p.Label)
	if len(label) > 200 {
		label = label[:200]
	}
	return store.Location{Lat: *p.Lat, Lon: *p.Lon, AccuracyM: p.AccuracyM, Label: label, At: at, Device: device}, true
}

func (s *Server) handleLatestLocation(w http.ResponseWriter, r *http.Request) {
	l, ok, err := s.store.LatestLocation(r.Context())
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

// isLiveDevice reports whether token is a paired, unrevoked device's.
func isLiveDevice(s *Server, token string) bool {
	_, ok := s.lookupDevice(token)
	return ok
}
