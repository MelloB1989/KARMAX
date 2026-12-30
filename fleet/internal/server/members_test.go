package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const (
	adaIP    = "100.64.0.21" // no tag, by login
	bobIP    = "100.64.0.22" // no tag, by its login's domain
	sharedIP = "100.64.0.23" // a login of the domain, on a device of another tailnet
	eveIP    = "100.64.0.24" // a login that ends like the domain
	robotIP  = "100.64.0.25" // a tagged device
)

const secretWords = "the-words-nobody-else-reads"

// memberFake is a fleet of four agents, two of them sandboxes, and tasks of
// the operator, ada and bob.
type memberFake struct {
	*fake
	ProjectOps
	mu    sync.Mutex
	tasks []ledger.Task
	uses  []fleetapi.AccessUse
	runs  []daemon.RunRequest
	held  func() // runs as a task is placed, before the caller is asked about again
}

func (f *memberFake) Sandbox(w string) bool {
	return slices.Contains([]string{"agent-07", "agent-08"}, identity.Base(w))
}

func (f *memberFake) Status(time.Time) (out []daemon.Row) {
	for i, a := range []string{"agent-01", "agent-02", "agent-07", "agent-08"} {
		out = append(out, daemon.Row{Agent: a, SlotOf: a, Slot: 1, Host: "host-" + secretWords, Account: fmt.Sprintf("acct-%d", i),
			State: "working", Task: "T-" + secretWords})
	}
	return out
}

func (f *memberFake) Quota() (map[string]ledger.Quota, error) {
	return map[string]ledger.Quota{"acct-0": {}, "acct-1": {}, "acct-2": {}, "acct-3": {}}, nil
}

func (f *memberFake) Tasks(open bool, agent, by string, n int) (out []ledger.Task, _ error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.tasks {
		if (by == "" || ledger.OwnedBy(t.Assigner, by)) && (agent == "" || t.Agent == agent) && (!open || t.Closed.IsZero()) {
			out = append(out, t)
		}
	}
	return out, nil
}

func (f *memberFake) TaskAgent(id string) (*ledger.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.tasks {
		if t.ID == id {
			return &t, nil
		}
	}
	return nil, fmt.Errorf("%w %s", daemon.ErrNoTask, id)
}

func (f *memberFake) Result(id string) (daemon.TaskResult, error) {
	t, err := f.TaskAgent(id)
	if err != nil {
		return daemon.TaskResult{}, err
	}
	return daemon.TaskResult{Task: *t, State: "open", Reports: []ledger.Relay{{Text: secretWords}}, Commits: []string{}}, nil
}

func (f *memberFake) Run(_ context.Context, in daemon.RunRequest, _ time.Time) (daemon.RunReply, error) {
	if f.held != nil {
		f.held()
	}
	among, err := in.Still()
	if err != nil {
		return daemon.RunReply{}, err
	}
	in.Among = among
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, in)
	f.tasks = append(f.tasks, ledger.Task{ID: fmt.Sprintf("T-new-%d", len(f.tasks)), Agent: among[0], Repo: in.Repo, Assigner: in.From, Assigned: time.Now()})
	return daemon.RunReply{Agent: among[0]}, nil
}

func (f *memberFake) ProjectList(bool) ([]fleetapi.ProjectSummary, error) {
	return []fleetapi.ProjectSummary{{ID: "web-shop", Note: secretWords, LastLine: secretWords}, {ID: "secret-one"}}, nil
}

func (f *memberFake) ProjectTime(_ context.Context, id string, _ time.Time) (*fleetapi.ProjectTime, error) {
	return &fleetapi.ProjectTime{Project: id, Seconds: 60, Tasks: []fleetapi.TimeTask{{Item: "p1", Task: secretWords}},
		Waits: []fleetapi.TimeWait{{Kind: fleetapi.TimeLeadAnswer, Item: "p1", Task: secretWords, What: "question"}, {Kind: fleetapi.TimeQueued, What: "job " + secretWords},
			{Kind: fleetapi.TimeNotGiven, Item: "p1", What: "failed 3 times: task " + secretWords}}}, nil
}

