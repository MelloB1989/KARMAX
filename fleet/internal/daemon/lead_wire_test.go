package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tui/views"
)

// homeDesk is a fakeDesk that says where its Claude Code lives, starts sessions at a set time and refuses the
// first tells (Claude Code still starting).
type homeDesk struct {
	*fakeDesk
	claude  string
	mu      sync.Mutex
	created time.Time
	refuse  int
	busy    bool
}

func (d *homeDesk) setBusy(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.busy = on
}

func (d *homeDesk) InstallSkill(ctx context.Context, user, name string, body []byte) error {
	return (&desk.Manager{ClaudeDir: d.claude}).InstallSkill(ctx, user, name, body)
}

func (d *homeDesk) List(ctx context.Context, n int) (fleetapi.DeskList, error) {
	l, err := d.fakeDesk.List(ctx, n)
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range l.Sessions {
		l.Sessions[i].Created, l.Sessions[i].Busy = d.created, d.busy
	}
	return l, err
}

func (d *homeDesk) Tell(ctx context.Context, name, from, text string) error {
	d.mu.Lock()
	if d.refuse > 0 {
		d.refuse--
		d.mu.Unlock()
		return errors.New("no Claude Code in it is taking messages (still starting)")
	}
	d.mu.Unlock()
	return d.fakeDesk.Tell(ctx, name, from, text)
}

func leadFleet(t *testing.T, refuse int) (*Fleet, map[string]*box, *homeDesk, *fakeRepo) {
	t.Helper()
	f, boxes, d, repo := projectFleet(t, "")
	f.cfg.Projects.AutoDispatch = ptr(false)
	hd := &homeDesk{fakeDesk: d, claude: filepath.Join(t.TempDir(), ".claude"), created: t0, refuse: refuse}
	f.SetLeadDesk(hd)
	f.leadBriefTries, f.leadBriefEvery = 5, time.Millisecond
	return f, boxes, hd, repo
}

func sampleFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "examples", "sample-project", rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A lead gets the fleet-lead skill beside the others in its desk's ~/.claude/skills, and its brief once per session.
func TestLeadSkillAndBriefOncePerSession(t *testing.T) {
	t.Parallel()
	f, _, d, repo := leadFleet(t, 2)
	other := filepath.Join(d.claude, "skills", "fleet-agent", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo.set("c1", "plan.yaml", sampleFile(t, "plan.yaml"))
	ctx := context.Background()
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "wordcount", Repo: "wordcount", Plan: "plan.yaml"}, t0); err != nil {
		t.Fatal(err)
	}
	f.Settle()

	if b, err := os.ReadFile(filepath.Join(d.claude, "skills", "fleet-lead", "SKILL.md")); err != nil || !bytes.Equal(b, leadSkill) {
		t.Fatalf("fleet-lead skill: %v", err)
	}
	if b, _ := os.ReadFile(other); string(b) != "mine" {
		t.Fatalf("another skill was touched: %q", b)
	}
	if !bytes.HasPrefix(leadSkill, []byte("---\nname: fleet-lead\n")) {
		t.Fatalf("the embedded skill has no front matter")
	}
	if !bytes.Contains(leadSkill, []byte("`fleetctl done --task <id>`")) {
		t.Error("the skill does not tell the lead to close finished tasks")
	}

	briefs := d.briefs()
	if len(briefs) != 1 {
		t.Fatalf("briefs after 2 refused tells: %q", briefs)
	}
	for _, want := range []string{"lead-wordcount: ", "project wordcount", "plan.yaml", "base main", "fleet-lead skill",
		"The operator approves the breakdown and every spec change", "fleetctl project show wordcount"} {
		if !strings.Contains(briefs[0], want) {
			t.Errorf("brief lacks %q: %s", want, briefs[0])
		}
	}

	// Another tell, a fresh fleetd and another brief attempt send none again.
	p, err := f.db.Project("wordcount")
	if err != nil {
		t.Fatal(err)
	}
	f.tellLead(ctx, *p, "m1 is ready", t0)
	if err := f.briefLead(ctx, *p); err != nil {
		t.Fatal(err)
	}
	if n := len(d.briefs()); n != 1 {
		t.Fatalf("briefed %d times in one session", n)
	}
	if told := d.toldLead(); !slices.Equal(told, []string{"lead-wordcount: m1 is ready"}) {
		t.Fatalf("told: %q", told)
	}

	// A new desk session is a new lead conversation: it is briefed, before what fleetd tells it.
	d.mu.Lock()
	d.created = t0.Add(time.Hour)
	d.mu.Unlock()
	f.tellLead(ctx, *p, "m2 is ready", t0)
	if n := len(d.briefs()); n != 2 {
		t.Fatalf("a new session was briefed %d times", n-1)
	}
	if last := d.fakeDesk.told[len(d.fakeDesk.told)-1]; last != "lead-wordcount: m2 is ready" {
		t.Fatalf("the tell came before the brief: %q", d.fakeDesk.told)
	}
}

