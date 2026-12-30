package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/archive"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/target"
	"github.com/MelloB1989/karmax/fleet/internal/term"
)

// The fleet of these tests. Whatever comes of a task carries "of <task>".
//
//	agent-03  T-shop    project shop, whose lead asks
//	agent-05  T-web     project web
//	agent-09  T-pal     another guest's, on an agent lent to friend too
//	agent-10  T-friend  the guest's who asks
//
// T-shop-old and T-friend-old are finished; T-web-old and T-pal-old too, on
// the same agents.
var sightTasks = []ledger.Task{
	{ID: "T-shop", Agent: "agent-03", Assigner: "lead-shop", Assigned: at(50)},
	{ID: "T-web-old", Agent: "agent-03", Assigner: "lead-web", Assigned: at(30), Closed: at(40)},
	{ID: "T-shop-old", Agent: "agent-03", Assigner: "operator", Assigned: at(10), Closed: at(20)},
	{ID: "T-web", Agent: "agent-05", Assigner: "lead-web", Assigned: at(10)},
	{ID: "T-pal", Agent: "agent-09", Assigner: "pal@example.com", Assigned: at(50)},
	{ID: "T-friend-old", Agent: "agent-09", Assigner: "friend@example.com", Assigned: at(10), Closed: at(20)},
	{ID: "T-friend", Agent: "agent-10", Assigner: "friend@example.com/laptop", Assigned: at(50)},
	{ID: "T-pal-old", Agent: "agent-10", Assigner: "pal@example.com", Assigned: at(10), Closed: at(20)},
	{ID: "T-asked", Agent: "agent-07", Assigner: "agent-03", Assigned: at(20)},
	{ID: "T-web-never", Agent: "agent-07", Assigner: "lead-web", Outcome: "undelivered", Assigned: at(10), Closed: at(11)},
}

func at(min int) time.Time { return time.Date(2026, 1, 2, 3, min, 0, 0, time.UTC) }

func sightTask(id string) (ledger.Task, bool) {
	i := slices.IndexFunc(sightTasks, func(t ledger.Task) bool { return t.ID == id })
	if i < 0 {
		return ledger.Task{}, false
	}
	return sightTasks[i], true
}

func sightProject(id string) string {
	switch {
	case strings.HasPrefix(id, "T-shop"):
		return "shop"
	case strings.HasPrefix(id, "T-web"):
		return "web"
	}
	return ""
}

type sightFake struct {
	*fake
	ProjectOps
	mu       sync.Mutex
	now      map[string]string // agent → its open task
	rotating string            // the agent whose last task is done, its session not yet gone
	reading  func()            // runs while a screen or a file is read
	extra    []ledger.Event
	looked   int   // times Holding was asked
	statuses int   // times the ledger's Status was
	broken   error // what the ledger answers for a worker's tasks
}

func (f *sightFake) did(format string, a ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
}

func (f *sightFake) Holding(agent string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.looked++
	return f.now[agent]
}

func (f *sightFake) SessionTasks(worker, session string) ([]string, error) {
	var out []string
	for _, e := range f.extra {
		var d struct{ Task string }
		if e.Agent == worker && e.Kind == "fleet.assign" && e.Session == session && json.Unmarshal([]byte(e.Detail), &d) == nil {
			out = append(out, d.Task)
		}
	}
	return out, nil
}

func (f *sightFake) KnockCount() int { return 4 }

func newSightFake() *sightFake {
	return &sightFake{fake: &fake{}, now: map[string]string{"agent-03": "T-shop", "agent-05": "T-web", "agent-09": "T-pal", "agent-10": "T-friend"}}
}

func (f *sightFake) on(agent string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now[agent]
}

func (f *sightFake) move(agent, task string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now[agent] = task
}

func (f *sightFake) Status(time.Time) []daemon.Row {
	f.mu.Lock()
	f.statuses++
	f.mu.Unlock()
	rows := []daemon.Row{}
	for _, a := range []string{"agent-03", "agent-05", "agent-09", "agent-10"} {
		if a == f.rotating {
			rows = append(rows, daemon.Row{Agent: a, Account: a, Rotating: true, Session: "session of T-pal"})
			continue
		}
		rows = append(rows, daemon.Row{Agent: a, Account: a, Task: f.on(a), State: "working", Session: "session of " + f.on(a), Alerts: []string{"alert of " + f.on(a)}})
	}
	return rows
}

func (f *sightFake) TaskAgent(id string) (*ledger.Task, error) {
	if t, ok := sightTask(id); ok {
		return &t, nil
	}
	return nil, fmt.Errorf("%w %s", daemon.ErrNoTask, id)
}

func (f *sightFake) TaskProject(id string) (string, bool) {
	p := sightProject(id)
	return p, p != ""
}

func (f *sightFake) Tasks(open bool, agent, by string, n int) ([]ledger.Task, error) {
	if f.broken != nil {
		return nil, f.broken
	}
	out := []ledger.Task{}
	for _, t := range sightTasks { // a lead's or guest's filter is left to the server
		if (agent == "" || t.Agent == agent) && (!open || t.Closed.IsZero()) {
			out = append(out, t)
		}
	}
	return out, nil
}

// Each task has an event that names it and one, halfway, that does not.
func (f *sightFake) events() []ledger.Event {
	var out []ledger.Event
	for i, t := range sightTasks {
		out = append(out, ledger.Event{ID: int64(2*i + 1), Agent: t.Agent, At: t.Assigned, Kind: "fleet.assign", Detail: fmt.Sprintf(`{"task":%q,"text":"named of %s"}`, t.ID, t.ID)},
			ledger.Event{ID: int64(2*i + 2), Agent: t.Agent, At: t.Assigned.Add(5 * time.Minute), Kind: "fleet.prompt", Detail: fmt.Sprintf(`{"text":"unnamed of %s"}`, t.ID)})
	}
	return append(append(out, f.extra...), ledger.Event{ID: 90, Kind: "fleet.alert", Detail: `{"text":"the fleet's of T-web"}`},
		ledger.Event{ID: 91, Agent: "lead-web", Kind: "fleet.lead_told", Detail: `{"project":"web","text":"told of T-web"}`},
		ledger.Event{ID: 92, Agent: "lead-shop", Kind: "fleet.lead_told", Detail: `{"project":"shop","text":"told of T-shop"}`})
}

func (f *sightFake) Events(q daemon.EventsQuery) ([]ledger.Event, error) {
	return slices.DeleteFunc(f.events(), func(e ledger.Event) bool { return q.Agent != "" && e.Agent != q.Agent || e.ID <= q.After }), nil
}

func (f *sightFake) History(agent string, _ int) ([]ledger.Session, error) {
	out := []ledger.Session{{ID: "no task", Agent: agent, Cwd: "nothing of T-web, T-pal"}}
	for _, t := range sightTasks {
		if t.Agent == agent {
			out = append(out, ledger.Session{ID: "session of " + t.ID, Task: t.ID})
		}
	}
	return out, nil
}

func (f *sightFake) Archives(time.Time) ([]*archive.Manifest, error) {
	out := []*archive.Manifest{{ID: "x", LastAssistant: "no task, of T-web"}}
	for _, t := range sightTasks {
		out = append(out, &archive.Manifest{ID: t.ID, Task: t.ID, LastAssistant: "words of " + t.ID})
	}
	return out, nil
}

func (f *sightFake) Pick(string, time.Time) daemon.PickReply {
	out := daemon.PickReply{}
	for _, t := range sightTasks {
		out.Candidates = append(out.Candidates, daemon.Candidate{Agent: t.Agent, Why: "working on " + t.ID}, daemon.Candidate{Agent: t.Agent, Why: "holds open task " + t.ID})
	}
	return out
}

func (f *sightFake) PickAmong(string, []string, time.Time) daemon.PickReply { return f.Pick("", at(0)) }

func (f *sightFake) Peek(_ context.Context, agent string, _ int) (string, error) {
	text := "screen of " + f.on(agent)
	if f.reading != nil {
		f.reading()
	}
	return text, nil
}

func (f *sightFake) GetFiles(ctx context.Context, agent, path string, w io.Writer) error {
	_, err := io.WriteString(w, "files of "+f.on(agent))
	if path == "/work/long" {
		if f.reading != nil {
			f.reading()
		}
		<-ctx.Done()
		return context.Cause(ctx)
	}
	return err
}

func (f *sightFake) Result(id string) (daemon.TaskResult, error) {
	return daemon.TaskResult{Task: ledger.Task{ID: id}, Reports: []ledger.Relay{{Text: "report of " + id}}}, nil
}

func (f *sightFake) Wait(_ context.Context, _, task string, _ int64) (daemon.WaitResult, error) {
	return daemon.WaitResult{Message: &ledger.Relay{Text: "report of " + task}}, nil
}

