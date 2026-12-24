package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// These go through the real mux (srv.httpSrv.Handler), so they also check
// which wrapper each route was registered with. A paired device is driven
// the way the phone drives it: it pairs through the QR link's secret, signs
// every request, and checks every response's signature.

const fullTok = "full-secret"

func newDeviceTestServer(t *testing.T) *Server {
	t.Helper()
	return newScopeTestServer(t, fullTok, "")
}

// stubTailnet fixes what the daemon believes about its tailnet for one test,
// so no test runs the real tailscale CLI.
func stubTailnet(t *testing.T) {
	t.Helper()
	orig := tailnetSelf
	tailnetSelf = func(context.Context) tailnet {
		return tailnet{IPs: []string{"100.64.0.7"}, DNSName: "pc2.tailnet-example.ts.net"}
	}
	t.Cleanup(func() { tailnetSelf = orig })
}

// A device credential in these tests is "dev:<id>:<key hex>"; do() signs
// with it. Anything else is sent as a bearer token.
func devCred(id string, key []byte) string { return "dev:" + id + ":" + hex.EncodeToString(key) }

func parseCred(cred string) (string, []byte, bool) {
	parts := strings.SplitN(cred, ":", 3)
	if len(parts) != 3 || parts[0] != "dev" {
		return "", nil, false
	}
	key, err := hex.DecodeString(parts[2])
	return parts[1], key, err == nil
}

var testNonceSeq int

func testNonce() string {
	testNonceSeq++
	return strings.Repeat("0", 56) + strconv.FormatInt(int64(0x10000000+testNonceSeq), 16)
}

// signRequest signs r as the phone does (app/src/lib/signing.ts).
func signRequest(r *http.Request, id string, key []byte, body []byte, at time.Time) string {
	nonce := testNonce()
	ts := strconv.FormatInt(at.Unix(), 10)
	r.Header.Set(hdrDevice, id)
	r.Header.Set(hdrTime, ts)
	r.Header.Set(hdrNonce, nonce)
	r.Header.Set(hdrSignature, hmacHex(key, requestToSign(r.Method, r.URL.RequestURI(), ts, nonce, body)))
	return nonce
}

// responseSigned reports whether a buffered response verifies under key.
func responseSigned(w *httptest.ResponseRecorder, key []byte, nonce string) bool {
	sig, _ := hex.DecodeString(w.Header().Get(hdrSignature))
	want := hmacBytes(key, responseToSign(nonce, w.Code, w.Body.Bytes()))
	return len(sig) > 0 && hmac.Equal(sig, want) && w.Header().Get(hdrNonce) == nonce
}

func do(t *testing.T, srv *Server, method, path, cred string, body any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(b))
	// A tailnet peer: private transport (the daemon's tailnet is stubbed).
	r.RemoteAddr = "100.64.0.50:1234"
	var key []byte
	var nonce string
	if id, k, ok := parseCred(cred); ok {
		key = k
		nonce = signRequest(r, id, k, b, time.Now())
	} else if cred != "" {
		r.Header.Set("Authorization", "Bearer "+cred)
	}
	w := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(w, r)
	if key != nil && w.Header().Get(hdrSignature) != "lines" && w.Code != http.StatusUnauthorized {
		if !responseSigned(w, key, nonce) {
			t.Errorf("%s %s: response %d is not signed by the daemon", method, path, w.Code)
		}
	}
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

