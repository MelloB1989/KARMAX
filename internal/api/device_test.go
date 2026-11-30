package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// These go through the real mux (srv.httpSrv.Handler), so they also check
// which wrapper each route was registered with.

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

func do(t *testing.T, srv *Server, method, path, token string, body any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	r := httptest.NewRequest(method, path, rd)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	srv.httpSrv.Handler.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

// pair runs the whole flow: the operator mints a code, the phone redeems it.
func pair(t *testing.T, srv *Server) (code, token, id string) {
	t.Helper()
	w, out := do(t, srv, "POST", "/api/devices/pair", fullTok, map[string]any{"name": "test phone"})
	if w.Code != 200 {
		t.Fatalf("mint code: %d %s", w.Code, w.Body)
	}
	code, _ = out["code"].(string)
	w, out = do(t, srv, "POST", "/api/device/pair", "", map[string]any{"code": code, "platform": "ios"})
	if w.Code != 200 {
		t.Fatalf("redeem: %d %s", w.Code, w.Body)
	}
	token, _ = out["token"].(string)
	id, _ = out["device"].(map[string]any)["id"].(string)
	return code, token, id
}

func TestPairingCodeIsSingleUseAndHandsOutTailnetURLs(t *testing.T) {
	srv := newDeviceTestServer(t)
	w, out := do(t, srv, "POST", "/api/devices/pair", fullTok, map[string]any{"name": "p"})
	if w.Code != 200 {
		t.Fatalf("mint: %d", w.Code)
	}
	urls, _ := out["urls"].([]any)
	var sawTailnet, sawMagic bool
	for _, u := range urls {
		sawTailnet = sawTailnet || u == "http://100.64.0.7:0"
		sawMagic = sawMagic || u == "http://pc2.tailnet-example.ts.net:0"
	}
	if !sawTailnet || !sawMagic {
		t.Fatalf("pairing urls %v lack the tailnet address or MagicDNS name", urls)
	}
	code := out["code"].(string)
	if w, _ := do(t, srv, "POST", "/api/device/pair", "", map[string]any{"code": code}); w.Code != 200 {
		t.Fatalf("first redeem: %d", w.Code)
	}
	if w, _ := do(t, srv, "POST", "/api/device/pair", "", map[string]any{"code": code}); w.Code != http.StatusUnauthorized {
		t.Fatalf("second redeem: %d, want 401", w.Code)
	}
}

func TestPairingCodeExpires(t *testing.T) {
	srv := newDeviceTestServer(t)
	code, _, err := srv.store.CreatePairCode("", time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if w, _ := do(t, srv, "POST", "/api/device/pair", "", map[string]any{"code": code}); w.Code != http.StatusUnauthorized {
		t.Fatalf("expired code: %d, want 401", w.Code)
	}
}

func TestPairingIsRateLimitedOnFailures(t *testing.T) {
	srv := newDeviceTestServer(t)
	for i := 0; i < pairFailureLimit; i++ {
		do(t, srv, "POST", "/api/device/pair", "", map[string]any{"code": "WRONGCODE"})
	}
	if w, _ := do(t, srv, "POST", "/api/device/pair", "", map[string]any{"code": "WRONGCODE"}); w.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures: %d, want 429", pairFailureLimit, w.Code)
	}
}

func TestOnlyTheFullTokenMintsCodes(t *testing.T) {
	srv := newScopeTestServer(t, fullTok, "browser-secret")
	_, token, _ := pair(t, srv)
	for _, tok := range []string{token, "browser-secret", ""} {
		if w, _ := do(t, srv, "POST", "/api/devices/pair", tok, nil); w.Code == 200 {
			t.Fatalf("token %q minted a pairing code", tok)
		}
		if w, _ := do(t, srv, "GET", "/api/devices", tok, nil); w.Code == 200 {
			t.Fatalf("token %q listed devices", tok)
		}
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