func (f *sightFake) InboxOf(to string, _ int64) ([]ledger.Relay, error) {
	return []ledger.Relay{{To: to, Text: "mail of T-" + strings.TrimPrefix(to, "lead-")}}, nil
}

func (f *sightFake) Diff(_ context.Context, q fleetapi.DiffQuery) (*fleetapi.TaskDiff, error) {
	return &fleetapi.TaskDiff{Diff: fleetapi.Diff{Head: "code of " + q.Task}}, nil
}

func (f *sightFake) Timeline(_ context.Context, task string) (*fleetapi.Timeline, error) {
	return &fleetapi.Timeline{Items: []fleetapi.TimelineItem{{Subject: "commit of " + task}}}, nil
}

func (f *sightFake) ProjectList(bool) ([]fleetapi.ProjectSummary, error) {
	return []fleetapi.ProjectSummary{{ID: "shop", LastLine: "words of T-shop", Agents: []string{"agent-03"}}, {ID: "friend", LastLine: "words of T-friend", Agents: []string{"agent-10"}},
		{ID: "web", LastLine: "words of T-web", Agents: []string{"agent-05", "agent-09"}}}, nil
}

func (f *sightFake) ProjectTime(_ context.Context, id string, _ time.Time) (*fleetapi.ProjectTime, error) {
	return &fleetapi.ProjectTime{Project: id, Tasks: []fleetapi.TimeTask{{Task: "words of T-" + id}}}, nil
}

func (f *sightFake) ProjectDetail(id string) (*fleetapi.ProjectDetail, error) {
	return &fleetapi.ProjectDetail{Summary: fleetapi.ProjectSummary{ID: id, LastLine: "words of T-" + id}}, nil
}

func (f *sightFake) Threads(q fleetapi.ThreadQuery) ([]fleetapi.ThreadMessage, error) {
	return []fleetapi.ThreadMessage{{Text: "asked for " + q.Project + q.Agent + ": of T-" + q.Project}}, nil
}

func (f *sightFake) jobs() []fleetapi.Job {
	return []fleetapi.Job{{ID: "T-shop", Project: "shop", Task: "T-shop", Agent: "agent-03", Cmd: "job of T-shop"}, {ID: "T-shop-old", Task: "T-shop-old", Agent: "agent-03", Cmd: "job of T-shop-old"},
		{ID: "T-web", Project: "web", Task: "T-web", Agent: "agent-05", Cmd: "job of T-web"}, {ID: "T-web-old", Task: "T-web-old", Agent: "agent-05", Cmd: "job of T-web-old"}, {ID: "none", Agent: "agent-05", Cmd: "no task, of T-web"}}
}

func (f *sightFake) JobBoard(fleetapi.JobQuery) (*fleetapi.JobBoard, error) {
	return &fleetapi.JobBoard{Jobs: f.jobs()}, nil
}

func (f *sightFake) JobInfo(id string) (*fleetapi.Job, error) {
	for _, j := range f.jobs() {
		if j.ID == id {
			return &j, nil
		}
	}
	return nil, ledger.ErrNoJob
}

func (f *sightFake) MayReadJob(id, viewer string) error {
	if j, err := f.JobInfo(id); err != nil || viewer != "" && viewer != j.Agent {
		return fmt.Errorf("%w: not yours", daemon.ErrForbidden)
	}
	return nil
}

func (f *sightFake) JobLog(id, viewer string, _ int64) (string, int64, error) {
	return "log of " + id, 0, f.MayReadJob(id, viewer)
}

func (f *sightFake) SubmitJob(context.Context, fleetapi.JobRequest, time.Time) (*fleetapi.Job, error) {
	return nil, errNotBuilt
}

// CancelJob is the asking agent's, as the daemon's is; a lead's word on its project's job is taken here.
func (f *sightFake) CancelJob(_ context.Context, id, by string, _ time.Time) error {
	j, err := f.JobInfo(id)
	if err != nil {
		return err
	}
	if by != "operator" && by != j.Agent && by != "lead-shop" {
		return fmt.Errorf("%w: job %s is %s's", daemon.ErrForbidden, id, j.Agent)
	}
	f.did("cancel job %s", id)
	return nil
}

func (f *sightFake) ImportPlan(_ context.Context, id string, _ time.Time) error {
	f.did("import %s", id)
	return nil
}

func (f *sightFake) DispatchPlanTask(_ context.Context, project, id string, _ time.Time) (*fleetapi.PlanTask, error) {
	f.did("dispatch %s %s", project, id)
	return &fleetapi.PlanTask{}, nil
}

func (f *sightFake) TakePlanTask(_ context.Context, project, id string, in fleetapi.PlanTaskBy, _ time.Time) (*fleetapi.PlanTask, error) {
	f.did("take %s %s by %s from %s", project, id, in.By, in.From)
	return &fleetapi.PlanTask{}, nil
}

func (f *sightFake) SendThread(_ context.Context, m fleetapi.ThreadSend, _ time.Time) (int64, error) {
	f.did("thread %s to %s", m.From, m.To)
	return 1, nil
}

func (f *sightFake) Block(_ context.Context, b fleetapi.BlockRequest, _ time.Time) (*fleetapi.TaskLink, error) {
	return &fleetapi.TaskLink{}, nil
}
func (f *sightFake) Park(context.Context, fleetapi.ParkRequest, time.Time) error { return nil }

func (f *sightFake) ViewRun(_ context.Context, in fleetapi.ViewRun, _ string, _ bool, _ time.Time) (*fleetapi.ViewRunResult, error) {
	f.did("view of %s", in.Project)
	return &fleetapi.ViewRunResult{}, nil
}

func (f *sightFake) PutFiles(ctx context.Context, agent, path string, _ io.Reader) (int64, error) {
	f.did("put %s", agent)
	return 0, f.long(ctx, path)
}

func (f *sightFake) Rsh(ctx context.Context, agent string, argv []string, _ io.Reader, _ io.Writer) (target.Result, error) {
	f.did("rsh %s", agent)
	return target.Result{}, f.long(ctx, strings.Join(argv, " "))
}

// long is a transfer that goes on until it is stopped, for a path that says so.
func (f *sightFake) long(ctx context.Context, path string) error {
	if path != "/work/long" {
		return nil
	}
	if f.reading != nil {
		f.reading()
	}
	<-ctx.Done()
	return context.Cause(ctx)
}

func (f *sightFake) ArtifactList(string, string) ([]fleetapi.Artifact, error) {
	return []fleetapi.Artifact{{Project: "shop", Name: "file of T-shop"}, {Task: "T-shop-old", Name: "file of T-shop-old"},
		{Project: "web", Name: "file of T-web"}, {Task: "T-web-old", Name: "file of T-web-old"}, {Name: "no task, of T-web"}}, nil
}

func (f *sightFake) MergeList(string, bool) ([]fleetapi.Merge, error) {
	return []fleetapi.Merge{{Project: "shop", ReviewNote: "merge of T-shop"}, {Project: "web", ReviewNote: "merge of T-web"}}, nil
}
func (f *sightFake) RequestMerge(_ context.Context, in fleetapi.MergeRequest, _ time.Time) (*fleetapi.Merge, error) {
	f.did("merge %s %s", in.Project, in.Task)
	return &fleetapi.Merge{}, nil
}
func (f *sightFake) CancelMerge(context.Context, string, string, string, time.Time) (*fleetapi.Merge, error) {
	return nil, errNotBuilt
}

func (f *sightFake) ViewFile(project, _ string, _ bool) (*fleetapi.ViewFile, error) {
	return &fleetapi.ViewFile{Path: "file of T-" + project}, nil
}

// Snapshot cuts a guest's as daemon.scopeSnapshot does; an event that names
// no task it leaves in, and a lead gets the whole fleet.
func (f *sightFake) Snapshot(_ time.Time, all bool, agents []string, me fleetapi.Me) *fleetapi.Snapshot {
	s := &fleetapi.Snapshot{Me: me, Fleetd: fleetapi.Fleetd{TickErrors: []string{"error of T-web"}}}
	guests := func(id string) bool { return all || strings.HasPrefix(id, "T-friend") }
	for _, r := range f.Status(at(0)) {
		if !all && !slices.Contains(agents, r.Agent) {
			continue
		}
		w := fleetapi.Worker{Agent: r.Agent, Account: r.Agent}
		if guests(r.Task) {
			w.Task, w.Session = r.Task, r.Session
		}
		s.Workers = append(s.Workers, w)
		s.Quota = append(s.Quota, fleetapi.Account{Name: r.Agent, Agents: []string{r.Agent}})
		s.Hosts = append(s.Hosts, fleetapi.Host{Name: "pc of " + r.Agent, Containers: []fleetapi.Container{{Agent: r.Agent}}})
	}
	for _, t := range sightTasks {
		if guests(t.ID) {
			s.Tasks = append(s.Tasks, fleetapi.Task{ID: t.ID, Last: "last of " + t.ID})
		}
	}
	for _, e := range f.events() {
		var d struct{ Task string }
		_ = json.Unmarshal([]byte(e.Detail), &d)
		if all || slices.Contains(agents, e.Agent) && (d.Task == "" || guests(d.Task)) {
			s.Events = append(s.Events, fleetapi.Event{ID: e.ID, At: e.At, Agent: e.Agent, Kind: e.Kind, Detail: json.RawMessage(e.Detail)})
		}
	}
	return s
}