// pairVia runs the QR flow from a link, as the phone does: challenge, check
// the daemon's proof, prove the secret, unseal the device key.
func pairVia(t *testing.T, srv *Server, link string) (id string, key []byte, res map[string]any, code int) {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	pid, secret := u.Query().Get("p"), u.Query().Get("s")
	pairKey := store.PairSecretHash(secret)
	cn := testNonce()
	_, ch := do(t, srv, "GET", "/api/device/pair/challenge?p="+pid+"&nonce="+cn, "", nil)
	sn, _ := ch["server_nonce"].(string)
	if ch["proof"] != pairServerProof(pairKey, pid, cn, sn) {
		return "", nil, nil, -1 // the phone stops here: this is not its daemon, or the pairing is spent
	}
	w, out := do(t, srv, "POST", "/api/device/pair", "", map[string]any{
		"p": pid, "nonce": cn, "server_nonce": sn, "proof": pairPhoneProof(pairKey, pid, cn, sn, "", "ios"), "platform": "ios",
	})
	if w.Code != 200 {
		return "", nil, out, w.Code
	}
	return unseal(t, pairKey, pid, cn, out), nil, out, 200
}

// unseal checks the pairing answer's MAC and recovers the device key; it
// returns the id and stores the key in lastKey for the caller.
var lastKey []byte

func unseal(t *testing.T, pairKey, pid, cn string, out map[string]any) string {
	t.Helper()
	dev := out["device"].(map[string]any)
	id := dev["id"].(string)
	sn := out["server_nonce"].(string)
	sealed := out["sealed_key"].(string)
	var urls []string
	for _, u := range out["urls"].([]any) {
		urls = append(urls, u.(string))
	}
	chat, _ := out["chat"].(bool)
	private, _ := out["private"].(bool)
	if out["mac"] != hmacHex([]byte(pairKey), pairResultToSign(pid, cn, sn, id, sealed, urls, chat, private)) {
		t.Fatal("the pairing answer's MAC does not verify")
	}
	pad := hmacBytes([]byte(pairKey), "karmax-pair|v2|K\n"+pid+"\n"+cn+"\n"+sn)
	raw, _ := hex.DecodeString(sealed)
	key := make([]byte, len(raw))
	for i := range raw {
		key[i] = raw[i] ^ pad[i]
	}
	lastKey = key
	return id
}

// pair is pairNew for a phone that was paired long enough ago to approve.
func pair(t *testing.T, srv *Server) (link, cred, id string) {
	t.Helper()
	link, cred, id = pairNew(t, srv)
	age(t, srv, id, NewPhoneWait)
	return link, cred, id
}

// age has a phone paired this long ago.
func age(t *testing.T, srv *Server, id string, by time.Duration) {
	t.Helper()
	if _, err := srv.store.DB().Exec(`UPDATE devices SET created_at = ? WHERE id = ?`, time.Now().Add(-by).UTC(), id); err != nil {
		t.Fatal(err)
	}
}

// pairNew runs the whole flow: the operator mints a pairing, the phone pairs
// through its QR link. It returns the link, the device credential and id.
func pairNew(t *testing.T, srv *Server) (link, cred, id string) {
	t.Helper()
	w, out := do(t, srv, "POST", "/api/devices/pair", fullTok, map[string]any{"name": "test phone"})
	if w.Code != 200 {
		t.Fatalf("mint pairing: %d %s", w.Code, w.Body)
	}
	link = out["link"].(string)
	id, _, _, code := pairVia(t, srv, link)
	if code != 200 {
		t.Fatalf("pair: %d", code)
	}
	key := lastKey
	if want, _ := srv.deviceKey(id); !bytes.Equal(key, want) {
		t.Fatal("unsealed key is not the device key")
	}
	return link, devCred(id, key), id
}

func TestPairingByLinkIsSingleUseAndHandsOutTailnetURLs(t *testing.T) {
	srv := newDeviceTestServer(t)
	link, _, _ := pair(t, srv)
	u, _ := url.Parse(link)
	urls := u.Query().Get("urls")
	if !strings.Contains(urls, "http://100.64.0.7:0") || !strings.Contains(urls, "pc2.tailnet-example.ts.net") {
		t.Fatalf("pairing urls %q lack the tailnet address or MagicDNS name", urls)
	}
	if strings.Contains(urls, ".local") {
		t.Fatalf("pairing urls %q hand out the mDNS name", urls)
	}
	if _, _, _, code := pairVia(t, srv, link); code == 200 {
		t.Fatal("a link paired twice")
	}
}