// A desk that installs no skills gets none written anywhere.
func TestLeadSkillNeedsTheDesksHome(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, "")
	if err := f.installLeadSkill(context.Background(), &fakeDesk{}); err != nil {
		t.Fatal(err)
	}
}

// Views come from views.dir/<project>, then the repo's views.repo_dir; a name is the first's, a {{ in a shell's
// script is refused, and the sample's views parse and fill {{project.*}}.
func TestViewListReadsBothDirs(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.cfg.Code, f.cfg.Views.Dir = filepath.Join("..", "..", "examples"), t.TempDir()
	f.cfg.Views.RepoDir = "views"
	write := func(name, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(f.cfg.Views.Dir, "wordcount"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.cfg.Views.Dir, "wordcount", name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("board.yaml", "title: My board\norder: 0\nsource: {fleet: tasks}\n")
	write("where.yaml", "title: Where\norder: 3\nsource: {command: [ls, \"{{project.repo}}\"]}\n")
	write("bad.yaml", "title: Bad\norder: 4\nsource: {command: [sh, -c, \"ls {{project.repo}}\"]}\n")
	write("broken.json", "{not json")
	write(".hidden.yaml", "source: {fleet: tasks}\n")
	write("notes.txt", "x")
	if _, err := f.ViewList("wordcount"); err == nil {
		t.Fatal("a project nobody added")
	}
	if err := f.db.PutProject(ledger.Project{ID: "wordcount", Repo: "sample-project", PlanPath: "plan.yaml", Base: "main", Created: t0, Updated: t0}); err != nil {
		t.Fatal(err)
	}
	vs, err := f.ViewList("wordcount")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	byName := map[string]fleetapi.ViewSpec{}
	for _, v := range vs {
		got = append(got, v.File)
		if _, ok := byName[v.Name]; !ok {
			byName[v.Name] = v
		}
	}
	want := []string{"views/wordcount/board.yaml", "views/wordcount/broken.json", "views/specs.yaml", "views/wordcount/where.yaml",
		"views/wordcount/bad.yaml", "views/board.yaml"}
	if !slices.Equal(got, want) {
		t.Fatalf("files: %q, want %q", got, want)
	}
	if v := vs[len(vs)-1]; v.Spec != nil || !strings.Contains(v.Error, "listed already") {
		t.Errorf("the repo's board: %+v", v)
	}
	if v := byName["bad"]; v.Spec != nil || !strings.Contains(v.Error, "no {{ in a shell") {
		t.Errorf("sh -c template: %+v", v)
	}
	if v := byName["broken"]; v.Spec != nil || !strings.Contains(v.Error, "not YAML") {
		t.Errorf("broken: %+v", v)
	}
	if byName["board"].Title != "My board" {
		t.Errorf("views.dir does not win the name: %+v", byName["board"])
	}

	project := map[string]string{"id": "wordcount", "name": "wordcount", "repo": "sample-project", "base": "main"}
	for _, name := range []string{"board", "specs", "where"} {
		v := byName[name]
		if v.Error != "" {
			t.Fatalf("%s: %s", name, v.Error)
		}
		s, err := views.Parse(v.File, v.Spec)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if name == "where" {
			argv, err := s.ExpandArgv(project)
			if err != nil || !slices.Equal(argv, []string{"ls", "sample-project"}) {
				t.Fatalf("where: %q %v", argv, err)
			}
		}
	}
	for _, k := range []string{"id", "name", "repo", "base"} {
		s, _ := views.Parse("t.yaml", []byte("title: \"{{project."+k+"}}\"\nsource: {fleet: tasks}\n"))
		if got, err := s.Expand(s.Title, project); err != nil || got != project[k] {
			t.Errorf("{{project.%s}}: %q %v", k, got, err)
		}
	}
}

// The sample project end to end: imported from its plan, its first ready task dispatched to an agent, and a task
// that depends on it planned until it merges, then ready, then working with its skill.
func TestSampleProjectRunsToWorking(t *testing.T) {
	t.Parallel()
	f, boxes, d, repo := leadFleet(t, 0)
	homes := withSkills(t, f)
	lib := filepath.Join(f.cfg.Projects.SkillsDir, "wordcount", "go-cli")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, "SKILL.md"), []byte(sampleFile(t, "skills/go-cli/SKILL.md")), 0o644); err != nil {
		t.Fatal(err)
	}
	repo.set("c1", "plan.yaml", sampleFile(t, "plan.yaml"))
	repo.set("c1", "specs/count.md", sampleFile(t, "specs/count.md"))
	repo.set("c1", "specs/top-words.md", sampleFile(t, "specs/top-words.md"))
	ctx := context.Background()
	s, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "wordcount", Repo: "wordcount", Plan: "plan.yaml"}, t0)
	if err != nil || s.Note != "" || s.Lead != "lead-wordcount" {
		t.Fatalf("add: %+v %v", s, err)
	}
	f.Settle()
	if len(d.briefs()) != 1 {
		t.Fatalf("lead briefs: %q", d.briefs())
	}
	states := map[string]string{}
	for _, id := range []string{"count-chars", "wc-flags", "stopwords", "wc-json"} {
		states[id] = wcTask(t, f, id).State
	}
	if want := map[string]string{"count-chars": ledger.PlanReady, "wc-flags": ledger.PlanPlanned, "stopwords": ledger.PlanReady,
		"wc-json": ledger.PlanPlanned}; !mapsEqual(states, want) {
		t.Fatalf("states: %v, want %v", states, want)
	}

	pt, err := f.DispatchPlanTask(ctx, "wordcount", "count-chars", t0)
	if err != nil || pt.State != ledger.PlanWorking || pt.Agent == "" {
		t.Fatalf("dispatch: %+v %v", pt, err)
	}
	ft, err := f.db.Task(pt.Task)
	if err != nil || ft.Agent != pt.Agent || ft.Assigner != "lead-wordcount" {
		t.Fatalf("fleet task: %+v %v", ft, err)
	}
	if b := boxes[ft.Agent]; !relayed(b, "Plan task count-chars of project wordcount") || !relayed(b, "runes read (new)") {
		t.Fatalf("brief: %v", b.snapshotCalls())
	}
	if c := wcTask(t, f, "wc-flags"); c.State != ledger.PlanPlanned {
		t.Fatalf("wc-flags went before count-chars merged: %+v", c)
	}

	if err := f.Done(ft.Agent, pt.Task, "done", "fleet/x/count-chars", "", t0); err != nil {
		t.Fatal(err)
	}
	if err := f.db.UpdatePlanTask("wordcount", "count-chars", ledger.PlanTaskUpdate{State: ptr(ledger.PlanMerged)}, t0); err != nil {
		t.Fatal(err)
	}
	f.tickPlans(ctx, t0.Add(time.Second))
	f.Settle()
	if c := wcTask(t, f, "wc-flags"); c.State != ledger.PlanReady {
		t.Fatalf("wc-flags once count-chars merged: %+v", c)
	}
	pt, err = f.DispatchPlanTask(ctx, "wordcount", "wc-flags", t0.Add(time.Minute))
	if err != nil || pt.State != ledger.PlanWorking {
		t.Fatalf("dispatch wc-flags: %+v %v", pt, err)
	}
	ft, _ = f.db.Task(pt.Task)
	if _, err := os.Stat(filepath.Join(homes[ft.Agent].home, ".claude", "skills", "go-cli", "SKILL.md")); err != nil {
		t.Fatalf("go-cli was not installed for wc-flags: %v", err)
	}
	if c := wcTask(t, f, "wc-json"); c.State != ledger.PlanPlanned {
		t.Fatalf("wc-json waits on stopwords too: %+v", c)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func wcTask(t *testing.T, f *Fleet, id string) ledger.PlanTask {
	t.Helper()
	ts, err := f.db.PlanTasks("wordcount", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, pt := range ts {
		if pt.ID == id {
			return pt
		}
	}
	t.Fatalf("no plan task %s in %+v", id, ts)
	return ledger.PlanTask{}
}

// fleet-lead in the operator's skills, as a lead's desk writes it there, is never given to an agent's task, even
// with skills.except set to names of the operator's own.
func TestLeadSkillIsNeverAnAgentsSkill(t *testing.T) {
	t.Parallel()
	for _, except := range [][]string{nil, {"synced"}} {
		f, _ := newPool(t)
		withLibs(t, f)
		f.cfg.Skills.Except = except
		writeSkill(t, f.cfg.Skills.Dirs[0], config.LeadSkill)
		_, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Skills: []string{config.LeadSkill}, AdminWork: true}, t0)
		if !errors.Is(err, ErrBadInput) {
			t.Errorf("except %q: a task given fleet-lead: %v", except, err)
		}
	}
}