func (f *memberFake) ProjectDetail(id string) (*fleetapi.ProjectDetail, error) {
	return &fleetapi.ProjectDetail{Summary: fleetapi.ProjectSummary{ID: id, Lead: secretWords},
		Milestones: []fleetapi.Milestone{{ID: "m1", Title: "one"}},
		Tasks:      []fleetapi.PlanTask{{ID: "p1", Title: "a task", Brief: secretWords}}}, nil
}

type memberRig struct {
	t      *testing.T
	f      *memberFake
	d      *devices
	g      *Groups
	h      http.Handler
	api    http.Handler
	file   string
	mu     sync.Mutex
	now    time.Time
	logged []string
}

const memberGroups = `groups:
  developers:
    logins: [Ada@Example.com]
    allow:
      - api: agents.view
        agents: [agent-07, agent-01]
      - api: tasks.view
      - api: tasks.run
        agents: ["agent-*"]
        repos: [web, "api-*"]
        models: [sonnet]
        open: 2
        day: 3
      - api: tasks.follow
      - api: tasks.cancel
      - api: projects.view
        projects: ["web-*"]
      - api: quota.view
        agents: [agent-08]
  staff:
    domain: example.org
    allow:
      - api: tasks.view
        tasks: all
        repos: [web]
`

func newMemberRig(t *testing.T, yaml string) *memberRig {
	t.Helper()
	m := &memberRig{t: t, d: tagDevices(t), file: filepath.Join(t.TempDir(), custom.File), now: time.Now()}
	day := time.Now().Add(-48 * time.Hour)
	m.f = &memberFake{fake: &fake{}, tasks: []ledger.Task{
		{ID: "T-op", Agent: "agent-01", Assigner: "operator", Repo: "web", Assigned: day},
		{ID: "T-op-api", Agent: "agent-01", Assigner: "operator", Repo: "api-one", Assigned: day},
		{ID: "T-ada", Agent: "agent-07", Assigner: "ada@example.com", Repo: "web", Assigned: day},
		{ID: "T-bob", Agent: "agent-07", Assigner: "bob@example.org", Repo: "web", Assigned: day},
	}}
	m.write(yaml)
	m.g = &Groups{WideMemory: true, Boundary: "acme", Path: m.file, Moved: m.d.moved.fire, clock: func() time.Time { m.mu.Lock(); defer m.mu.Unlock(); return m.now },
		Log: func(f string, a ...any) {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.logged = append(m.logged, fmt.Sprintf(f, a...))
		}}
	m.api = Handler(WithAccess(m.f, m.g), Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	m.h = rigListener(m)
	return m
}

// rigListener is the tailnet listener over the rig's API.
func rigListener(m *memberRig, more ...TailnetOption) http.Handler {
	who := fakeWho{
		adaIP:    {Login: "ada@example.com", Node: "ada.tail1234.ts.net", StableID: "nADA"},
		bobIP:    {Login: "bob@example.org", Node: "bob.tail1234.ts.net", StableID: "nBOB"},
		sharedIP: {Login: "carol@example.org", Node: "carol.tail9999.ts.net", StableID: "nCAROL", Shared: true},
		eveIP:    {Login: "eve@evil-example.org", Node: "eve.tail1234.ts.net", StableID: "nEVE"},
		robotIP:  {Node: "robot.tail1234.ts.net", StableID: "nROBOT"},
	}
	for ip, w := range tailnetWho {
		who[ip] = w
	}
	return Tailnet(m.api, who, m.d, &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: m.t.TempDir()}, append(more, WithGroups(m.g),
		WithLog(func(u fleetapi.AccessUse) { m.mu.Lock(); defer m.mu.Unlock(); m.f.uses = append(m.f.uses, u) }))...)
}

// write saves the file in one step: written in place it is empty for a moment, and an open stream that looks then ends.
func (m *memberRig) write(text string) {
	m.t.Helper()
	if err := os.WriteFile(m.file+".new", []byte(text), 0o600); err != nil {
		m.t.Fatal(err)
	}
	if err := os.Rename(m.file+".new", m.file); err != nil {
		m.t.Fatal(err)
	}
}

func (m *memberRig) do(ip, method, path, body string) *httptest.ResponseRecorder {
	m.t.Helper()
	r := httptest.NewRequest(method, "http://100.64.0.1:7878"+path, strings.NewReader(body))
	r.RemoteAddr = ip + ":40000"
	rec := httptest.NewRecorder()
	m.h.ServeHTTP(rec, r)
	return rec
}