func TestPairingExpires(t *testing.T) {
	srv := newDeviceTestServer(t)
	p, err := srv.store.CreatePairing("", time.Millisecond, false)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	link := pairLink(p.ID, p.Secret, nil, true)
	u, _ := url.Parse(link)
	cn := testNonce()
	_, ch := do(t, srv, "GET", "/api/device/pair/challenge?p="+p.ID+"&nonce="+cn, "", nil)
	if ch["proof"] == pairServerProof(store.PairSecretHash(u.Query().Get("s")), p.ID, cn, ch["server_nonce"].(string)) {
		t.Fatal("an expired pairing still proves itself")
	}
}

// A proof made with the wrong secret, or with a server nonce issued for
// something else, pairs nothing.
func TestPairingNeedsTheSecretAndAFreshServerNonce(t *testing.T) {
	srv := newDeviceTestServer(t)
	_, out := do(t, srv, "POST", "/api/devices/pair", fullTok, nil)
	u, _ := url.Parse(out["link"].(string))
	pid := u.Query().Get("p")
	cn := testNonce()
	_, ch := do(t, srv, "GET", "/api/device/pair/challenge?p="+pid+"&nonce="+cn, "", nil)
	sn := ch["server_nonce"].(string)
	wrong := store.PairSecretHash("not the secret")
	if w, _ := do(t, srv, "POST", "/api/device/pair", "", map[string]any{"p": pid, "nonce": cn, "server_nonce": sn, "proof": pairPhoneProof(wrong, pid, cn, sn, "", "")}); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d", w.Code)
	}
	right := store.PairSecretHash(u.Query().Get("s"))
	// The server nonce was spent by the failed attempt.
	if w, _ := do(t, srv, "POST", "/api/device/pair", "", map[string]any{"p": pid, "nonce": cn, "server_nonce": sn, "proof": pairPhoneProof(right, pid, cn, sn, "", "")}); w.Code != http.StatusUnauthorized {
		t.Fatalf("reused server nonce: %d", w.Code)
	}
}

// The challenge reveals nothing: a live pairing and a made-up id get the
// same shape of answer, and proofs differ every time (server nonce).
func TestPairChallengeIsNoOracle(t *testing.T) {
	srv := newDeviceTestServer(t)
	_, out := do(t, srv, "POST", "/api/devices/pair", fullTok, nil)
	u, _ := url.Parse(out["link"].(string))
	pid := u.Query().Get("p")
	cn := testNonce()
	_, a := do(t, srv, "GET", "/api/device/pair/challenge?p="+pid+"&nonce="+cn, "", nil)
	_, b := do(t, srv, "GET", "/api/device/pair/challenge?p="+pid+"&nonce="+cn, "", nil)
	_, c := do(t, srv, "GET", "/api/device/pair/challenge?p=00000000000000000000000000000000&nonce="+cn, "", nil)
	if a["proof"] == b["proof"] {
		t.Fatal("the same client nonce got the same proof twice: no server nonce mixed in")
	}
	if len(c) != len(a) || len(c["proof"].(string)) != len(a["proof"].(string)) {
		t.Fatalf("an unknown pairing id answers differently: %v vs %v", c, a)
	}
	if _, ok := a["proofs"]; ok {
		t.Fatal("the challenge lists proofs (reveals how many pairings are live)")
	}
	// Throttled per client.
	srv2 := newDeviceTestServer(t)
	for i := 0; i < pairChallengeLimit; i++ {
		doFrom(t, srv2, "100.64.0.66:1", "GET", "/api/device/pair/challenge?p=x&nonce="+cn, "", nil, nil)
	}
	if w, _ := doFrom(t, srv2, "100.64.0.66:1", "GET", "/api/device/pair/challenge?p=x&nonce="+cn, "", nil, nil); w.Code != http.StatusTooManyRequests {
		t.Fatalf("challenge %d from one address: %d, want 429", pairChallengeLimit+1, w.Code)
	}
	if w, _ := doFrom(t, srv2, "100.64.0.67:1", "GET", "/api/device/pair/challenge?p=x&nonce="+cn, "", nil, nil); w.Code != 200 {
		t.Fatalf("another address: %d", w.Code)
	}
}

