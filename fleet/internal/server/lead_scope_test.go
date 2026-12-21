package server

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A relay tell proves its sender with the agent's key: without one it is refused, and with one it is that agent's.
func TestARelayTellNeedsTheAgentsKey(t *testing.T) {
	f, h := setup(t)
	for _, c := range []struct {
		name, agent, body string
		want              int
	}{
		{"no key, a name", "", `{"from":"agent-05","to":"agent-03","text":"forged"}`, 403},
		{"no key, no name", "", `{"to":"agent-03","text":"anonymous"}`, 403},
		{"its key", "agent-05", `{"to":"agent-03","text":"hi"}`, 200},
		{"its key, its name", "agent-05", `{"from":"agent-05","to":"agent-03","text":"again"}`, 200},
		{"its key, another name", "agent-05", `{"from":"agent-03","to":"operator","text":"forged"}`, 403},
	} {
		req := newReq("POST", "/v1/tell", "relay", c.body)
		if c.agent != "" {
			req = asAgent(req, c.agent)
		}
		if resp := serve(h, req); resp.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", c.name, resp.StatusCode, c.want)
		}
	}
	if got := strings.Join(f.calls, "|"); got != "tell agent-05 agent-03 hi|tell agent-05 agent-03 again" {
		t.Fatalf("calls = %s", got)
	}
}

// leadFake has tasks of a lead's own, another project's, the operator's and fleetd's (a merge review).
type leadFake struct{ *fake }

func (f leadFake) TaskAgent(task string) (*ledger.Task, error) {
	by := map[string]string{"T-own": "lead-shop", "T-moved": "lead-shop", "T-web": "lead-web", "T-review": "fleetd"}[task]
	if by == "" {
		return f.fake.TaskAgent(task)
	}
	return &ledger.Task{ID: task, Agent: "agent-03", Assigner: by}, nil
}

func (f leadFake) TaskProject(task string) (string, bool) {
	switch task {
	case "T-own", "T-review":
		return "shop", true
	case "T-moved", "T-web":
		return "web", true
	}
	return "", false
}

func leadHandler() (*fake, Tokens) {
	return &fake{}, Tokens{Full: "full", Relay: "relay",
		Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}
}

// A lead's token reaches only tasks its lead gave in its project: not the operator's, another project's, nor fleetd's
// merge reviews. The full token reaches them all.
func TestALeadReachesOnlyItsOwnTasks(t *testing.T) {
	f, tok := leadHandler()
	h := Handler(leadFake{f}, tok, nil)
	routes := []struct{ method, path, body string }{
		{"GET", "/v1/tasks/%s", ""},
		{"POST", "/v1/tasks/%s/followup", `{"text":"go on"}`},
		{"POST", "/v1/tasks/%s/cancel", `{"reason":"x"}`},
		{"POST", "/v1/tasks/%s/brief", `{"brief":"b"}`},
		{"POST", "/v1/tasks/%s/answer", `{"text":"yes"}`},
		{"GET", "/v1/wait?timeout=1ms&task=%s", ""},
	}
	for _, c := range []struct {
		token, task string
		want        int
	}{
		{"lead-token", "T-own", 200},
		{"lead-token", "T-review", 403},
		{"lead-token", "T-web", 403},
		{"lead-token", "T-moved", 403},
		{"lead-token", "T1", 403},
		{"lead-token", "T-missing", 404},
		{"full", "T-review", 200},
		{"full", "T-web", 200},
	} {
		for _, r := range routes {
			path := strings.Replace(r.path, "%s", c.task, 1)
			if rec := do(t, h, r.method, path, c.token, r.body); rec.Code != c.want {
				t.Errorf("%s %s as %s: %d (%s), want %d", r.method, path, c.token, rec.Code, strings.TrimSpace(rec.Body.String()), c.want)
			}
		}
	}
	// By agent alone a wait is the operator's inbox: not a lead's.
	if rec := do(t, h, "GET", "/v1/wait?timeout=1ms&agent=agent-03", "lead-token", ""); rec.Code != 403 {
		t.Errorf("a lead's wait by agent: %d", rec.Code)
	}
}

// A lead's lists are its own: its tasks, its inbox.
func TestALeadsListsAreItsOwn(t *testing.T) {
	f, tok := leadHandler()
	h := Handler(f, tok, nil)
	for _, path := range []string{"/v1/tasks", "/v1/inbox", "/v1/inbox?to=operator"} {
		if rec := do(t, h, "GET", path, "lead-token", ""); rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	if got := strings.Join(f.calls, "|"); got != `tasks open=false agent="" n=0 by=lead-shop|inbox lead-shop|inbox lead-shop` {
		t.Fatalf("calls = %s", got)
	}
}

// A lead's runs are never admin work: only the operator's side's are.
func TestALeadsRunIsNotAdminWork(t *testing.T) {
	f, tok := leadHandler()
	h := Handler(f, tok, nil)
	for _, c := range []struct {
		token string
		admin bool
	}{{"lead-token", false}, {"full", true}} {
		f.runs = nil
		if rec := do(t, h, "POST", "/v1/run", c.token, `{"brief":"x"}`); rec.Code != 200 {
			t.Fatalf("%s: %d %s", c.token, rec.Code, rec.Body)
		}
		if len(f.runs) != 1 || f.runs[0].AdminWork != c.admin {
			t.Errorf("%s: runs %+v, want admin work %v", c.token, f.runs, c.admin)
		}
	}
}

// fleetd keeps the operator's token as its sha256 only; the token itself still proves the operator.
func TestTheOperatorTokenIsCheckedByItsHash(t *testing.T) {
	for _, c := range []struct {
		name, hash, token, scope string
		code                     int
	}{
		{"the token", TokenSHA256("op-token"), "op-token", "operator", 200},
		{"an upper-case hash", strings.ToUpper(TokenSHA256("op-token")), "op-token", "operator", 200},
		{"another token", TokenSHA256("op-token"), "op-tokem", "", 401},
		{"the hash itself", TokenSHA256("op-token"), TokenSHA256("op-token"), "", 401},
		{"no hash kept", "", "op-token", "", 401},
	} {
		h := Handler(&fake{}, Tokens{Full: "full", Relay: "relay", OperatorSHA256: c.hash}, nil)
		rec := do(t, h, "GET", "/v1/whoami", c.token, "")
		if rec.Code != c.code || c.scope != "" && !strings.Contains(rec.Body.String(), `"scope":"`+c.scope+`"`) {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
	}
}