func (m *memberRig) codes(ip string, want map[string]int) {
	m.t.Helper()
	for ask, code := range want {
		method, path, _ := strings.Cut(ask, " ")
		if rec := m.do(ip, method, path, "{}"); rec.Code != code {
			m.t.Errorf("%s %s: %d, want %d: %s", ip, ask, rec.Code, code, rec.Body)
		}
	}
}

// closed are the routes no group can be given. A new route is put in
// internal/allow's table, or here, on purpose.
var closed = strings.Split(strings.TrimSpace(closedRoutes), "\n")

const closedRoutes = `
GET /v1
POST /v1/tell
POST /v1/karmax/ask
POST /v1/ask
POST /v1/assign
GET /v1/pick
GET /v1/devpods
DELETE /v1/devpods/{owner}
GET /v1/claude-tokens
DELETE /v1/claude-tokens/{login}
PUT /v1/claude-tokens/{login}/agent
DELETE /v1/claude-tokens/{login}/agent
POST /v1/done
POST /v1/tasks/{id}/brief
PUT /v1/agents/{agent}/files
GET /v1/agents/{agent}/files
POST /v1/agents/{agent}/rsh
POST /v1/rotate
POST /v1/enable
GET /v1/agents/{agent}/model
POST /v1/agents/{agent}/model
POST /v1/restore
GET /v1/inbox
GET /v1/guide
GET /v1/events
GET /v1/usage
GET /v1/history
POST /v1/quota/refresh
GET /v1/activity
GET /v1/today
GET /v1/peek
POST /v1/prompt
GET /v1/archives
GET /v1/archives/{id...}
DELETE /v1/archives
GET /v1/hosts
POST /v1/hosts
DELETE /v1/hosts/{name}
POST /v1/cleanup
POST /v1/cleanup/release
POST /v1/secrets
GET /v1/secrets
POST /v1/secrets/{name}/grant
POST /v1/secrets/{name}/revoke
GET /v1/secrets/audit
DELETE /v1/secrets/{name}
POST /v1/secrets/{name}/read
GET /v1/karmax/tools
POST /v1/karmax/call
GET /v1/approvals/{id}
GET /v1/approvals
POST /v1/approvals/{id}/approve
POST /v1/approvals/{id}/deny
POST /v1/approvals/{id}/callback
POST /v1/requests
POST /v1/requests/{id}/change
POST /v1/requests/{id}/withdraw
POST /v1/requests/{id}/chat
PUT /v1/projects/{id}/contacts
GET /v1/watch
GET /v1/access
POST /v1/access
GET /v1/access/explain
GET /v1/access/check
POST /v1/access/check
GET /v1/access/log
POST /v1/up
POST /v1/down
POST /v1/render
GET /v1/term/{worker}
GET /v1/screens
GET /v1/aws
GET /v1/repos
GET /v1/repos/config
POST /v1/repos/trust
GET /v1/desk
POST /v1/desk
PATCH /v1/desk/{name}
DELETE /v1/desk/{name}
POST /v1/desk/{name}/tell
GET /v1/desk/dirs
POST /v1/desk/workspaces
PATCH /v1/desk/workspaces/{id}
DELETE /v1/desk/workspaces/{id}
POST /v1/desk/paste
GET /v1/desk/file
GET /v1/files
POST /v1/files/op
GET /v1/files/read
GET /v1/files/preview
GET /v1/files/tar
PUT /v1/files/put
GET /v1/files/put
PUT /v1/files/untar
GET /v1/files/lan
GET /v1/lan
PUT /v1/lan/key
DELETE /v1/lan/key
GET /v1/skills
GET /v1/skills/{name}
GET /v1/projects/{id}/skills
POST /v1/projects/{id}/skills
DELETE /v1/projects/{id}/skills/{name}
GET /v1/karmax/notes
POST /v1/projects
POST /v1/projects/{id}/import
POST /v1/projects/{id}/dispatch
POST /v1/projects/{id}/task
POST /v1/projects/{id}/close
POST /v1/projects/{id}/reopen
POST /v1/projects/{id}/lead
GET /v1/projects/{id}/conversation
GET /v1/threads
POST /v1/threads
POST /v1/block
POST /v1/park
GET /v1/jobs
POST /v1/jobs
GET /v1/jobs/{id}
POST /v1/jobs/{id}/cancel
GET /v1/artifacts
GET /v1/merges
POST /v1/merges
POST /v1/merges/cancel
GET /v1/views
GET /v1/views/{project}/{name}/data
GET /v1/jobs/{id}/log
POST /v1/artifacts
GET /v1/diff
GET /v1/diff/timeline
GET /v1/views/file
POST /v1/views/run
`

