package server

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A relay tell proves its sender with the agent's key: without one it is refused, and with one it is that agent's.
func TestARelayTellNeedsTheAgentsKey(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
		{"lead-token", "T-missing", 403},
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

// Who says that a task does a plan task's work is the lead of the token, not a name it gives.
func TestALeadTakesATaskForItsOwnPlan(t *testing.T) {
	t.Parallel()
	f := newSightFake()
	h := Handler(WithKarmaxNotes(f, ""), Tokens{Full: "full", Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
	for project, code := range map[string]int{"shop": 200, "web": 403} {
		f.calls = nil
		rec := do(t, h, "POST", "/v1/projects/"+project+"/task", "lead-token", `{"task":"cart","by":"T9","from":"operator"}`)
		if rec.Code != code || (code == 200) != slices.Equal(f.calls, []string{"take shop cart by T9 from lead-shop"}) {
			t.Errorf("%s: %d %s %q", project, rec.Code, rec.Body, f.calls)
		}
	}
}

// readFake hears what a lead read back.
type readFake struct {
	leadFake
	read *[]string
}

func (f readFake) LeadRead(project, task string, _ []ledger.Relay) {
	*f.read = append(*f.read, project+" "+task)
}

// A task that its lead reads back is noted as read; anybody else's look is not.
func TestALeadsResultIsNotedAsRead(t *testing.T) {
	t.Parallel()
	f, tok := leadHandler()
	var read []string
	h := Handler(WithKarmaxNotes(WithSkills(readFake{leadFake{f}, &read}, nil), ""), tok, nil) // as fleetd wraps it
	for _, c := range [][2]string{{"full", "T-own"}, {"lead-token", "T-web"}, {"lead-token", "T-own"}} {
		do(t, h, "GET", "/v1/tasks/"+c[1], c[0], "")
	}
	if !slices.Equal(read, []string{"shop T-own"}) {
		t.Errorf("read %q", read)
	}
}

// A lead's lists are its own: its tasks, its inbox.
func TestALeadsListsAreItsOwn(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// Every operator-only route refuses a lead's token, whatever the body: approvals of any kind, secrets, projects, repo
// trust, model overrides, access, views, the skills library (its own project's too), desk, files and the fleet itself.
func TestALeadIsRefusedEveryOperatorRoute(t *testing.T) {
	t.Parallel()
	f, tok := leadHandler()
	h := Handler(f, tok, nil)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/v1/approvals/1/approve", `{"by":"operator"}`},  // a KARMAX write
		{"POST", "/v1/approvals/2/approve", `{}`},                 // a view run
		{"POST", "/v1/approvals/3/deny", `{"reason":"x"}`},        // a merge gate
		{"POST", "/v1/approvals/4/approve", `{"by":"lead-shop"}`}, // a plan or spec gate
		{"GET", "/v1/approvals", ""},
		{"POST", "/v1/secrets", `{"name":"x","value":"eA=="}`},
		{"GET", "/v1/secrets", ""},
		{"POST", "/v1/secrets/x/grant", `{"project":"shop"}`},
		{"POST", "/v1/secrets/x/revoke", `{"project":"shop"}`},
		{"DELETE", "/v1/secrets/x", ""},
		{"GET", "/v1/secrets/audit", ""},
		{"POST", "/v1/projects", `{"id":"shop2","repo":"shop"}`},
		{"GET", "/v1/repos", ""},
		{"GET", "/v1/repos/config", ""},
		{"POST", "/v1/repos/trust", `{"repo":"shop"}`},
		{"POST", "/v1/agents/agent-03/model", `{"model":"opus"}`},
		{"GET", "/v1/access", ""},
		{"POST", "/v1/access", `{"op":"lend","device":"d","agent":"agent-03"}`},
		{"POST", "/v1/views/run", `{"project":"shop","name":"v"}`},
		{"GET", "/v1/views", ""},
		{"GET", "/v1/views/shop/v/data", ""},
		{"GET", "/v1/projects/shop/skills", ""},
		{"POST", "/v1/projects/shop/skills", `{}`},
		{"DELETE", "/v1/projects/shop/skills/postgres", ""},
		{"POST", "/v1/merges/cancel", `{"project":"shop","task":"T-own"}`},
		{"GET", "/v1/karmax/notes", ""},
		{"POST", "/v1/karmax/call", `{"tool":"x"}`},
		{"GET", "/v1/karmax/tools", ""},
		{"POST", "/v1/karmax/ask", `{"text":"x"}`},
		{"GET", "/v1/memory/recall?q=x", ""},
		{"POST", "/v1/memory/suggest", `{"text":"x"}`},
		{"POST", "/v1/rotate", `{"agent":"agent-03"}`},
		{"POST", "/v1/enable", `{"agent":"agent-03"}`},
		{"POST", "/v1/restore", `{"archive":"a/b"}`},
		{"POST", "/v1/cleanup", `{}`},
		{"POST", "/v1/up", `{}`},
		{"POST", "/v1/down", `{}`},
		{"POST", "/v1/render", `{}`},
		{"POST", "/v1/prompt", `{"text":"x"}`},
		{"GET", "/v1/archives/agent-03/x", ""},
		{"DELETE", "/v1/archives", ""},
		{"GET", "/v1/desk", ""},
		{"POST", "/v1/desk", `{"dir":"~"}`},
		{"GET", "/v1/desk/file?path=x", ""},
		{"GET", "/v1/files?path=/", ""},
		{"GET", "/v1/files/read?path=/etc/hostname", ""},
		{"GET", "/v1/agents/agent-03/files?path=/work", ""},
		{"PUT", "/v1/agents/agent-03/files?path=/work", ""},
		{"POST", "/v1/agents/agent-03/rsh", ""},
		{"GET", "/v1/term/agent-03", ""},
		{"GET", "/v1/aws", ""},
	} {
		f.calls = nil
		if rec := do(t, h, c.method, c.path, "lead-token", c.body); rec.Code != 403 {
			t.Errorf("a lead's %s %s: %d %s", c.method, c.path, rec.Code, strings.TrimSpace(rec.Body.String()))
		}
		if len(f.calls) != 0 {
			t.Errorf("a lead's %s %s reached fleetd: %v", c.method, c.path, f.calls)
		}
	}
}

// What a lead's token may reach at all, from the API's index: a new route is the operator's until it is listed here.
func TestALeadsRoutesAreThese(t *testing.T) {
	t.Parallel()
	_, h := setup(t)
	var idx []Route
	if err := json.Unmarshal(do(t, h, "GET", "/v1", "full", "").Body.Bytes(), &idx); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range idx {
		var sc []scope
		for _, s := range r.Scopes {
			sc = append(sc, scope(s))
		}
		m, _, _ := strings.Cut(r.Route, " ")
		if leadMay(m, r.Route, sc) {
			got = append(got, r.Route)
		}
	}
	want := []string{
		"GET /v1", "GET /v1/whoami", "GET /v1/status", "POST /v1/tell", "POST /v1/assign", "POST /v1/run", "GET /v1/pick", "POST /v1/done",
		"POST /v1/tasks/{id}/followup", "POST /v1/tasks/{id}/cancel", "POST /v1/tasks/{id}/answer", "POST /v1/tasks/{id}/brief",
		"GET /v1/agents/{agent}/model", "GET /v1/inbox", "GET /v1/wait", "GET /v1/tasks/{id}", "GET /v1/guide", "GET /v1/events",
		"GET /v1/usage", "GET /v1/history", "GET /v1/quota", "GET /v1/requests", "GET /v1/requests/{id}", "POST /v1/requests", "POST /v1/requests/{id}/withdraw", "POST /v1/requests/{id}/change", "GET /v1/tasks", "GET /v1/activity", "GET /v1/today", "GET /v1/peek",
		"GET /v1/archives", "GET /v1/watch", "GET /v1/screens", "GET /v1/skills", "GET /v1/skills/{name}",
		"GET /v1/projects", "GET /v1/projects/{id}", "GET /v1/projects/{id}/time", "POST /v1/projects/{id}/import", "POST /v1/projects/{id}/dispatch", "POST /v1/projects/{id}/task",
		"GET /v1/threads", "POST /v1/threads", "POST /v1/block", "POST /v1/park", "GET /v1/jobs", "POST /v1/jobs",
		"GET /v1/jobs/{id}", "POST /v1/jobs/{id}/cancel", "GET /v1/artifacts", "GET /v1/merges", "POST /v1/merges",
		"GET /v1/jobs/{id}/log", "GET /v1/diff", "GET /v1/diff/timeline", "GET /v1/views/file",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("a lead may:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A lead names no project but its own: a run's library, a plan's import or dispatch, a merge, a view's file.
func TestALeadReachesItsOwnProjectOnly(t *testing.T) {
	t.Parallel()
	f, tok := leadHandler()
	h := Handler(f, tok, nil)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/v1/run", `{"brief":"x","project":"web","skills":["go-service"]}`},
		{"POST", "/v1/projects/web/import", `{}`},
		{"POST", "/v1/projects/web/dispatch", `{"task":"t1"}`},
		{"POST", "/v1/projects/web/task", `{"task":"t1","by":"T-web"}`},
		{"POST", "/v1/merges", `{"project":"web","task":"T-web"}`},
		{"GET", "/v1/views/file?project=web&path=views/x.yaml", ""},
	} {
		f.calls = nil
		if rec := do(t, h, c.method, c.path, "lead-token", c.body); rec.Code != 403 {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, strings.TrimSpace(rec.Body.String()))
		}
		if len(f.calls) != 0 {
			t.Errorf("%s %s reached fleetd: %v", c.method, c.path, f.calls)
		}
	}
	// Its own project's library goes through, to the daemon's check (mayUseLibrary).
	f.runs = nil
	if rec := do(t, h, "POST", "/v1/run", "lead-token", `{"brief":"x","project":"shop","skills":["postgres"]}`); rec.Code != 200 ||
		len(f.runs) != 1 || f.runs[0].Project != "shop" || f.runs[0].From != "lead-shop" || f.runs[0].AdminWork {
		t.Fatalf("its own: %d %s %+v", rec.Code, rec.Body, f.runs)
	}
}

// Who decides an approval is who the request proved, never a by in the body: the operator's token and an admin device
// decide as the operator (operator=true, which a project gate needs); the full token names nobody, which fleetd
// records as the orchestrator, and is no verified operator; a lead, an agent, the console and a guest decide nothing.
func TestADecisionIsMadeAsTheProvenIdentity(t *testing.T) {
	t.Parallel()
	f := &fake{}
	h := Handler(f, Tokens{Full: "full", Relay: "relay", Console: "console", OperatorSHA256: TokenSHA256("op-token"),
		Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
	for _, c := range []struct {
		name, token, agent, body string
		code                     int
		call                     string
	}{
		{"the full token", "full", "", `{"reason":"r"}`, 200, `decide 1 by="" operator=false`},
		{"the full token, a by", "full", "", `{"by":"karmax","reason":"r"}`, 200, `decide 1 by="" operator=false`},
		{"the operator's token", "op-token", "", `{"by":"lead-shop","reason":"r"}`, 200, `decide 1 by="operator" operator=true`},
		{"a lead", "lead-token", "", `{"by":"operator","reason":"r"}`, 403, ""},
		{"an agent", "relay", "agent-03", `{"by":"operator","reason":"r"}`, 403, ""},
		{"the relay token", "relay", "", `{"by":"operator","reason":"r"}`, 403, ""},
		{"the console", "console", "", `{"by":"operator","reason":"r"}`, 403, ""},
	} {
		for _, verb := range []string{"approve", "deny"} {
			f.calls = nil
			req := newReq("POST", "/v1/approvals/1/"+verb, c.token, c.body)
			if c.agent != "" {
				req = asAgent(req, c.agent)
			}
			if resp := serve(h, req); resp.StatusCode != c.code {
				t.Errorf("%s %s: %d", c.name, verb, resp.StatusCode)
			}
			if got := strings.Join(f.calls, ";"); got != c.call {
				t.Errorf("%s %s decided as %q, want %q", c.name, verb, got, c.call)
			}
		}
	}
	// On the tailnet: an admin device decides as its login, verified; a guest decides nothing.
	tf, th, _ := tailnetSetup(t)
	for _, c := range []struct {
		ip, token string
		code      int
		call      string
	}{
		{opIP, "", 200, `decide 1 by="op@example.com" operator=true`},
		{ramIP, "full", 403, ""}, // a guest's device: a token it sends is ignored
		{friendIP, "", 403, ""},
	} {
		tf.calls = nil
		if rec := tdo(t, th, "POST", "/v1/approvals/1/approve", c.ip, c.token, `{"by":"operator"}`); rec.Code != c.code {
			t.Errorf("from %s: %d %s", c.ip, rec.Code, rec.Body)
		}
		if got := strings.Join(tf.calls, ";"); got != c.call {
			t.Errorf("from %s decided as %q, want %q", c.ip, got, c.call)
		}
	}
}

// peekFake has an agent on each kind of task a lead may meet.
type peekFake struct{ leadFake }

func (f peekFake) Status(time.Time) []daemon.Row {
	return []daemon.Row{{Agent: "own", Task: "T-own"}, {Agent: "review", Task: "T-review"}, {Agent: "moved", Task: "T-moved"},
		{Agent: "web", Task: "T-web"}, {Agent: "ops", Task: "T1"}, {Agent: "ram", Task: "T-ram"}, {Agent: "idle"},
		{Agent: "gone", Task: "T-missing"}, {Agent: "own:2", Task: "T1"}, {Agent: "loose", Task: "T-loose"}, {Agent: "shut", Task: "T-shut"}}
}

func (f peekFake) TaskAgent(task string) (*ledger.Task, error) {
	switch task {
	case "T-loose":
		return &ledger.Task{ID: task, Assigner: "lead-shop"}, nil
	case "T-shut":
		return &ledger.Task{ID: task, Assigner: "lead-shop", Closed: time.Now()}, nil
	}
	return f.leadFake.TaskAgent(task)
}

// A lead's token sees the screens of the agents at work on its project, and no other's.
func TestALeadPeeksOnlyAtItsProjectsAgents(t *testing.T) {
	t.Parallel()
	f, tok := leadHandler()
	h := Handler(peekFake{leadFake{f}}, tok, nil)
	for agent, want := range map[string]int{"own": 200, "review": 200, "loose": 200, "moved": 403, "web": 403, "ops": 403,
		"ram": 403, "idle": 403, "gone": 403, "own:2": 403, "shut": 403, "nobody": 403} {
		f.calls = nil
		if rec := do(t, h, "GET", "/v1/peek?agent="+agent, "lead-token", ""); rec.Code != want {
			t.Errorf("a lead peeks at %s: %d, want %d", agent, rec.Code, want)
		}
		if want == 403 && len(f.calls) != 0 {
			t.Errorf("%s's screen was read: %v", agent, f.calls)
		}
		if rec := do(t, h, "GET", "/v1/peek?agent="+agent, "full", ""); rec.Code != 200 {
			t.Errorf("the operator peeks at %s: %d", agent, rec.Code)
		}
	}
}

// The same screens through the route that gives many at once.
func TestALeadsScreensAreItsProjectsAgents(t *testing.T) {
	t.Parallel()
	f, tok := leadHandler()
	h := Handler(peekFake{leadFake{f}}, tok, nil)
	for _, path := range []string{"/v1/screens", "/v1/screens?workers=own,web,ops,idle,nobody"} {
		rec := do(t, h, "GET", path, "lead-token", "")
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		for _, w := range []string{"web", "ops", "idle", "nobody"} {
			if strings.Contains(rec.Body.String(), `"`+w+`"`) {
				t.Errorf("%s shows a lead %s: %s", path, w, rec.Body)
			}
		}
	}
	// "own" is no worker's name here, so its screen is an error that names it: it was let through.
	if rec := do(t, h, "GET", "/v1/screens?workers=own", "lead-token", ""); !strings.Contains(rec.Body.String(), `"own"`) {
		t.Errorf("a lead's own agent: %s", rec.Body)
	}
}