// Terminal's captures say what the agent works on.
func (f *sightFake) Terminal(worker string) (term.Target, bool) {
	tg, ok := f.fake.Terminal(worker)
	tg.Container.Runner = paneOf{f, worker}
	return tg, ok
}

type paneOf struct {
	f      *sightFake
	worker string
}

func (p paneOf) Run(_ context.Context, argv []string, _ io.Reader) ([]byte, error) {
	args := argv[slices.Index(argv, "exec")+1:]
	if len(args) < 12 {
		return nil, nil // not a capture: the cleanup after a terminal
	}
	args = args[9:] // target.ReadArgv's, up to the script's own
	out := fmt.Appendf(nil, "%s %s 220\npane of %s\n", args[0], args[2], p.f.on(p.worker))
	if p.f.reading != nil {
		p.f.reading()
	}
	return out, nil
}

var _ target.Runner = paneOf{}

func sightAPI(f *sightFake) http.Handler {
	return Handler(f, Tokens{Full: "full", Relay: "relay", Console: "console",
		Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
}

// sightTailnet is the same API on the tailnet, with an admin's device and
// friend's, lent agent-09 and agent-10.
func sightTailnet(t *testing.T, f *sightFake) http.Handler {
	t.Helper()
	db := openLedger(t, filepath.Join(t.TempDir(), "fleet.db"))
	for ip, d := range map[string]fleetapi.Device{opIP: {Role: fleetapi.RoleAdmin}, friendIP: {Role: fleetapi.RoleGuest, Agents: []string{"agent-09", "agent-10"}}} {
		w := tailnetWho[ip]
		d.StableID, d.Name, d.Login, d.TaggedAt, d.TaggedBy = w.StableID, w.Node, w.Login, time.Now(), "operator"
		if err := db.Tag(d); err != nil {
			t.Fatal(err)
		}
	}
	return Tailnet(sightAPI(f), tailnetWho, &devices{db: db}, &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
}

// asks sends a GET as one of the callers of the walk.
type asks func(path string) *httptest.ResponseRecorder

func sightCallers(t *testing.T, f *sightFake) map[string]asks {
	t.Helper()
	out := map[string]asks{}
	for who, send := range sightSenders(t, f) {
		out[who] = func(path string) *httptest.ResponseRecorder { return send("GET", path, "") }
	}
	return out
}

func sightSenders(t *testing.T, f *sightFake) map[string]func(method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	h, tail := sightAPI(f), sightTailnet(t, f)
	type send = func(method, path, body string) *httptest.ResponseRecorder
	token := func(tok string) send {
		return func(method, path, body string) *httptest.ResponseRecorder { return do(t, h, method, path, tok, body) }
	}
	device := func(ip string) send {
		return func(method, path, body string) *httptest.ResponseRecorder {
			return tdo(t, tail, method, path, ip, "", body)
		}
	}
	return map[string]send{"operator": token("full"), "console": token("console"), "lead": token("lead-token"),
		"admin": device(opIP), "guest": device(friendIP),
		"agent": func(method, path, body string) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, asAgent(newReq(method, path, "relay", body), "agent-03"))
			return rec
		}}
}

// What a caller gets of a route: nothing at all, what is its own, or an
// answer that has nothing of a task in it (the fleet's numbers, a guide).
const (
	no      = "no"
	ownOnly = "own"
	noTasks = "no tasks"
)

// sightRules is the decision for every GET route: what a project's lead, a
// guest and an agent get of it. A new route is listed here once it goes
// through maySee (sight.go), or is refused to all three.
var sightRules = map[string]struct{ lead, guest, agent string }{
	"GET /v1":                                 {noTasks, noTasks, noTasks},
	"GET /v1/whoami":                          {noTasks, noTasks, noTasks},
	"GET /v1/x":                               {no, noTasks, no}, // names of extensions; none for a guest
	"GET /v1/guide":                           {noTasks, noTasks, no},
	"GET /v1/status":                          {ownOnly, ownOnly, noTasks},
	"GET /v1/pick":                            {ownOnly, ownOnly, no},
	"GET /v1/watch":                           {ownOnly, ownOnly, no},
	"GET /v1/events":                          {ownOnly, ownOnly, no},
	"GET /v1/history":                         {ownOnly, no, no},
	"GET /v1/tasks":                           {ownOnly, ownOnly, no},
	"GET /v1/tasks/{id}":                      {ownOnly, ownOnly, no},
	"GET /v1/wait":                            {ownOnly, ownOnly, no},
	"GET /v1/inbox":                           {ownOnly, no, no},
	"GET /v1/peek":                            {ownOnly, ownOnly, no},
	"GET /v1/screens":                         {ownOnly, ownOnly, no},
	"GET /v1/term/{worker}":                   {no, ownOnly, no},
	"GET /v1/agents/{agent}/files":            {no, ownOnly, no},
	"GET /v1/diff":                            {ownOnly, no, no},
	"GET /v1/diff/timeline":                   {ownOnly, no, no},
	"GET /v1/archives":                        {ownOnly, no, no},
	"GET /v1/projects":                        {ownOnly, no, no},
	"GET /v1/projects/{id}":                   {ownOnly, no, no},
	"GET /v1/projects/{id}/time":              {ownOnly, no, no},
	"GET /v1/threads":                         {ownOnly, no, noTasks},
	"GET /v1/jobs":                            {ownOnly, no, ownOnly},
	"GET /v1/jobs/{id}":                       {ownOnly, no, ownOnly},
	"GET /v1/jobs/{id}/log":                   {ownOnly, no, ownOnly},
	"GET /v1/artifacts":                       {ownOnly, no, no},
	"GET /v1/merges":                          {ownOnly, no, no},
	"GET /v1/views/file":                      {ownOnly, ownOnly, no},
	"GET /v1/agents/{agent}/model":            {noTasks, no, no},
	"GET /v1/usage":                           {noTasks, noTasks, no},
	"GET /v1/quota":                           {noTasks, noTasks, no},
	"GET /v1/activity":                        {noTasks, noTasks, no},
	"GET /v1/today":                           {noTasks, no, no},
	"GET /v1/skills":                          {noTasks, no, noTasks},
	"GET /v1/skills/{name}":                   {noTasks, no, noTasks},
	"GET /v1/memory/recall":                   {no, no, noTasks}, // operatorWork decides
	"GET /v1/karmax/tools":                    {no, no, noTasks}, // operatorWork decides
	"GET /v1/approvals/{id}":                  {no, no, noTasks}, // operatorWork decides
	"GET /v1/karmax/notes":                    {no, no, no},
	"GET /v1/hosts":                           {no, no, no},
	"GET /v1/archives/{id...}":                {no, no, no},
	"GET /v1/approvals":                       {no, no, no},
	"GET /v1/approvals/board":                 {no, no, no}, // an admin's, or approvals.view: approvals_test.go
	"GET /v1/approvals/{id}/detail":           {no, no, no},
	"GET /v1/devices":                         {no, noTasks, no}, // one's own alone: notifications_test.go
	"GET /v1/notifications":                   {no, noTasks, no},
	"GET /v1/notifications/settings":          {no, noTasks, no},
	"GET /v1/requests":                        {noTasks, noTasks, no}, // requests_test.go: a lead its project's, a person their own
	"GET /v1/requests/{id}":                   {noTasks, noTasks, no},
	"GET /v1/secrets":                         {no, no, no},
	"GET /v1/secrets/audit":                   {no, no, no},
	"GET /v1/access":                          {no, no, no},
	"GET /v1/access/explain":                  {no, no, no},
	"GET /v1/access/check":                    {no, no, no},
	"GET /v1/access/log":                      {no, no, no},
	"GET /v1/aws":                             {no, no, no},
	"GET /v1/repos":                           {no, no, no},
	"GET /v1/repos/config":                    {no, no, no},
	"GET /v1/desk":                            {no, no, no},
	"GET /v1/board":                           {no, no, no}, // an admin's, or fleet.board: chatdesk_test.go
	"GET /v1/chat/profiles":                   {no, no, no},
	"GET /v1/chat/folders":                    {no, no, no},
	"GET /v1/files/{id}":                      {no, no, no}, // as the chat it is of; an agent has its own task's: chatfiles_test.go
	"GET /v1/chat/files":                      {no, no, no},
	"GET /v1/about":                           {no, no, no},
	"GET /v1/chat/sessions":                   {no, no, no}, // Tailscale and customize.yaml's groups decide: chat_test.go
	"GET /v1/chat/sessions/{id}":              {no, no, no},
	"GET /v1/chat/sessions/{id}/messages":     {no, no, no},
	"GET /v1/chat/sessions/{id}/stream":       {no, no, no},
	"GET /v1/chat/sessions/{id}/tools/{call}": {no, no, no},
	"GET /v1/agents/{slot}/chat":              {no, no, no}, // agents.watch: agentwatch_test.go
	"GET /v1/agents/{slot}/chat/messages":     {no, no, no},
	"GET /v1/agents/{slot}/chat/stream":       {no, no, no},
	"GET /v1/desk/dirs":                       {no, no, no},
	"GET /v1/desk/file":                       {no, no, no},
	"GET /v1/files":                           {no, no, no},
	"GET /v1/files/read":                      {no, no, no},
	"GET /v1/files/preview":                   {no, no, no},
	"GET /v1/files/tar":                       {no, no, no},
	"GET /v1/files/put":                       {no, no, no},
	"GET /v1/files/lan":                       {no, no, no},
	"GET /v1/lan":                             {no, no, no},
	"GET /v1/projects/{id}/skills":            {no, no, no},
	"GET /v1/projects/{id}/conversation":      {no, no, no},
	"GET /v1/views":                           {no, no, no},
	"GET /v1/views/{project}/{name}/data":     {no, no, no},
	"GET /v1/chat/sessions/{id}/access":       {no, no, no}, // devpods_test.go
	"GET /v1/chat/sessions/{id}/backup":       {no, no, no},
	"GET /v1/devpods":                         {no, no, no},
	"GET /v1/claude-tokens":                   {no, no, no},
	"GET /v1/claude-tokens/me":                {no, no, no},
	"GET /v1/people/setup":                    {no, no, no}, // an admin's, or people.setup: people_test.go
	"GET /v1/setup/card":                      {no, no, no}, // an admin's, or people.setup: people_test.go
}

// aim is what a request asks for by name.
type aim struct{ task, agent, project string }

// path fills a route's wildcards and names the same things in its query.
func (a aim) path(route string) string {
	_, p, _ := strings.Cut(route, " ")
	id := a.task
	if strings.Contains(p, "/projects/") {
		id = a.project
	}
	p = strings.NewReplacer("{id}", id, "{id...}", id, "{agent}", a.agent, "{worker}", a.agent, "{project}", a.project, "{name}", "x").Replace(p)
	return p + "?path=x&timeout=1s&task=" + a.task + "&agent=" + a.agent + "&workers=" + a.agent + "&project=" + a.project
}

// unnamed is an answer without the ids it was asked for.
func (a aim) unnamed(rec *httptest.ResponseRecorder) string {
	return fmt.Sprint(rec.Code, " ", strings.NewReplacer(a.task, "<task>", "project "+a.project, "project <project>", `"`+a.project+`"`, "<project>", `\"`+a.project+`\"`, "<project>").Replace(rec.Body.String()))
}

// body is what a write names, each id where some route takes it.
func (a aim) body() string {
	b, _ := json.Marshal(map[string]any{"task": a.task, "agent": a.agent, "to": a.agent, "project": a.project, "on": a.task,
		"text": "x", "brief": "x", "reason": "x", "view": "x", "argv": []string{"x"}, "learned": []string{"none"}})
	return string(b)
}

func bare(route string) string { _, p, _ := strings.Cut(route, " "); return p }

// foreignIn is the first of the tasks a body has something of.
func foreignIn(body string, ids []string) string {
	for _, id := range ids {
		if strings.Contains(body, "of "+id) {
			return id
		}
	}
	return ""
}

// Every GET route of the router's own index, asked by a lead, a guest and an
// agent for another project's or person's task: nothing of it comes back,
// and what is their own does. A route without a decision fails.
func TestEveryReadIsDecidedForALeadAGuestAndAnAgent(t *testing.T) {
	t.Parallel()
	f := newSightFake()
	callers := sightCallers(t, f)
	shop, web := aim{"T-shop", "agent-03", "shop"}, aim{"T-web", "agent-05", "web"}
	pal, friend := aim{"T-pal", "agent-09", "web"}, aim{"T-friend", "agent-10", "friend"}
	routes := map[string]bool{}
	for _, rt := range routeIndex(t, Handler(f, Tokens{Full: "full"}, nil)) {
		if ofAnExtension(rt.Route) {
			continue // extensions_test.go
		}
		if !strings.HasPrefix(rt.Route, "GET ") {
			continue
		}
		routes[rt.Route] = true
		rule, ok := sightRules[rt.Route]
		if !ok {
			t.Errorf("%s: no decision on what a lead, a guest and an agent see of it: add it to sightRules", rt.Route)
			continue
		}
		for _, c := range []struct {
			who, rule string
			mine      aim
			far       []aim
			foreign   []string // T-web is T-web-old too
		}{
			{"lead", rule.lead, shop, []aim{web, friend, pal}, []string{"T-web", "T-pal", "T-friend"}},
			{"guest", rule.guest, friend, []aim{pal, shop, web}, []string{"T-pal", "T-shop", "T-web"}},
			{"agent", rule.agent, shop, []aim{web, pal, friend}, []string{"T-web", "T-pal", "T-friend"}},
		} {
			paths := []string{bare(rt.Route), c.mine.path(rt.Route)}
			for _, a := range c.far {
				paths = append(paths, a.path(rt.Route))
			}
			if strings.Contains(rt.Route, "{") {
				paths = paths[1:]
			}
			for _, p := range paths {
				rec := callers[c.who](p)
				body := rec.Body.String()
				if c.rule == no && rec.Code != 403 {
					t.Errorf("%s as the %s: %d, want 403", p, c.who, rec.Code)
				}
				if id := foreignIn(body, c.foreign); id != "" {
					t.Errorf("%s shows the %s something of %s: %s", p, c.who, id, body)
				}
				if rec.Code != 200 { // a refusal says the name it was asked for
					continue
				}
				for _, id := range c.foreign {
					if strings.Contains(body, id) {
						t.Errorf("%s shows the %s %s: %s", p, c.who, id, body)
					}
				}
			}
			for _, a := range c.far { // somebody else's is answered as what is not there
				there, gone := callers[c.who](a.path(rt.Route)), callers[c.who](aim{"T-none", a.agent, "none"}.path(rt.Route))
				if x, y := a.unnamed(there), (aim{"T-none", a.agent, "none"}).unnamed(gone); there.Code != 200 && x != y {
					t.Errorf("%s as the %s tells what is there: %s, and else %s", rt.Route, c.who, x, y)
				}
			}
			if c.rule != ownOnly {
				continue
			}
			rec := callers[c.who](c.mine.path(rt.Route))
			if rt.Route == "GET /v1/term/{worker}" { // no recorder takes a websocket: it was let through
				if rec.Code == 403 {
					t.Errorf("%s as the %s, its own: 403 %s", rt.Route, c.who, rec.Body)
				}
			} else if rec.Code != 200 || !strings.Contains(rec.Body.String(), c.mine.task) {
				t.Errorf("%s as the %s, its own: %d %s", rt.Route, c.who, rec.Code, rec.Body)
			}
		}
		// The operator's side loses nothing: whatever is anyone's own, it sees of everyone.
		if rule.lead != ownOnly && rule.guest != ownOnly || rt.Route == "GET /v1/inbox" || rt.Route == "GET /v1/term/{worker}" {
			continue
		}
		for _, who := range []string{"operator", "admin", "console"} {
			if who == "console" && !slices.Contains(rt.Scopes, "console") {
				continue
			}
			for _, a := range []aim{shop, web} {
				if rec := callers[who](a.path(rt.Route)); rec.Code != 200 || !strings.Contains(rec.Body.String(), a.task) {
					t.Errorf("%s as the %s: %d without %s: %s", rt.Route, who, rec.Code, a.task, rec.Body)
				}
			}
		}
	}
	for r := range sightRules {
		if !routes[r] {
			t.Errorf("sightRules has %s, which is no route", r)
		}
	}
}

// A lead keeps its project's finished tasks, whoever gave them.
func TestALeadSeesItsProjectsFinishedTasks(t *testing.T) {
	t.Parallel()
	lead := sightCallers(t, newSightFake())["lead"]
	for _, p := range []string{"/v1/diff?task=T-shop-old", "/v1/diff/timeline?task=T-shop-old", "/v1/history?agent=agent-03", "/v1/events",
		"/v1/events?agent=agent-03", "/v1/events?newest=50", "/v1/watch", "/v1/tasks", "/v1/archives", "/v1/jobs", "/v1/jobs/T-shop-old", "/v1/jobs/T-shop-old/log", "/v1/artifacts"} {
		rec := lead(p)
		if body := rec.Body.String(); rec.Code != 200 || !strings.Contains(body, "of T-shop-old") && !strings.Contains(body, `"T-shop-old"`) || strings.Contains(body, "T-web") {
			t.Errorf("%s: %d %s", p, rec.Code, body)
		}
	}
	// On an agent now at its work, the hours before it stay someone else's.
	for _, p := range []string{"/v1/events", "/v1/watch"} {
		if body := lead(p).Body.String(); !strings.Contains(body, "unnamed of T-shop-old") || !strings.Contains(body, "unnamed of T-shop\"") || !strings.Contains(body, "told of T-shop") {
			t.Errorf("%s lacks its own events: %s", p, body)
		}
	}
}

// pagedFake has more events than a page, one in a thousand of them a lead's.
type pagedFake struct{ *sightFake }

func (pagedFake) Events(q daemon.EventsQuery) ([]ledger.Event, error) {
	var out []ledger.Event
	for id := q.After + 1; id <= 3500; id++ {
		task := "T-web"
		if id%1000 == 500 {
			task = "T-shop"
		}
		out = append(out, ledger.Event{ID: id, Agent: "agent-05", Detail: fmt.Sprintf(`{"task":%q}`, task)})
	}
	if q.Newest {
		return out[max(0, len(out)-q.Limit):], nil
	}
	return out[:min(len(out), q.Limit)], nil
}

// A reader that goes on from the last event it was given is not stopped by a page of other people's.
func TestEventsReadOnPastWhatTheyLeaveOut(t *testing.T) {
	t.Parallel()
	h := Handler(pagedFake{newSightFake()}, Tokens{Full: "full", Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
	for q, want := range map[string]string{"after=0": "[500 1500 2500 3500]", "after=0&limit=2": "[500 1500]", "after=1500&limit=1": "[2500]",
		"after=3500": "[]", "newest=2": "[2500 3500]", "newest=1": "[3500]", "newest=9": "[500 1500 2500 3500]"} {
		var evs []ledger.Event
		rec := do(t, h, "GET", "/v1/events?"+q, "lead-token", "")
		if err := json.Unmarshal(rec.Body.Bytes(), &evs); err != nil {
			t.Fatal(err)
		}
		ids := []int64{}
		for _, e := range evs {
			ids = append(ids, e.ID)
		}
		if fmt.Sprint(ids) != want {
			t.Errorf("%s: %v, want %s", q, ids, want)
		}
	}
}

// An agent that goes on to other work while its screen is read is not shown.
func TestAScreenReadAcrossAChangeOfTaskIsNotShown(t *testing.T) {
	t.Parallel()
	for who, a := range map[string][2]string{"lead": {"agent-03", "T-web"}, "guest": {"agent-10", "T-pal"}} {
		for _, p := range []string{"/v1/peek?agent=", "/v1/screens?workers="} {
			f := newSightFake()
			f.reading = func() { f.move(a[0], a[1]) }
			rec := sightCallers(t, f)[who](p + a[0])
			if strings.Contains(rec.Body.String(), "of T-") {
				t.Errorf("%s as the %s: %d %s", p, who, rec.Code, rec.Body)
			}
		}
	}
}

// A lent agent's session outlives its task for a moment: another's stays hidden until the fresh one is up.
func TestAGuestDoesNotSeeTheSessionADoneTaskLeft(t *testing.T) {
	t.Parallel()
	f := newSightFake()
	callers := sightCallers(t, rotatingFake(f))
	if rec := callers["guest"]("/v1/peek?agent=agent-09"); rec.Code != 403 {
		t.Errorf("peek: %d %s", rec.Code, rec.Body)
	}
	if rec := callers["guest"]("/v1/status"); strings.Contains(rec.Body.String(), "session of T-pal") {
		t.Errorf("status: %s", rec.Body)
	}
}

func rotatingFake(f *sightFake) *sightFake { f.rotating = "agent-09"; return f }

// A watch answers with what the caller may see when it answers, not when it began.
func TestAnOpenWatchStopsShowingAnAgentThatMovedOn(t *testing.T) {
	t.Parallel()
	for who, a := range map[string][2]string{"lead": {"agent-03", "T-web"}, "guest": {"agent-10", "T-pal"}} {
		f := newSightFake()
		ask := sightCallers(t, f)[who]
		if body := ask("/v1/watch").Body.String(); !strings.Contains(body, "session of") {
			t.Errorf("the %s's own agent: %s", who, body)
		}
		f.move(a[0], a[1])
		if body := ask("/v1/watch").Body.String(); strings.Contains(body, "session of") {
			t.Errorf("the %s still sees %s: %s", who, a[0], body)
		}
	}
}

// An open stream of a lent agent ends when the agent goes on to another's
// task; the operator's stays.
func TestAnOpenStreamEndsWhenTheAgentMovesOn(t *testing.T) {
	// Not parallel: sets termFake, which every fake fleet shares.
	fakeDocker(t)
	f := newSightFake()
	asGuest := sightHandlers(t, f)
	srv := httptest.NewServer(asGuest)
	t.Cleanup(srv.Close)
	opSrv := httptest.NewServer(Handler(f, Tokens{Full: "full"}, nil))
	t.Cleanup(opSrv.Close)
	for _, mode := range []string{"watch", "type", "shell"} {
		f.move("agent-10", "T-friend")
		op, _, err := dialTerm(t, opSrv, "/v1/term/agent-10?mode=watch", "full")
		if err != nil {
			t.Fatal(err)
		}
		op.until("the operator's hello", frameOf(fleetapi.FrameHello))
		s, _, err := dialTerm(t, srv, "/v1/term/agent-10?mode="+mode, "")
		if err != nil {
			t.Fatal(err)
		}
		s.until("hello", frameOf(fleetapi.FrameHello))
		time.Sleep(2 * sightEvery)
		if frameOf(fleetapi.FrameError)("", s.frames()) {
			t.Fatalf("%s: ended while the agent is on the guest's own task: %+v", mode, s.frames())
		}
		f.move("agent-10", "T-pal")
		s.until("the end", frameOf(fleetapi.FrameError))
		select { // and the socket is closed: nothing follows
		case <-waitClosed(s):
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the stream is still open", mode)
		}
		if frameOf(fleetapi.FrameError)("", op.frames()) {
			t.Fatalf("the operator's stream ended too: %+v", op.frames())
		}
	}

	f.move("agent-10", "T-friend")
	f.reading = func() { f.move("agent-10", "T-pal") }
	for _, c := range []struct{ method, path string }{{"GET", "files?path=/work/long"}, {"PUT", "files?path=/work/long"}, {"POST", "rsh?arg=/work/long"}} {
		f.move("agent-10", "T-friend")
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- tdo(t, asGuest, c.method, "/v1/agents/agent-10/"+c.path, friendIP, "", "") }()
		select {
		case rec := <-done:
			if !strings.Contains(rec.Header().Get("X-Fleet-Error")+rec.Body.String(), errMovedOn.Error()) {
				t.Errorf("%s %s ended with %d %q %s", c.method, c.path, rec.Code, rec.Header().Get("X-Fleet-Error"), rec.Body)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("%s %s goes on", c.method, c.path)
		}
	}
}

func waitClosed(s *sock) <-chan struct{} {
	c := make(chan struct{})
	go func() {
		defer close(c)
		for range s.up {
		}
	}()
	return c
}

// sightHandlers is the guest's side of sightCallers for a real server: every
// connection is the guest's device.
func sightHandlers(t *testing.T, f *sightFake) http.Handler {
	h := sightTailnet(t, f)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr, r.Host = friendIP+":40001", "kali.tailnet-example.ts.net:7878"
		h.ServeHTTP(w, r)
	})
}

// A run refused for want of a free agent says why without the ids of other people's tasks.
type busyFake struct{ *sightFake }

func (busyFake) Run(context.Context, daemon.RunRequest, time.Time) (daemon.RunReply, error) {
	return daemon.RunReply{}, &daemon.NoFreeAgent{Candidates: []daemon.Candidate{{Agent: "agent-05", Why: "working on T-web"}, {Agent: "agent-03", Why: "holds open task T-shop"}}}
}

func TestARefusedRunNamesNobodyElsesTask(t *testing.T) {
	t.Parallel()
	h := Handler(busyFake{newSightFake()}, Tokens{Full: "full", Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
	full, lead := do(t, h, "POST", "/v1/run", "full", `{"brief":"x"}`), do(t, h, "POST", "/v1/run", "lead-token", `{"brief":"x"}`)
	if !strings.Contains(full.Body.String(), "working on T-web") {
		t.Errorf("the operator: %s", full.Body)
	}
	if b := lead.Body.String(); lead.Code != full.Code || strings.Contains(b, "T-web") || !strings.Contains(b, "open task T-shop") {
		t.Errorf("a lead: %d (the operator's %d) %s", lead.Code, full.Code, b)
	}
}

// Another's work on an agent is refused before a terminal opens, a file is read or a screen is captured.
func TestAnAgentAtWorkForAnotherIsNotOpened(t *testing.T) {
	t.Parallel()
	f := newSightFake()
	captured := make(chan string, 99)
	f.reading = func() { captured <- "read" }
	callers := sightCallers(t, f)
	for _, p := range []string{"/v1/term/agent-09?mode=watch", "/v1/term/agent-09?mode=type", "/v1/term/agent-09?mode=shell",
		"/v1/agents/agent-09/files?path=/work", "/v1/peek?agent=agent-09"} {
		if rec := callers["guest"](p); rec.Code != 403 {
			t.Errorf("%s as the guest: %d %s", p, rec.Code, rec.Body)
		}
	}
	callers["guest"]("/v1/screens?workers=agent-09")
	callers["lead"]("/v1/screens?workers=agent-05")
	if n := len(captured); n != 0 {
		t.Errorf("%d screens were read", n)
	}
}

type strayFake struct{ *sightFake }

func (strayFake) Events(daemon.EventsQuery) ([]ledger.Event, error) {
	return []ledger.Event{{ID: 1, Agent: "agent-07", At: at(1), Kind: "fleet.prompt", Detail: `{"text":"of nobody knows what"}`}}, nil
}

// An event no task can be found for is not a lead's.
func TestALeadDoesNotSeeAnEventOfNoKnownTask(t *testing.T) {
	t.Parallel()
	h := Handler(strayFake{newSightFake()}, Tokens{Full: "full", Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
	if b := do(t, h, "GET", "/v1/events", "lead-token", "").Body.String(); strings.Contains(b, "nobody knows") {
		t.Errorf("a lead: %s", b)
	}
	if b := do(t, h, "GET", "/v1/events", "full", "").Body.String(); !strings.Contains(b, "nobody knows") {
		t.Errorf("the operator: %s", b)
	}
}

// itself is a write that names nobody else's task or agent, or one the
// daemon decides: a word to a peer, a question, the agent's own block or job.
const itself = "itself"

// actRules is the decision for every route that writes: may a lead, a guest
// or an agent do it to what is their own (ownOnly) or not at all (no). ids
// are what the route takes: each of them alone, somebody else's, is refused.
// Whether an agent named for new work is free, the daemon decides as it
// takes it (daemon.AssignFree, place).
var actRules = map[string]struct{ lead, guest, agent, ids string }{
	"POST /v1/tell":                                      {ownOnly, no, itself, "agent"},
	"POST /v1/ask":                                       {no, no, itself, ""},
	"POST /v1/assign":                                    {ownOnly, no, no, "task"},
	"POST /v1/run":                                       {ownOnly, ownOnly, no, "task"},
	"POST /v1/done":                                      {ownOnly, ownOnly, no, "task"},
	"POST /v1/tasks/{id}/followup":                       {ownOnly, ownOnly, no, "task"},
	"POST /v1/tasks/{id}/cancel":                         {ownOnly, ownOnly, no, "task"},
	"POST /v1/tasks/{id}/brief":                          {ownOnly, ownOnly, no, "task"},
	"POST /v1/tasks/{id}/answer":                         {ownOnly, ownOnly, ownOnly, "task"},
	"PUT /v1/agents/{agent}/files":                       {no, ownOnly, no, "agent"},
	"POST /v1/agents/{agent}/rsh":                        {no, ownOnly, no, "agent"},
	"POST /v1/projects/{id}/import":                      {ownOnly, no, no, "project"},
	"POST /v1/projects/{id}/dispatch":                    {ownOnly, no, no, "project"},
	"POST /v1/projects/{id}/task":                        {ownOnly, no, no, "project"},
	"POST /v1/threads":                                   {ownOnly, no, itself, "agent"},
	"POST /v1/block":                                     {itself, no, itself, ""},
	"POST /v1/park":                                      {itself, no, itself, ""},
	"POST /v1/jobs":                                      {itself, no, itself, ""},
	"POST /v1/jobs/{id}/cancel":                          {ownOnly, no, ownOnly, "task"}, // these jobs have their task's id
	"POST /v1/merges":                                    {ownOnly, no, no, "project"},   // the task is looked for in the project (daemon.mergeTarget)
	"POST /v1/views/run":                                 {no, ownOnly, no, "project"},
	"POST /v1/artifacts":                                 {no, no, itself, ""},
	"POST /v1/memory/suggest":                            {no, no, itself, ""},
	"POST /v1/karmax/call":                               {no, no, itself, ""},
	"POST /v1/secrets/{name}/read":                       {no, no, itself, ""},
	"POST /v1/karmax/ask":                                {no, no, no, ""},
	"POST /v1/rotate":                                    {no, no, no, ""},
	"POST /v1/enable":                                    {no, no, no, ""},
	"POST /v1/agents/{agent}/model":                      {no, no, no, ""},
	"POST /v1/restore":                                   {no, no, no, ""},
	"POST /v1/quota/refresh":                             {no, no, no, ""},
	"POST /v1/prompt":                                    {no, no, no, ""},
	"DELETE /v1/archives":                                {no, no, no, ""},
	"POST /v1/hosts":                                     {no, no, no, ""},
	"DELETE /v1/hosts/{name}":                            {no, no, no, ""},
	"POST /v1/cleanup":                                   {no, no, no, ""},
	"POST /v1/cleanup/release":                           {no, no, no, ""},
	"POST /v1/secrets":                                   {no, no, no, ""},
	"POST /v1/secrets/{name}/grant":                      {no, no, no, ""},
	"POST /v1/secrets/{name}/revoke":                     {no, no, no, ""},
	"DELETE /v1/secrets/{name}":                          {no, no, no, ""},
	"POST /v1/approvals/{id}/approve":                    {no, no, no, ""},
	"POST /v1/approvals/{id}/deny":                       {no, no, no, ""},
	"POST /v1/approvals/{id}/decide":                     {no, no, no, ""}, // an admin's, or approvals.decide: approvals_test.go
	"POST /v1/notifications/send":                        {no, no, no, ""}, // an admin's, or notify.send: notifications_test.go
	"POST /v1/devices":                                   {no, itself, no, ""},
	"DELETE /v1/devices":                                 {no, itself, no, ""}, // by the token, which only its phone knows: notifications_test.go
	"DELETE /v1/devices/{id}":                            {no, itself, no, ""},
	"POST /v1/notifications/read":                        {no, itself, no, ""},
	"PUT /v1/notifications/settings":                     {no, itself, no, ""},
	"POST /v1/approvals/{id}/callback":                   {no, no, no, ""},
	"POST /v1/requests":                                  {itself, no, no, ""}, // requests_test.go: for its own project alone
	"POST /v1/requests/{id}/answer":                      {no, itself, no, ""},
	"POST /v1/requests/{id}/withdraw":                    {itself, no, no, ""},
	"POST /v1/requests/{id}/change":                      {itself, no, no, ""},
	"POST /v1/requests/{id}/chat":                        {no, no, no, ""},
	"PUT /v1/projects/{id}/contacts":                     {no, no, no, "project"},
	"POST /v1/access":                                    {no, no, no, ""},
	"PUT /v1/lan/key":                                    {no, no, no, ""},
	"DELETE /v1/lan/key":                                 {no, no, no, ""},
	"POST /v1/access/check":                              {no, no, no, ""},
	"POST /v1/up":                                        {no, no, no, ""},
	"POST /v1/down":                                      {no, no, no, ""},
	"POST /v1/render":                                    {no, no, no, ""},
	"POST /v1/repos/trust":                               {no, no, no, ""},
	"POST /v1/desk":                                      {no, no, no, ""},
	"PATCH /v1/desk/{name}":                              {no, no, no, ""},
	"DELETE /v1/desk/{name}":                             {no, no, no, ""},
	"POST /v1/desk/{name}/tell":                          {no, no, no, ""},
	"POST /v1/desk/workspaces":                           {no, no, no, ""},
	"PATCH /v1/desk/workspaces/{id}":                     {no, no, no, ""},
	"DELETE /v1/desk/workspaces/{id}":                    {no, no, no, ""},
	"POST /v1/desk/paste":                                {no, no, no, ""},
	"POST /v1/files/op":                                  {no, no, no, ""},
	"PUT /v1/files/put":                                  {no, no, no, ""},
	"PUT /v1/files/untar":                                {no, no, no, ""},
	"POST /v1/projects/{id}/skills":                      {no, no, no, ""},
	"DELETE /v1/projects/{id}/skills/{name}":             {no, no, no, ""},
	"POST /v1/projects":                                  {no, no, no, ""},
	"POST /v1/projects/{id}/close":                       {no, no, no, ""},
	"POST /v1/projects/{id}/reopen":                      {no, no, no, ""},
	"POST /v1/projects/{id}/lead":                        {no, no, no, ""},
	"POST /v1/chat/sessions":                             {no, no, no, ""},
	"POST /v1/files":                                     {no, no, no, ""}, // chatfiles_test.go
	"POST /v1/files/{id}/done":                           {no, no, no, ""},
	"POST /v1/chat/sessions/{id}/messages":               {no, no, no, ""},
	"POST /v1/chat/sessions/{id}/answer":                 {no, no, no, ""},
	"POST /v1/chat/sessions/{id}/settings":               {no, no, no, ""},
	"POST /v1/chat/sessions/{id}/stop":                   {no, no, no, ""},
	"POST /v1/chat/sessions/{id}/read":                   {no, no, no, ""},
	"POST /v1/agents/{slot}/chat/messages":               {no, no, no, ""}, // agents.steer: agentwatch_test.go
	"POST /v1/agents/{slot}/chat/answer":                 {no, no, no, ""},
	"DELETE /v1/chat/sessions/{id}":                      {no, no, no, ""},
	"PATCH /v1/chat/sessions/{id}":                       {no, no, no, ""},
	"PUT /v1/chat/sessions/{id}/access":                  {no, no, no, ""},
	"DELETE /v1/chat/sessions/{id}/access":               {no, no, no, ""},
	"POST /v1/chat/sessions/{id}/access/{ask}":           {no, no, no, ""},
	"PUT /v1/chat/sessions/{id}/backup":                  {no, no, no, ""},
	"DELETE /v1/devpods/{owner}":                         {no, no, no, ""},
	"PUT /v1/claude-tokens/me":                           {no, no, no, ""},
	"POST /v1/setup/card":                                {no, no, no, ""}, // a person's own: people_test.go
	"DELETE /v1/claude-tokens/{login}":                   {no, no, no, ""},
	"PUT /v1/claude-tokens/{login}/agent":                {no, no, no, ""},
	"DELETE /v1/claude-tokens/{login}/agent":             {no, no, no, ""},
	"POST /v1/merges/cancel":                             {no, no, no, ""},
	"DELETE /v1/chat/sessions/{id}/messages/{message}":   {no, no, no, ""},
	"POST /v1/chat/sessions/{id}/messages/{message}/out": {no, no, no, ""},
}

// Every route that writes, asked by a lead, a guest and an agent for each
// other's: it is refused in the words for what is not there, and nothing
// reaches the fleet. A route without a decision fails.
func TestEveryWriteIsDecidedForALeadAGuestAndAnAgent(t *testing.T) {
	t.Parallel()
	f := newSightFake()
	send := sightSenders(t, f)
	did := func(do func()) []string {
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		do()
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Clone(f.calls)
	}
	shop, web := aim{"T-shop", "agent-03", "shop"}, aim{"T-web", "agent-05", "web"}
	pal, friend := aim{"T-pal", "agent-09", "web"}, aim{"T-friend", "agent-10", "friend"}
	routes := map[string]bool{}
	for _, rt := range routeIndex(t, Handler(f, Tokens{Full: "full"}, nil)) {
		if ofAnExtension(rt.Route) {
			continue // extensions_test.go
		}
		method, _, _ := strings.Cut(rt.Route, " ")
		if method == "GET" {
			continue
		}
		routes[rt.Route] = true
		rule, ok := actRules[rt.Route]
		if !ok {
			t.Errorf("%s: no decision on who may do it to what: add it to actRules", rt.Route)
			continue
		}
		for _, c := range []struct {
			who, rule string
			mine      aim
			far       []aim
		}{
			{"lead", rule.lead, shop, []aim{web, friend, pal}},
			{"guest", rule.guest, friend, []aim{pal, shop, web}},
			{"agent", rule.agent, shop, []aim{web, pal, friend}},
		} {
			if c.who == "agent" && rt.Route == "POST /v1/tasks/{id}/answer" {
				c.mine = aim{"T-asked", "agent-07", "shop"}
			}
			if c.who == "guest" && rt.Route == "POST /v1/run" {
				c.mine.project = "" // a guest's run is in none
			}
			ask := func(a aim) (rec *httptest.ResponseRecorder, calls []string) {
				calls = did(func() { rec = send[c.who](method, a.path(rt.Route), a.body()) })
				return rec, calls
			}
			switch c.rule {
			case no:
				for _, a := range append(c.far, c.mine) {
					if rec, calls := ask(a); rec.Code != 403 && rt.Route != "POST /v1/approvals/{id}/callback" && rt.Route != "POST /v1/requests/{id}/chat" || rec.Code == 200 || len(calls) > 0 { // the callbacks are a 404 off their listener
						t.Errorf("%s as the %s: %d, did %q, want 403", rt.Route, c.who, rec.Code, calls)
					}
				}
			case ownOnly:
				if rec, calls := ask(c.mine); rec.Code != 200 || len(calls) == 0 {
					t.Errorf("%s as the %s, its own: %d %s, did %q", rt.Route, c.who, rec.Code, rec.Body, calls)
				}
				for _, a := range c.far {
					x, none := c.mine, c.mine
					switch rule.ids {
					case "task":
						x.task, none.task = a.task, "T-none"
					case "agent":
						x.agent, none.agent = a.agent, a.agent
					case "project":
						x.project, none.project = a.project, "none"
					}
					rec, calls := ask(x)
					if rec.Code != 403 || len(calls) > 0 {
						t.Errorf("%s as the %s on %+v: %d %s, did %q, want 403", rt.Route, c.who, x, rec.Code, rec.Body, calls)
					}
					if rt.Route == "POST /v1/assign" || rt.Route == "POST /v1/run" {
						continue // an id that is not there is a new task's
					}
					if gone, _ := ask(none); x.unnamed(rec) != none.unnamed(gone) {
						t.Errorf("%s as the %s tells what is there: %s, and else %s", rt.Route, c.who, x.unnamed(rec), none.unnamed(gone))
					}
				}
			}
		}
		if rule.lead == ownOnly || rule.guest == ownOnly { // the operator may on everyone's
			for _, a := range []aim{shop, web} {
				for _, who := range []string{"operator", "admin"} {
					var rec *httptest.ResponseRecorder
					if calls := did(func() {
						rec = send[who](method, a.path(rt.Route), strings.Replace(a.body(), "{", `{"from":"operator",`, 1))
					}); rec.Code != 200 || len(calls) == 0 {
						t.Errorf("%s as the %s on %+v: %d %s, did %q", rt.Route, who, a, rec.Code, rec.Body, calls)
					}
				}
			}
		}
	}
	for r := range actRules {
		if !routes[r] {
			t.Errorf("actRules has %s, which is no route", r)
		}
	}
}

// A lead assigns through the check that the agent is free; the operator over anything.
func TestALeadAssignsOnlyToTheFree(t *testing.T) {
	t.Parallel()
	f := newSightFake()
	send := sightSenders(t, f)
	send["lead"]("POST", "/v1/assign", `{"agent":"agent-05","task":"T-new","brief":"x"}`)
	send["operator"]("POST", "/v1/assign", `{"agent":"agent-05","task":"T-new","brief":"x"}`)
	if got, want := strings.Join(f.calls, "|"), "assign to the free agent-05 T-new lead-shop x|assign agent-05 T-new operator x"; got != want {
		t.Errorf("did %q, want %q", got, want)
	}
}

// A session that was given somebody else's task keeps its screen hidden, whatever the agent does now.
func TestASessionThatHeldAnothersTaskIsNotShown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		who, agent, now, before string
		want                    bool
	}{
		{"lead", "agent-03", "T-shop", "T-web-old", false},
		{"lead", "agent-03", "T-shop", "T-shop-old", true},
		{"lead", "agent-03", "T-shop", "T-web-never", true}, // its brief never got there
		{"guest", "agent-10", "T-friend", "T-pal-old", false},
		{"guest", "agent-10", "T-friend", "T-friend-old", true},
		{"operator", "agent-03", "T-shop", "T-web-old", true},
	} {
		f := newSightFake()
		callers := sightCallers(t, f)
		f.extra = []ledger.Event{{ID: 80, Agent: c.agent, Kind: "fleet.assign", Session: "session of " + c.now, Detail: `{"task":"` + c.before + `"}`},
			{ID: 81, Agent: c.agent, Kind: "fleet.assign", Session: "one before", Detail: `{"task":"T-web-old"}`}}
		for _, p := range []string{"/v1/peek?agent=", "/v1/screens?workers="} {
			if rec := callers[c.who](p + c.agent); strings.Contains(rec.Body.String(), "of "+c.now) != c.want {
				t.Errorf("%s%s as the %s after %s: %d %s", p, c.agent, c.who, c.before, rec.Code, rec.Body)
			}
		}
	}
}

// A ledger that does not answer is a no, and an error where a cursor would pass the events by.
func TestALedgerThatCannotBeReadIsANo(t *testing.T) {
	t.Parallel()
	f := newSightFake()
	callers := sightCallers(t, f)
	f.broken = errors.New("database is locked")
	for _, who := range []string{"guest", "lead"} {
		if rec := callers[who]("/v1/events"); rec.Code != 500 || strings.Contains(rec.Body.String(), "of T-") {
			t.Errorf("events as the %s: %d %s", who, rec.Code, rec.Body)
		}
		if rec := callers[who]("/v1/watch"); strings.Contains(rec.Body.String(), "unnamed of") {
			t.Errorf("the watch as the %s: %s", who, rec.Body)
		}
	}
	f.rotating = "agent-09"
	if rec := callers["guest"]("/v1/peek?agent=agent-09"); rec.Code != 403 {
		t.Errorf("peek: %d %s", rec.Code, rec.Body)
	}
	if rec := callers["guest"]("/v1/status"); strings.Contains(rec.Body.String(), "session of T-pal") {
		t.Errorf("status: %s", rec.Body)
	}
}

type unfiledFake struct {
	*sightFake
	err error
}

func (f unfiledFake) TaskAgent(id string) (*ledger.Task, error) {
	return &ledger.Task{ID: id, Agent: "agent-03", Assigner: "lead-shop"}, nil
}
func (f unfiledFake) TaskFiled(string) (string, error) { return "", f.err }

// Which project a task is in is not guessed when the ledger does not say.
func TestATaskOfNoKnownProjectIsNotALeads(t *testing.T) {
	t.Parallel()
	for _, err := range []error{nil, errors.New("database is locked")} {
		h := Handler(unfiledFake{newSightFake(), err}, Tokens{Full: "full", Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
		if rec := do(t, h, "GET", "/v1/diff?task=T-loose", "lead-token", ""); (rec.Code == 200) != (err == nil) {
			t.Errorf("with %v: %d %s", err, rec.Code, rec.Body)
		}
	}
}

// Long after a task has closed, what its agent does is not the task's.
func TestEventsLongAfterATaskAreNotItsOwn(t *testing.T) {
	t.Parallel()
	f := newSightFake()
	f.extra = []ledger.Event{{ID: 80, Agent: "agent-09", At: at(22), Kind: "SessionEnd", Detail: `{"text":"soon after"}`},
		{ID: 81, Agent: "agent-09", At: at(45), Kind: "fleet.prompt", Detail: `{"text":"long after"}`}}
	if b := sightCallers(t, f)["guest"]("/v1/events").Body.String(); !strings.Contains(b, "soon after") || strings.Contains(b, "long after") {
		t.Errorf("the guest: %s", b)
	}
}

// The event of a superseded task names the one that came next.
func TestASupersededTaskDoesNotNameAnothersNext(t *testing.T) {
	t.Parallel()
	f := newSightFake()
	f.extra = []ledger.Event{{ID: 80, Agent: "agent-03", Kind: "fleet.superseded", Detail: `{"task":"T-shop-old","by":"T-web-old"}`},
		{ID: 81, Agent: "agent-03", Kind: "fleet.superseded", Detail: `{"task":"T-shop-old","by":"T-shop"}`}}
	callers := sightCallers(t, f)
	for _, p := range []string{"/v1/events", "/v1/watch"} {
		if b := callers["lead"](p).Body.String(); strings.Contains(b, "T-web-old") || !strings.Contains(b, `\"by\":\"T-shop\"`) && !strings.Contains(b, `"by":"T-shop"`) {
			t.Errorf("%s: %s", p, b)
		}
	}
}

type warnedFake struct{ *sightFake }

func (warnedFake) Warnings() []string { return []string{"agent-05 is not set up"} }
func (f warnedFake) Snapshot(now time.Time, all bool, agents []string, me fleetapi.Me) *fleetapi.Snapshot {
	s := f.sightFake.Snapshot(now, all, agents, me)
	for i := range s.Quota { // one account, one host for all
		s.Quota[i].Agents = []string{"agent-03", "agent-05"}
	}
	s.Hosts = []fleetapi.Host{{Name: "kali", Containers: []fleetapi.Container{{Agent: "agent-03"}, {Agent: "agent-05"}}}, {Name: "pc2", Containers: []fleetapi.Container{{Agent: "agent-05"}}}}
	return s
}

// A lead's watch is a lead's: its agents' hosts and accounts, nobody else's names, no knocks.
func TestALeadsWatchNamesNoOtherAgents(t *testing.T) {
	t.Parallel()
	h := Handler(warnedFake{newSightFake()}, Tokens{Full: "full", Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
	op, lead := snapshotOf(t, do(t, h, "GET", "/v1/watch", "full", "")), snapshotOf(t, do(t, h, "GET", "/v1/watch", "lead-token", ""))
	if op.Me.Role != fleetapi.RoleAdmin || op.Knocks != 4 || len(op.Hosts) != 2 || len(op.Quota) != 4 {
		t.Errorf("the operator's: %+v", op)
	}
	if lead.Me.Role != fleetapi.RoleLead || lead.Me.Name != "lead-shop" || lead.Knocks != 0 {
		t.Errorf("a lead is %+v with %d knocks", lead.Me, lead.Knocks)
	}
	if len(lead.Hosts) != 1 || lead.Hosts[0].Name != "kali" || len(lead.Hosts[0].Containers) != 1 || lead.Hosts[0].Containers[0].Agent != "agent-03" {
		t.Errorf("a lead's hosts: %+v", lead.Hosts)
	}
	if len(lead.Quota) != 1 || !slices.Equal(lead.Quota[0].Agents, []string{"agent-03"}) {
		t.Errorf("a lead's accounts: %+v", lead.Quota)
	}
	if b := do(t, h, "GET", "/v1/status", "lead-token", "").Body.String(); strings.Contains(b, "not set up") {
		t.Errorf("a lead's status: %s", b)
	}
	if b := do(t, h, "GET", "/v1/status", "full", "").Body.String(); !strings.Contains(b, "not set up") {
		t.Errorf("the operator's status: %s", b)
	}
}

type takenFake struct{ *sightFake }

var errTaken = fmt.Errorf("%w: agent-05 is not free: working on T-web; agent-03: holds open task T-shop", daemon.ErrConflict)

func (takenFake) Run(context.Context, daemon.RunRequest, time.Time) (daemon.RunReply, error) {
	return daemon.RunReply{}, errTaken
}
func (takenFake) AssignFree(context.Context, string, string, string, string, time.Time) error {
	return errTaken
}
func (takenFake) DispatchPlanTask(context.Context, string, string, time.Time) (*fleetapi.PlanTask, error) {
	return nil, errTaken
}
func (takenFake) RequestMerge(context.Context, fleetapi.MergeRequest, time.Time) (*fleetapi.Merge, error) {
	return nil, errTaken
}

// Every refusal that says why an agent is not free leaves other people's task ids out, and is the same refusal.
func TestARefusalNamesNobodyElsesTask(t *testing.T) {
	t.Parallel()
	h := Handler(takenFake{newSightFake()}, Tokens{Full: "full", Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
	for _, p := range []string{"/v1/run", "/v1/assign", "/v1/projects/shop/dispatch", "/v1/merges"} {
		rec := do(t, h, "POST", p, "lead-token", `{"brief":"x","agent":"agent-05","task":"T-shop","project":"shop","learned":["none"]}`)
		if b := rec.Body.String(); rec.Code != 409 || strings.Contains(b, "T-web") || !strings.Contains(b, "working on (not yours)") || !strings.Contains(b, "open task T-shop") {
			t.Errorf("%s: %d %s", p, rec.Code, b)
		}
	}
	if b := do(t, h, "POST", "/v1/run", "full", `{"brief":"x"}`).Body.String(); !strings.Contains(b, "working on T-web") {
		t.Errorf("the operator: %s", b)
	}
}

// An open stream looks at memory; the ledger is asked again only when the agent's work has changed.
func TestAnOpenStreamAsksTheLedgerOnlyOnAChange(t *testing.T) {
	t.Parallel()
	f := newSightFake()
	long := make(chan struct{})
	f.reading = func() { close(long) }
	asGuest := sightHandlers(t, f)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tdo(t, asGuest, "GET", "/v1/agents/agent-10/files?path=/work/long", friendIP, "", "")
	}()
	<-long
	count := func() (int, int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.looked, f.statuses
	}
	until := func(n int) {
		t.Helper()
		for range 100 {
			if l, _ := count(); l >= n {
				return
			}
			time.Sleep(sightEvery / 5)
		}
		t.Fatal("the stream looks no more")
	}
	until(2)
	l, before := count()
	until(l + 4)
	if _, after := count(); after != before {
		t.Errorf("the ledger was asked %d times with nothing changed", after-before)
	}
	f.move("agent-10", "T-friend-old") // its own still
	l, _ = count()
	until(l + 3)
	if _, after := count(); after != before+1 {
		t.Errorf("after one change it was asked %d times", after-before)
	}
	f.move("agent-10", "T-pal")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream goes on")
	}
}