// Every route of the mux is in the table or in the list of the closed ones,
// and a member with everything the table has is refused all of the latter.
func TestEveryRouteIsGivenOrClosed(t *testing.T) {
	t.Parallel()
	var idx []Route
	m := newMemberRig(t, everything)
	if err := json.Unmarshal(do(t, m.api, "GET", "/v1", "full", "").Body.Bytes(), &idx); err != nil || len(idx) < 80 {
		t.Fatalf("%d routes, %v", len(idx), err)
	}
	var is []string
	for _, r := range idx {
		is = append(is, r.Route)
		in, shut := allow.InTable(r.Route) || allow.Always(r.Route) || allow.Own(r.Route), slices.Contains(closed, r.Route)
		if in == shut {
			t.Errorf("%s: in the table %v, closed to groups %v: put it in internal/allow's table, or in closedRoutes", r.Route, in, shut)
		}
		if in {
			continue
		}
		method, path, _ := strings.Cut(r.Route, " ")
		path = strings.NewReplacer("{", "", "}", "", "...", "").Replace(path)
		for _, ip := range []string{adaIP, bobIP} {
			if rec := m.do(ip, method, path, "{}"); rec.Code != 403 {
				t.Errorf("%s %s: a member gets %d %s", method, path, rec.Code, rec.Body)
			}
		}
	}
	for _, c := range closed {
		if !slices.Contains(is, c) {
			t.Errorf("closedRoutes has %s, which fleetd does not serve", c)
		}
	}
	for _, a := range allow.Table {
		for _, r := range a.Routes {
			if !slices.Contains(is, r) {
				t.Errorf("%s names %s, which fleetd does not serve", a.Name, r)
			}
		}
	}
}

const everything = `groups:
  all:
    logins: [ada@example.com]
    domain: example.org
    allow:
      - {api: agents.view}
      - {api: quota.view}
      - {api: tasks.view, tasks: all}
      - {api: tasks.run, agents: ["*"], repos: ["*"], trusted: true}
      - {api: tasks.follow}
      - {api: tasks.cancel}
      - {api: projects.view, projects: ["*"]}
`

func TestAMemberGetsWhatIsWrittenAndNothingElse(t *testing.T) {
	t.Parallel()
	m := newMemberRig(t, memberGroups)
	m.codes(adaIP, map[string]int{
		"GET /v1/status": 200, "GET /v1/tasks": 200, "GET /v1/tasks/T-ada": 200, "GET /v1/tasks/T-op": 403, "GET /v1/tasks/T-bob": 403, "GET /v1/tasks/T-none": 403,
		"GET /v1/projects": 200, "GET /v1/projects/web-shop": 200, "GET /v1/projects/secret-one": 403, "GET /v1/quota": 200,
		"GET /v1/events": 403, "GET /v1/peek?agent=agent-07": 403, "GET /v1/access": 403, "GET /v1/access/log": 403, "GET /v1/access/explain?login=a@b.c": 403,
		"GET /v1/access/check": 403, "POST /v1/tell": 403, "GET /v1/karmax/tools": 403, "POST /v1/tasks/T-op/cancel": 403, "POST /v1/tasks/T-bob/cancel": 403,
		"GET /v1//status": 307, "GET /v1/wait?task=T-op": 403, "GET /v1/nothing": 403,
	})
	m.codes(bobIP, map[string]int{"GET /v1/tasks": 200, "GET /v1/status": 403, "GET /v1/quota": 403, "GET /v1/projects": 403, "POST /v1/run": 403, "POST /v1/tasks/T-bob/cancel": 403})
	for _, ip := range []string{sharedIP, eveIP, robotIP, outIP} {
		m.codes(ip, map[string]int{"GET /v1/tasks": 403, "GET /v1/whoami": 403})
	}
	// Bob sees that there are tasks, and the words of his own alone.
	m.codes(bobIP, map[string]int{"GET /v1/tasks/T-op": 403, "GET /v1/tasks/T-bob": 200})
	if b := m.do(bobIP, "GET", "/v1/tasks/T-bob", "").Body.String(); !strings.Contains(b, secretWords) {
		t.Errorf("his own task: %s", b)
	}
	var ts []ledger.Task
	json.Unmarshal(m.do(bobIP, "GET", "/v1/tasks", "").Body.Bytes(), &ts)
	if len(ts) != 3 || !strings.HasPrefix(ts[0].ID, "other-") || ts[0].Assigner != "" || ts[0].Repo != "web" {
		t.Errorf("tasks of the repo web: %+v", ts)
	}
	for _, path := range []string{"/v1/status", "/v1/projects", "/v1/projects/web-shop", "/v1/projects/web-shop/time", "/v1/quota"} {
		b := m.do(adaIP, "GET", path, "").Body.String()
		if strings.Contains(b, secretWords) || strings.Contains(b, "agent-02") || strings.Contains(b, "secret-one") || strings.Contains(b, "acct-0") {
			t.Errorf("%s says too much: %s", path, b)
		}
	}
	if b := m.do(adaIP, "GET", "/v1/quota", "").Body.String(); !strings.Contains(b, "acct-3") || strings.Contains(b, "acct-2") {
		t.Errorf("quota: %s", b)
	}
}

