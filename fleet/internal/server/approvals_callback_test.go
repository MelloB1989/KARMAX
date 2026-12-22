package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
)

// The fake's callback: approval 7's token is good once; like the daemon, an approval that is not there is no answer.
func (f *fake) ApprovalCallback(id int64, bearer string, body []byte, _ time.Time) error {
	switch {
	case id != 7:
		return fmt.Errorf("%w: no approval %d", daemon.ErrNoTask, id)
	case bearer != "cb-token":
		return fmt.Errorf("%w: not this approval's callback", daemon.ErrForbidden)
	}
	f.calls = append(f.calls, "callback "+string(body))
	if len(f.calls) > 1 {
		return fmt.Errorf("%w: approval 7 is approved, not pending", daemon.ErrConflict)
	}
	return nil
}

func (f *fake) CallbackListen() string { return "api" }

// callbackOn posts KARMAX's answer as it arrives on a listener, from an address.
func callbackOn(h http.Handler, listener, addr, path, auth string) int {
	req := httptest.NewRequest("POST", path, strings.NewReader(`{"id":"ask-1","state":"decided","decision":"approve"}`))
	if listener != "" {
		req = req.WithContext(OnListener(context.Background(), listener))
	}
	req.RemoteAddr = addr
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

// KARMAX's callback needs no fleet token, only the approval's own; a missing one is 401, a wrong one 403 whether or
// not the approval is there.
func TestAnApprovalCallbackIsCheckedByItsOwnToken(t *testing.T) {
	t.Parallel()
	f, h := setup(t)
	for i, c := range []struct {
		path, auth string
		want       int
	}{
		{"/v1/approvals/7/callback", "", 401},
		{"/v1/approvals/7/callback", "full", 403},
		{"/v1/approvals/9/callback", "full", 403},
		{"/v1/approvals/9/callback", "cb-token", 403},
		{"/v1/approvals/x/callback", "cb-token", 400},
		{"/v1/approvals/7/callback", "cb-token", 200},
		{"/v1/approvals/7/callback", "cb-token", 409},
	} {
		addr := fmt.Sprintf("192.0.2.%d:4000", i+1) // each its own address: no rate limit here
		if got := callbackOn(h, "api", addr, c.path, c.auth); got != c.want {
			t.Errorf("%s with %q: %d, want %d", c.path, c.auth, got, c.want)
		}
	}
	if len(f.calls) != 2 || !strings.Contains(f.calls[0], `"decision":"approve"`) {
		t.Fatalf("calls: %v", f.calls)
	}
}

// The callback is taken on the listener KARMAX reaches only: not on another, nor on a request that came on none.
func TestAnApprovalCallbackIsOnItsListenerOnly(t *testing.T) {
	t.Parallel()
	f, h := setup(t)
	for _, l := range []string{"", "relay", "tailnet"} {
		if got := callbackOn(h, l, "192.0.2.1:4000", "/v1/approvals/7/callback", "cb-token"); got != 404 {
			t.Errorf("on listener %q: %d, want 404", l, got)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("a callback ran off its listener: %v", f.calls)
	}
}

// Ten tries a minute at one approval from an address; the eleventh is refused before its token is looked at, while
// the same address still answers another approval (KARMAX answers many from one).
func TestAnApprovalCallbackIsRateLimitedPerApproval(t *testing.T) {
	t.Parallel()
	f, h := setup(t)
	for i := range 10 {
		if got := callbackOn(h, "api", "192.0.2.5:4000", "/v1/approvals/9/callback", "guess"); got != 403 {
			t.Fatalf("guess %d: %d", i, got)
		}
	}
	for _, c := range []struct {
		addr, path string
		want       int
	}{
		{"192.0.2.5:4001", "/v1/approvals/9/callback", 429},
		{"192.0.2.6:4000", "/v1/approvals/9/callback", 403}, // another address: its own count
		{"192.0.2.5:4000", "/v1/approvals/7/callback", 200}, // another approval from the same address
	} {
		if got := callbackOn(h, "api", c.addr, c.path, "cb-token"); got != c.want {
			t.Errorf("%s from %s: %d, want %d", c.path, c.addr, got, c.want)
		}
	}
	if len(f.calls) != 1 {
		t.Fatalf("calls: %v", f.calls)
	}
}

// An address spreading guesses over many approvals is held to 120 a minute in all.
func TestAnApprovalCallbackIsRateLimitedPerAddressToo(t *testing.T) {
	t.Parallel()
	l := newCallbackLimit()
	now := time.Now()
	for i := range 120 {
		if !l.allow(int64(i), "192.0.2.5", now) {
			t.Fatalf("try %d refused", i)
		}
	}
	if l.allow(1000, "192.0.2.5", now) {
		t.Fatal("the 121st try from one address was let through")
	}
	if !l.allow(1000, "192.0.2.6", now) || !l.allow(1000, "192.0.2.5", now.Add(time.Minute)) {
		t.Fatal("another address, or the next minute, was refused")
	}
}

// A project's gates are decided only by a caller verified as the operator; any by in the body is ignored, and a
// lead's token decides nothing.
func TestOnlyTheOperatorsIdentityReachesADecision(t *testing.T) {
	t.Parallel()
	f := &fake{}
	h := Handler(f, Tokens{Full: "full", Relay: "relay", Operator: "op-token",
		Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
	for _, c := range []struct {
		token string
		code  int
		call  string
	}{
		{"full", 200, `decide 1 by="operator" operator=false`},
		{"op-token", 200, `decide 1 by="operator" operator=true`},
		{"lead-token", 403, ""},
		{"relay", 403, ""},
	} {
		f.calls = nil
		rec := do(t, h, "POST", "/v1/approvals/1/approve", c.token, `{"by":"operator"}`)
		if rec.Code != c.code {
			t.Errorf("%s: %d %s", c.token, rec.Code, rec.Body)
		}
		if got := strings.Join(f.calls, ";"); got != c.call {
			t.Errorf("%s decided as %q, want %q", c.token, got, c.call)
		}
	}
}

// An approval's code goes through to fleetd, which checks it.
func TestTheApprovalCodeReachesFleetd(t *testing.T) {
	t.Parallel()
	f := &fake{}
	h := Handler(f, Tokens{Full: "full", Relay: "relay", Operator: "op-token"}, nil)
	if rec := do(t, h, "POST", "/v1/approvals/1/approve", "op-token", `{"code":" 123456 "}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := strings.Join(f.calls, ";"); got != `decide 1 by="operator" operator=true;code 123456` {
		t.Fatalf("calls: %s", got)
	}
}

// A lead's token reads, runs tasks and queues merges as its lead; it never decides, nor reaches secrets or the gateway.
func TestALeadTokenIsScopedToItsLead(t *testing.T) {
	t.Parallel()
	f := &fake{}
	h := Handler(f, Tokens{Full: "full", Relay: "relay", Operator: "op-token",
		Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
	rec := do(t, h, "GET", "/v1/whoami", "lead-token", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"scope":"lead"`) || !strings.Contains(rec.Body.String(), `"name":"lead-shop"`) {
		t.Fatalf("whoami: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "GET", "/v1/whoami", "op-token", ""); !strings.Contains(rec.Body.String(), `"scope":"operator"`) {
		t.Fatalf("the operator's whoami: %s", rec.Body)
	}
	if rec := do(t, h, "GET", "/v1/status", "lead-token", ""); rec.Code != 200 {
		t.Errorf("status: %d", rec.Code)
	}
	f.calls = nil
	if rec := do(t, h, "POST", "/v1/tell", "lead-token", `{"from":"operator","to":"agent-03","text":"hi"}`); rec.Code != 200 {
		t.Errorf("tell: %d %s", rec.Code, rec.Body)
	}
	if !slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "tell lead-shop agent-03") }) {
		t.Errorf("a lead spoke as another: %v", f.calls)
	}
	for _, route := range []string{"POST /v1/approvals/1/approve", "POST /v1/approvals/1/deny", "GET /v1/approvals", "POST /v1/secrets",
		"GET /v1/secrets", "POST /v1/rotate", "POST /v1/karmax/call", "GET /v1/karmax/tools", "POST /v1/restore"} {
		method, path, _ := strings.Cut(route, " ")
		if rec := do(t, h, method, path, "lead-token", `{"reason":"x"}`); rec.Code != 403 {
			t.Errorf("a lead's %s: %d", route, rec.Code)
		}
	}
}