// A typed code is accepted only over https (tailscale serve) or on the
// daemon's own machine.
func TestTypedCodeOnlyOverHTTPSOrLocally(t *testing.T) {
	srv := newDeviceTestServer(t)
	mint := func() string {
		_, out := do(t, srv, "POST", "/api/devices/pair", fullTok, nil)
		return out["code"].(string)
	}
	tsHTTPS := map[string]string{"X-Forwarded-For": "100.64.0.9", "X-Forwarded-Proto": "https", "Tailscale-User-Login": "op@example.com"}
	for _, c := range []struct {
		remote string
		header map[string]string
	}{
		{"192.0.2.10:5000", nil}, // LAN
		{"100.64.0.9:5000", nil}, // tailnet over http: not provably Tailscale
		{"127.0.0.1:5000", map[string]string{"X-Forwarded-For": "192.0.2.10"}},                                                                         // some other proxy
		{"127.0.0.1:5000", map[string]string{"Tailscale-User-Login": "op@example.com"}},                                                                // serve over http
		{"127.0.0.1:5000", map[string]string{"Tailscale-User-Login": "op@example.com", "X-Forwarded-Proto": "https", "Tailscale-Funnel-Request": "1"}}, // funnel
	} {
		if w, _ := doFrom(t, srv, c.remote, "POST", "/api/device/pair/code", "", map[string]any{"code": mint(), "nonce": testNonce()}, c.header); w.Code != http.StatusForbidden {
			t.Errorf("typed code from %s %v: %d, want 403", c.remote, c.header, w.Code)
		}
	}
	for _, c := range []struct {
		remote string
		header map[string]string
	}{
		{"127.0.0.1:5000", nil},
		{"127.0.0.1:5000", tsHTTPS},
	} {
		w, out := doFrom(t, srv, c.remote, "POST", "/api/device/pair/code", "", map[string]any{"code": mint(), "nonce": testNonce()}, c.header)
		if w.Code != 200 || out["sealed_key"] == nil {
			t.Errorf("typed code from %s %v: %d, want 200", c.remote, c.header, w.Code)
		}
	}
}

// A signed request cannot be replayed, altered or sent with a stale clock.
func TestSignedRequests(t *testing.T) {
	srv := newDeviceTestServer(t)
	_, cred, id := pair(t, srv)
	_, key, _ := parseCred(cred)

	send := func(r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		srv.httpSrv.Handler.ServeHTTP(w, r)
		return w
	}
	body := []byte(`{"points":[{"lat":1,"lon":1}]}`)
	req := func(method, path string, b []byte) *http.Request {
		r := httptest.NewRequest(method, path, bytes.NewReader(b))
		r.RemoteAddr = "100.64.0.50:1"
		return r
	}
	r := req("POST", "/api/device/location", body)
	signRequest(r, id, key, body, time.Now())
	hdr := r.Header.Clone()
	if w := send(r); w.Code != 200 {
		t.Fatalf("signed request: %d", w.Code)
	}
	// Replayed as is.
	r2 := req("POST", "/api/device/location", body)
	r2.Header = hdr.Clone()
	if w := send(r2); w.Code != http.StatusConflict {
		t.Fatalf("replay: %d, want 409", w.Code)
	}
	// Altered body, same headers (fresh nonce so it is not merely a replay).
	r3 := req("POST", "/api/device/location", []byte(`{"points":[{"lat":89,"lon":1}]}`))
	r3.Header = hdr.Clone()
	r3.Header.Set(hdrNonce, testNonce())
	if w := send(r3); w.Code != http.StatusUnauthorized || w.Header().Get(hdrSignature) != "" {
		t.Fatalf("altered request: %d (signed=%v), want an unsigned 401", w.Code, w.Header().Get(hdrSignature) != "")
	}
	// Stale clock: a signed 409 with the daemon's time.
	r4 := req("GET", "/api/device/me", nil)
	n4 := signRequest(r4, id, key, nil, time.Now().Add(-10*time.Minute))
	w4 := send(r4)
	if w4.Code != http.StatusConflict || !responseSigned(w4, key, n4) || !strings.Contains(w4.Body.String(), "server_time") {
		t.Fatalf("stale clock: %d %s", w4.Code, w4.Body)
	}
	// Another device's key.
	r5 := req("GET", "/api/device/me", nil)
	signRequest(r5, id, []byte("not the device key"), nil, time.Now())
	if w := send(r5); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong key: %d", w.Code)
	}
	// No bearer token is ever accepted for a device: there is none.
	if w, _ := do(t, srv, "GET", "/api/device/me", "kmxd_anything", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("a bearer device token: %d", w.Code)
	}
}