func TestRunsKeepToEachEntrysOwnLimits(t *testing.T) {
	t.Parallel()
	run := func(m *memberRig, body string) *httptest.ResponseRecorder {
		return m.do(adaIP, "POST", "/v1/run", body)
	}
	m := newMemberRig(t, memberGroups)
	for name, body := range map[string]string{
		"another repo":     `{"brief":"x","repo":"secrets","model":"sonnet"}`,
		"no repo":          `{"brief":"x","model":"sonnet"}`,
		"another model":    `{"brief":"x","repo":"web","model":"opus"}`,
		"no model":         `{"brief":"x","repo":"web"}`,
		"no sandbox":       `{"brief":"x","repo":"web","model":"sonnet","agent":"agent-01"}`,
		"skills":           `{"brief":"x","repo":"web","model":"sonnet","skills":["a"]}`,
		"files":            `{"brief":"x","repo":"web","model":"sonnet","attach":true}`,
		"another's task":   `{"brief":"x","repo":"web","model":"sonnet","task":"T-op"}`,
		"a repo's parents": `{"brief":"x","repo":"api-x/../../secrets","model":"sonnet"}`,
	} {
		if rec := run(m, body); rec.Code != 403 && rec.Code != 400 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	const good = `{"brief":"x","repo":"web","model":"sonnet","from":"operator"}`
	if rec := run(m, good); rec.Code != 200 { // T-ada is her first
		t.Fatalf("a good one: %d %s", rec.Code, rec.Body)
	}
	if in := m.f.runs[0]; in.From != "ada@example.com" || !slices.Equal(in.Among, []string{"agent-07", "agent-08"}) || in.AdminWork {
		t.Errorf("it ran as %+v", in)
	}
	if rec := run(m, good); rec.Code != 409 {
		t.Errorf("a third open one: %d %s", rec.Code, rec.Body)
	}
	for i := range m.f.tasks {
		m.f.tasks[i].Closed = time.Now()
	}
	for i, want := range []int{200, 200, 429} { // three a day, one is spent
		if rec := run(m, good); rec.Code != want {
			t.Errorf("today's %d: %d %s", i+2, rec.Code, rec.Body)
		}
		for i := range m.f.tasks {
			m.f.tasks[i].Closed = time.Now()
		}
	}

	// One entry's agents never go with another's repos, in one group or two.
	m = newMemberRig(t, `groups:
  a: {logins: [ada@example.com], allow: [{api: tasks.run, agents: [agent-07], repos: [web]}]}
  b: {logins: [ada@example.com], allow: [{api: tasks.run, agents: [agent-08], repos: [api]}]}
`)
	for body, want := range map[string]int{
		`{"brief":"x","repo":"web","agent":"agent-07"}`: 200, `{"brief":"x","repo":"api","agent":"agent-08"}`: 200,
		`{"brief":"x","repo":"api","agent":"agent-07"}`: 403, `{"brief":"x","repo":"web","agent":"agent-08"}`: 403,
	} {
		if rec := run(m, body); rec.Code != want {
			t.Errorf("%s: %d, want %d: %s", body, rec.Code, want, rec.Body)
		}
	}
}

// A right taken away while a run waits for its turn is not used.
func TestARunIsAskedAboutAgainAsItIsPlaced(t *testing.T) {
	t.Parallel()
	m := newMemberRig(t, memberGroups)
	m.f.held = func() { m.write(strings.Replace(memberGroups, "Ada@Example.com", "zoe@example.com", 1)); m.g.now() }
	if rec := m.do(adaIP, "POST", "/v1/run", `{"brief":"x","repo":"web","model":"sonnet"}`); rec.Code != 403 || len(m.f.runs) > 0 {
		t.Errorf("%d %s, %d runs", rec.Code, rec.Body, len(m.f.runs))
	}
}

// A guest device keeps what its tag gives, and its groups add to it.
func TestAGuestInAGroupHasBoth(t *testing.T) {
	t.Parallel()
	m := newMemberRig(t, `groups:
  g: {logins: [ram@example.com], allow: [{api: tasks.view, tasks: all, repos: [web]}, {api: projects.view, projects: [web-shop]}]}
`)
	m.f.tasks = append(m.f.tasks, ledger.Task{ID: "T-ram", Agent: "agent-03", Assigner: "ram@example.com", Repo: "other"})
	m.codes(ramIP, map[string]int{"GET /v1/tasks/T-ram": 200, "GET /v1/tasks/T-op": 403, "GET /v1/tasks/T-op-api": 403, "GET /v1/projects/web-shop": 200,
		"GET /v1/projects/secret-one": 403, "GET /v1/status": 200, "GET /v1/events?agent=agent-01": 403})
}

// A broken file keeps the last good groups, for a typo must not lock
// everybody out: but only for ten minutes, and not for who is no longer named
// in it, for a right taken away must not live on through that typo.
func TestABrokenFileHoldsForTenMinutes(t *testing.T) {
	t.Parallel()
	broken := func(s string) string { return s + "    colour: red\n" }
	code := func(m *memberRig, ip string) int { return m.do(ip, "GET", "/v1/tasks", "").Code }
	later := func(m *memberRig, d time.Duration) { m.mu.Lock(); defer m.mu.Unlock(); m.now = m.now.Add(d) }
	m := newMemberRig(t, memberGroups)
	if code(m, adaIP) != 200 || code(m, bobIP) != 200 {
		t.Fatal("they are refused at first")
	}
	m.write(broken(strings.Replace(memberGroups, "domain: example.org", "domain: example.net # was example.org", 1)))
	if code(m, adaIP) != 200 || code(m, bobIP) != 403 {
		t.Error("who is still named keeps the right, and who is not has none")
	}
	if w := m.g.Warning(); !strings.Contains(w, "colour") || !strings.Contains(w, "line ") || !strings.Contains(w, "10m0s more") {
		t.Errorf("the warning: %q", w)
	}
	m.write(broken(memberGroups)) // still broken: named again, for the time that is left
	later(m, 9*time.Minute)
	if code(m, adaIP) != 200 || code(m, bobIP) != 200 {
		t.Error("after nine minutes")
	}
	later(m, 61*time.Second)
	if code(m, adaIP) != 403 || code(m, opIP) != 200 {
		t.Error("after ten minutes nobody but an admin has rights")
	}
	m.write(broken(broken(memberGroups))) // another broken one starts no new ten minutes
	if code(m, adaIP) != 403 {
		t.Error("another typo gives the right back")
	}
	m.write(memberGroups)
	if code(m, adaIP) != 200 || m.g.Warning() != "" {
		t.Error("good again")
	}
	if n := len(slices.DeleteFunc(slices.Clone(m.logged), func(s string) bool { return !strings.Contains(s, "no group has access") })); n < 3 {
		t.Errorf("told too little: %q", m.logged)
	}
	if m = newMemberRig(t, broken(memberGroups)); code(m, adaIP) != 403 {
		t.Error("a start with a broken file has no last good one")
	}
}

func TestExplainSaysHowAProfileKeepsAndLends(t *testing.T) {
	t.Parallel()
	m := newMemberRig(t, `groups:
  developers:
    logins: [ada@example.com]
    allow: [{api: agents.chat, profiles: [helpdesk]}]
profiles:
  helpdesk:
    agents: ["agent-0?"]
    trusted: true
    idle: 2h
    lend: [gh-read]
    commands: {github: {run: [gh, api], secret: {GH_TOKEN: gh-read}, args: "repos/acme/[a-z]+"}}
  old: {agents: [agent-07]}
`)
	for login, want := range map[string]bool{"ada@example.com": true, "eve@evil-example.org": false} {
		var x fleetapi.AccessExplained
		json.Unmarshal(m.do(opIP, "GET", "/v1/access/explain?login="+login, "").Body.Bytes(), &x)
		all := strings.Join(x.Notes, "\n")
		if strings.Contains(all, "asleep after 2h; ended after 90d") != want || strings.Contains(all, "lent gh-read") != want || strings.Contains(all, "profile old") {
			t.Errorf("%s: %q", login, x.Notes)
		}
	}
}

func TestExplainLogAndRate(t *testing.T) {
	t.Parallel()
	m := newMemberRig(t, "rate: 6\n"+memberGroups)
	var x fleetapi.AccessExplained
	if err := json.Unmarshal(m.do(opIP, "GET", "/v1/access/explain?login=ADA@example.com&api=tasks.run", "").Body.Bytes(), &x); err != nil {
		t.Fatal(err)
	}
	if len(x.Rights) != 1 || x.Rights[0].Line != 9 || x.Rights[0].Group != "developers" || !strings.Contains(x.Rights[0].Limits, "open: 2") {
		t.Errorf("explained: %+v", x)
	}
	json.Unmarshal(m.do(opIP, "GET", "/v1/access/explain?login=eve@evil-example.org", "").Body.Bytes(), &x)
	if len(x.Groups) > 0 || len(x.Not) != len(allow.Table) {
		t.Errorf("a stranger: %+v", x)
	}
	if b := m.do(adaIP, "GET", "/v1/whoami?detail=1", "").Body.String(); !strings.Contains(b, `"tasks.run"`) || !strings.Contains(b, `"line":9`) {
		t.Errorf("whoami: %s", b)
	}
	m.do(adaIP, "POST", "/v1/tasks/T-ada/followup", `{"text":"`+secretWords+`"}`)
	var last int
	for range 8 {
		last = m.do(adaIP, "GET", "/v1/events", "").Code
	}
	if last != 429 || m.do(bobIP, "GET", "/v1/tasks", "").Code != 200 {
		t.Errorf("the eighth in a minute: %d", last)
	}
	b, _ := json.Marshal(m.f.uses)
	if s := string(b); strings.Contains(s, secretWords) || strings.Count(s, "/v1/events") != 2 || strings.Count(s, "(closed)") != 2 { // refused once, limited once
		t.Errorf("the log: %s", s)
	}
	if u := m.f.uses[0]; !u.Allowed || u.API != "tasks.follow" || u.Login != "ada@example.com" || u.Code != 200 {
		t.Errorf("the first: %+v", u)
	}
	if rec := m.do(opIP, "POST", "/v1/access/check", `{"text":"groups: {a: {logins: [a@b.c], allow: [{api: tasks.run, open: 0}]}}"}`); !strings.Contains(rec.Body.String(), "line 1") || !strings.Contains(rec.Body.String(), "needs repos") {
		t.Errorf("check: %s", rec.Body)
	}
}

// fleetd's own host has no group's rights, by any of its addresses or names.
func TestItsOwnHostIsInNoGroup(t *testing.T) {
	t.Parallel()
	m := newMemberRig(t, strings.Replace(everything, "ada@example.com", "op@example.com", 1))
	who := fakeWho{"100.64.0.1": {Login: "op@example.com", Node: "kali.tail1234.ts.net", StableID: "nKALI"}}
	m.h = Tailnet(m.api, who, m.d, &config.Tailnet{Listen: "100.64.0.1:7878", Dist: t.TempDir()}, WithGroups(m.g))
	m.codes("100.64.0.1", map[string]int{"GET /v1/tasks": 403, "GET /v1/status": 403, "GET /v1/projects": 403, "POST /v1/run": 403, "GET /v1/chat/profiles": 403})
}
