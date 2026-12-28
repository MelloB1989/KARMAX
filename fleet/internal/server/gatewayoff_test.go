package server

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
)

// karmax: {gateway: false}: nobody gets a tool, and KARMAX is not asked.
func TestWithTheGatewayOffNobodyGetsATool(t *testing.T) {
	t.Parallel()
	g := gatewaySetup(t)
	off := false
	g.cfg.Karmax.Gateway = &off
	tokens := Tokens{Full: "full", Relay: "relay", Operator: "op-token"}
	h := Handler(g.fleet, tokens, nil)
	dev := newMemberRig(t, memberGroups)
	dev.api = Handler(WithAccess(g.fleet, dev.g), tokens, nil)
	dev.h = rigListener(dev)
	for name, c := range map[string]struct {
		do    func(method, path, body string) *httptest.ResponseRecorder
		other bool // refused by the scope, as before
	}{
		"an agent on the operator's task": {do: func(m, p, b string) *httptest.ResponseRecorder { return agentDo(t, h, m, p, "agent-03", b) }},
		"an agent on a guest's task":      {do: func(m, p, b string) *httptest.ResponseRecorder { return agentDo(t, h, m, p, "agent-05", b) }},
		"an agent without a task":         {do: func(m, p, b string) *httptest.ResponseRecorder { return agentDo(t, h, m, p, "agent-07", b) }},
		"a session": {do: func(m, p, b string) *httptest.ResponseRecorder {
			return do(t, h, m, p, "full", strings.Replace(b, "{", `{"from":"cc-0a1b2c3d",`, 1))
		}},
		"the operator":       {do: func(m, p, b string) *httptest.ResponseRecorder { return do(t, h, m, p, "full", b) }},
		"the operator token": {do: func(m, p, b string) *httptest.ResponseRecorder { return do(t, h, m, p, "op-token", b) }},
		"an admin device":    {do: func(m, p, b string) *httptest.ResponseRecorder { return tdo(t, g.tail, m, p, opIP, "", b) }},
		"a developer":        {do: func(m, p, b string) *httptest.ResponseRecorder { return dev.do(adaIP, m, p, b) }, other: true},
	} {
		for _, r := range []struct{ method, path, body string }{
			{"GET", "/v1/karmax/tools", ""},
			{"POST", "/v1/karmax/call", `{"tool":"google.mail.search","args":{},"reason":"x"}`},
			{"POST", "/v1/karmax/call", `{"tool":"google.mail.send","args":{},"reason":"x"}`},
			{"POST", "/v1/karmax/call", `{"tool":"1Password.Item_get","args":{},"reason":"x"}`},
			{"POST", "/v1/karmax/call", `{"tool":"_x.list","args":{},"reason":"x"}`},
			{"POST", "/v1/karmax/call", `{}`},
		} {
			rec := c.do(r.method, r.path, r.body)
			if rec.Code != 403 || !c.other && !strings.Contains(rec.Body.String(), "KARMAX's tools are switched off in this fleet") {
				t.Errorf("%s: %s %s %s: %d %s", name, r.method, r.path, r.body, rec.Code, rec.Body)
			}
		}
	}
	g.karmax.mu.Lock()
	asked := len(g.karmax.auth)
	g.karmax.mu.Unlock()
	if asked != 0 {
		t.Errorf("KARMAX was asked %d times", asked)
	}
	if all, err := g.fleet.Approvals("", 10); err != nil || len(all) != 0 {
		t.Errorf("approvals: %+v, %v", all, err)
	}
	if m := g.orch.messages(); len(m) != 0 {
		t.Errorf("the orchestrator was told %q", m)
	}
}

// A write that was approved before the switch does not run after it.
func TestAWaitingWriteDoesNotRunOnceTheGatewayIsOff(t *testing.T) {
	t.Parallel()
	g := gatewaySetup(t)
	rec := agentDo(t, g.h, "POST", "/v1/karmax/call", "agent-03", `{"tool":"google.mail.send","args":{},"reason":"x"}`)
	a := decode[daemon.CallReply](t, rec).Approval
	if a == nil {
		t.Fatalf("no approval: %d %s", rec.Code, rec.Body)
	}
	if _, err := g.fleet.Decide(a.ID, "karmax", true, true, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	off := false
	g.cfg.Karmax.Gateway = &off
	if rec := agentDo(t, g.h, "GET", "/v1/approvals/"+itoa(a.ID)+"?wait=1s", "agent-03", ""); rec.Code != 403 || !strings.Contains(rec.Body.String(), "switched off") {
		t.Errorf("the wait: %d %s", rec.Code, rec.Body)
	}
	if n := g.karmax.called(); len(n) != 0 {
		t.Errorf("it ran: %q", n)
	}
}

func TestWhoamiSaysThatTheGatewayIsOff(t *testing.T) {
	t.Parallel()
	g := gatewaySetup(t)
	for _, on := range []bool{true, false} {
		g.cfg.Karmax.Gateway = &on
		for who, rec := range map[string]*httptest.ResponseRecorder{
			"full": do(t, g.h, "GET", "/v1/whoami", "full", ""), "agent": agentDo(t, g.h, "GET", "/v1/whoami", "agent-03", ""),
		} {
			if got := decode[map[string]string](t, rec); (got["karmax"] == "off") == on {
				t.Errorf("%s, gateway %v: %v", who, on, got)
			}
		}
	}
}