// A stream to a signed request is signed line by line.
func TestSignedStream(t *testing.T) {
	srv := newDeviceTestServer(t)
	_, cred, id := pair(t, srv)
	_, key, _ := parseCred(cred)
	srv.chatTurn = func(ctx context.Context, convID, msg string, _ ChatTurnOptions, sink func(ChatEvent)) (string, error) {
		sink(ChatEvent{Kind: "message", Text: "hello"})
		return "hello", nil
	}
	body := []byte(`{"message":"hi"}`)
	r := httptest.NewRequest("POST", "/api/chat/stream", bytes.NewReader(body))
	r.RemoteAddr = "100.64.0.50:1"
	nonce := signRequest(r, id, key, body, time.Now())
	w := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(w, r)
	if w.Header().Get(hdrSignature) != "lines" {
		t.Fatalf("stream not marked signed: %v", w.Header())
	}
	sc := bufio.NewScanner(strings.NewReader(w.Body.String()))
	var prev []byte
	seq, lines, ended := 0, 0, false
	for sc.Scan() {
		line := append([]byte{}, sc.Bytes()...)
		var m map[string]any
		_ = json.Unmarshal(line, &m)
		if m["kind"] == "end" {
			if ended || int(m["count"].(float64)) != seq || m["sig"] != hmacHex(key, endToSign(nonce, seq)) {
				t.Fatalf("bad end line %s", line)
			}
			ended = true
			continue
		}
		if m["kind"] == "sig" {
			if m["sig"] != hmacHex(key, lineToSign(nonce, seq, prev)) || int(m["seq"].(float64)) != seq {
				t.Fatalf("line %d: bad signature", seq)
			}
			seq++
			continue
		}
		prev = line
		lines++
	}
	if lines == 0 || seq != lines || !ended {
		t.Fatalf("%d lines, %d signatures, end signed: %v", lines, seq, ended)
	}
}

func TestLocationPostAndLatest(t *testing.T) {
	srv := newDeviceTestServer(t)
	_, token, _ := pair(t, srv)
	now := time.Now().UTC()
	body := map[string]any{"points": []map[string]any{
		{"lat": 12.9, "lon": 77.6, "accuracy_m": 40, "at": now.Add(-30 * time.Minute).Format(time.RFC3339)},
		{"lat": 13.0, "lon": 77.7, "accuracy_m": 25, "at": now.Format(time.RFC3339)},
		{"lat": 999, "lon": 0}, // invalid
		{"lat": 1, "lon": 1, "at": now.Add(time.Hour).Format(time.RFC3339)}, // future
	}}
	w, out := do(t, srv, "POST", "/api/device/location", token, body)
	if w.Code != 200 || out["stored"] != float64(2) || out["rejected"] != float64(2) {
		t.Fatalf("post: %d %v", w.Code, out)
	}
	_, out = do(t, srv, "GET", "/api/device/location/latest", token, nil)
	loc, _ := out["location"].(map[string]any)
	if loc == nil || loc["lat"] != 13.0 || loc["device"] == "test phone" || loc["device"] == "" {
		t.Fatalf("latest = %v", out)
	}
}
func TestPendingDeviceActionsExpireAndAreCapped(t *testing.T) {
	srv := newDeviceTestServer(t)
	_, token, _ := pair(t, srv)
	for i, id := range []string{"old", "a", "b"} {
		_ = srv.store.CreateDeviceAction(store.StoredDeviceAction{ID: id, AgentID: "x", Kind: "reminder", Payload: "{}"})
		at := time.Now().Add(time.Duration(i-3) * time.Minute)
		if id == "old" {
			at = time.Now().Add(-21 * 24 * time.Hour)
		}
		if _, err := srv.store.DB().Exec(`UPDATE device_actions SET created_at = ? WHERE id = ?`, at.UTC(), id); err != nil {
			t.Fatal(err)
		}
	}
	srv.cfg.API.Device.ActionsPerSync = 1
	_, out := do(t, srv, "GET", "/api/device/actions?status=pending", token, nil)
	acts, _ := out["actions"].([]any)
	if len(acts) != 1 || acts[0].(map[string]any)["id"] != "a" {
		t.Fatalf("pending = %v; want just 'a' (stale one expired, capped at 1, oldest first)", acts)
	}
	expired, _ := srv.store.ListDeviceActions("expired", 10)
	if len(expired) != 1 || expired[0].ID != "old" {
		t.Fatalf("expired = %+v", expired)
	}
}
func TestDeviceTokenIsRefusedOnToolRoutesAndAcceptedOnAppRoutes(t *testing.T) {
	srv := newDeviceTestServer(t)
	calls := withExecuteAgentToolSpy(t)
	_, token, _ := pair(t, srv)

	refused := []struct{ method, path string }{
		{"POST", "/api/tools/shell.exec"},
		{"GET", "/api/tools"},
		{"POST", "/api/jobs/x/run"},
		{"POST", "/api/loops/x/run"},
		{"PUT", "/api/access"},
		{"PUT", "/api/profile"},
		{"DELETE", "/api/memory/entries/x"},
		{"POST", "/api/browser/open"},
	}
	for _, rt := range refused {
		if w, _ := do(t, srv, rt.method, rt.path, token, map[string]any{}); w.Code != http.StatusForbidden {
			t.Errorf("%s %s with a device token: %d, want 403", rt.method, rt.path, w.Code)
		}
	}
	if *calls != 0 {
		t.Fatalf("a device token reached tool execution %d time(s)", *calls)
	}

	accepted := []struct{ method, path string }{
		{"GET", "/api/notifications"},
		{"GET", "/api/proposals"},
		{"GET", "/api/device/actions?status=pending"},
		{"GET", "/api/device/me"},
		{"GET", "/api/device/location/latest"},
		{"GET", "/api/memory/tree"},
	}
	for _, rt := range accepted {
		if w, _ := do(t, srv, rt.method, rt.path, token, nil); w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
			t.Errorf("%s %s with a device token: %d, want it accepted", rt.method, rt.path, w.Code)
		}
	}

	// The full token still works everywhere it did.
	if w, _ := do(t, srv, "GET", "/api/notifications", fullTok, nil); w.Code != 200 {
		t.Fatalf("full token on an app route: %d", w.Code)
	}
}
func TestRevokedDeviceTokenIsRefused(t *testing.T) {
	srv := newDeviceTestServer(t)
	_, token, id := pair(t, srv)
	if w, _ := do(t, srv, "GET", "/api/device/me", token, nil); w.Code != 200 {
		t.Fatalf("before revoke: %d", w.Code)
	}
	if w, _ := do(t, srv, "DELETE", "/api/devices/"+id, fullTok, nil); w.Code != 200 {
		t.Fatalf("revoke: %d", w.Code)
	}
	if w, _ := do(t, srv, "GET", "/api/device/me", token, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("after revoke: %d, want 401", w.Code)
	}
}
