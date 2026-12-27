package daemon

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
	"github.com/MelloB1989/karmax/fleet/internal/target"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// homeBox runs Rsh here, in a home shared by an agent's slots, with the
// image's skills in opt. path, when set, goes before PATH.
type homeBox struct {
	*box
	home, opt, path string
	fail            error
}

func (b *homeBox) Rsh(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) (target.Result, error) {
	b.log("rsh")
	if b.fail != nil {
		return target.Result{}, b.fail
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "HOME="+b.home, "FLEET_OPT="+b.opt)
	if b.path != "" {
		cmd.Env = append(cmd.Env, "PATH="+b.path+":"+os.Getenv("PATH"))
	}
	cmd.Stdin, cmd.Stdout = stdin, stdout
	var e bytes.Buffer
	cmd.Stderr = &e
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return target.Result{Exit: ee.ExitCode(), Stderr: e.String()}, nil
	}
	return target.Result{Stderr: e.String()}, err
}

// writeSkill makes a skill at dir/name whose body is body.
func writeSkill(t *testing.T, dir, name string, body ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
		t.Fatal(err)
	}
	text := "---\nname: " + name + "\ndescription: " + name + "\n---\nUse it." + strings.Join(body, "") + "\n"
	if err := os.WriteFile(filepath.Join(dir, name, "SKILL.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// image is the image's own skills, as packaging/fleet/skills and the
// Dockerfile put them in /opt/fleet/skills.
var image = []string{"fleet-agent", "fleet-memory", "worktrunk"}

// withLibs is withSkills with the rows of projects shop (led by lead-shop)
// and web (led by lead-web).
func withLibs(t *testing.T, f *Fleet) map[string]*homeBox {
	t.Helper()
	homes := withSkills(t, f)
	for _, p := range []ledger.Project{{ID: "shop", Lead: "lead-shop"}, {ID: "web", Lead: "lead-web"}} {
		p.Repo, p.PlanPath, p.Base = p.ID, "plan.yaml", "main"
		if err := f.db.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	return homes
}

// withSkills gives f the libraries of projects shop (go-service, postgres)
// and web (another go-service), the operator's published edit-video, and a
// home per agent holding the fleet's and the image's skills and a stray one.
func withSkills(t *testing.T, f *Fleet) map[string]*homeBox {
	t.Helper()
	root := t.TempDir()
	f.cfg.Projects.SkillsDir = filepath.Join(root, "lib")
	writeSkill(t, filepath.Join(root, "lib", "shop"), "go-service")
	writeSkill(t, filepath.Join(root, "lib", "shop"), "postgres")
	writeSkill(t, filepath.Join(root, "lib", "web"), "go-service", " The web one.")
	f.cfg.Skills.Dirs = []string{filepath.Join(root, "published")}
	writeSkill(t, filepath.Join(root, "published"), "edit-video")
	opt := filepath.Join(root, "opt")
	for _, s := range image {
		writeSkill(t, filepath.Join(opt, "skills"), s)
	}
	homes := map[string]*homeBox{}
	var mu sync.Mutex
	inner := f.box
	f.box = func(name string) Box {
		b, ok := inner(name).(*box)
		if !ok || name == "karmax" {
			return inner(name)
		}
		mu.Lock()
		defer mu.Unlock()
		base, _, _ := strings.Cut(name, ":")
		if homes[base] == nil {
			home := filepath.Join(root, "home-"+base)
			for _, s := range append([]string{"fleet", "karmax", "stray"}, image...) {
				writeSkill(t, filepath.Join(home, ".claude", "skills"), s)
			}
			homes[base] = &homeBox{home: home, opt: opt}
		}
		h := homes[base]
		return &homeBox{box: b, home: h.home, opt: opt, path: h.path, fail: h.fail}
	}
	for _, n := range f.cfg.WorkerNames() {
		f.box(n)
	}
	return homes
}

// installed is the skills in an agent's home.
func installed(t *testing.T, b *homeBox) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(b.home, ".claude", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// with is the fleet's and the image's skills and the given ones, sorted.
func with(names ...string) []string {
	out := append([]string{"fleet", "karmax"}, image...)
	out = append(out, names...)
	slices.Sort(out)
	return out
}

// skillBody is an installed skill's SKILL.md.
func skillBody(t *testing.T, b *homeBox, name string) string {
	t.Helper()
	got, _ := os.ReadFile(filepath.Join(b.home, ".claude", "skills", name, "SKILL.md"))
	return string(got)
}

func TestATaskGetsItsSkillsBeforeItsBriefAndTheNextTaskClearsThem(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	homes := withLibs(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "build the cart", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"go-service,edit-video", "go-service"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with("edit-video", "go-service")) {
		t.Errorf("after T1: %q", got)
	}
	if got := boxes["agent-01"].snapshotCalls(); len(got) != 2 || got[0] != "rsh" || !strings.HasPrefix(got[1], "relay operator→agent-01: From: the operator <no email known> (operator, fleetctl)\nTask T1") {
		t.Errorf("calls = %q", got)
	}
	es, _ := f.db.TaskSkills("T1")
	if len(es) != 2 || parseEntry(es[0]).name != "go-service" || parseEntry(es[0]).source != "project/shop" || parseEntry(es[0]).sum == "" || parseEntry(es[1]).source != "operator" {
		t.Errorf("T1's skills: %q", es)
	}
	if b := skillBody(t, homes["agent-01"], "go-service"); !strings.Contains(b, "Use it.") {
		t.Errorf("go-service's SKILL.md: %q", b)
	}

	if err := f.Close("agent-01", "T1", "done", "", "", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "add the db", Agent: "agent-01", Task: "T2", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with("postgres")) {
		t.Errorf("after T2: %q", got)
	}

	// A task with no skills clears them all the same.
	if err := f.Close("agent-01", "T2", "done", "", "", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "tidy up", Agent: "agent-01", Task: "T3"}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with()) {
		t.Errorf("after T3: %q", got)
	}
}

func TestASkillsRequestIsRefusedBeforeAnythingIsDelivered(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	withLibs(t, f)
	for _, c := range []struct {
		in   RunRequest
		want error
	}{
		{RunRequest{Task: "T1", Project: "shop", Skills: []string{"nope"}, AdminWork: true}, ErrBadInput},
		{RunRequest{Task: "T2", Skills: []string{"postgres"}, AdminWork: true}, ErrBadInput}, // no project: its library is not looked in
		{RunRequest{Task: "T3", From: "ram@example.com", Project: "shop", Skills: []string{"postgres"}}, ErrForbidden},
		{RunRequest{Task: "T4", Project: "shop", Skills: []string{"postgres"}}, ErrForbidden}, // not the full scope
		{RunRequest{Task: "T5", From: "ram@example.com", Skills: []string{"edit-video"}, AdminWork: true}, ErrForbidden},
		{RunRequest{Task: "T6", Project: "../shop", Skills: []string{"postgres"}, AdminWork: true}, ErrBadInput},
		{RunRequest{Task: "T7", Project: "nope", Skills: []string{"postgres"}, AdminWork: true}, ErrBadInput},
		{RunRequest{Task: "T8", From: "lead-web", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, ErrForbidden},
		{RunRequest{Task: "T9", Skills: []string{"worktrunk"}, AdminWork: true}, ErrBadInput},
		{RunRequest{Task: "T10", Project: "shop", Skills: []string{"fleet-agent"}, AdminWork: true}, ErrBadInput},
		{RunRequest{Task: "T11", Skills: []string{"fleet"}, AdminWork: true}, ErrBadInput},
		{RunRequest{Task: "T12", Skills: []string{"../x"}, AdminWork: true}, ErrBadInput},
	} {
		c.in.Brief, c.in.Agent = "x", "agent-01"
		_, err := f.Run(context.Background(), c.in, t0)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.in.Task, err, c.want)
		}
		if errors.Is(err, ErrForbidden) && strings.Contains(err.Error(), "postgres") {
			t.Errorf("%s: a refusal names the library's skill: %v", c.in.Task, err)
		}
		if _, err := f.db.Task(c.in.Task); err == nil {
			t.Errorf("%s was placed", c.in.Task)
		}
	}
	if got := boxes["agent-01"].snapshotCalls(); len(got) != 0 {
		t.Errorf("calls = %q", got)
	}

	// Its lead uses its library.
	if _, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01", Task: "T13", From: "lead-shop", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0); err != nil {
		t.Errorf("shop's lead: %v", err)
	}
}

func TestASandboxIsNeverGivenTheOperatorsSkills(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	homes := withLibs(t, f)
	a := f.cfg.Agents["agent-02"]
	a.Sandbox = true
	f.cfg.Agents["agent-02"] = a
	ctx := context.Background()

	// Named: refused before it is placed.
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-02", Task: "T1", Skills: []string{"edit-video"}, AdminWork: true}, t0); !errors.Is(err, ErrBadInput) {
		t.Errorf("named: %v", err)
	}
	if _, err := f.db.Task("T1"); err == nil {
		t.Error("T1 was placed")
	}
	// Picked: refused once it is, and closed before any brief.
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Among: []string{"agent-02"}, Task: "T2", Skills: []string{"edit-video"}, AdminWork: true}, t0); !errors.Is(err, ErrBadInput) {
		t.Errorf("picked: %v", err)
	}
	if tk, _ := f.db.Task("T2"); tk == nil || tk.Outcome != "undelivered" {
		t.Errorf("T2 = %+v", tk)
	}
	if got := boxes["agent-02"].snapshotCalls(); slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "relay") || c == "rsh" }) {
		t.Errorf("calls = %q", got)
	}
	if got := installed(t, homes["agent-02"]); slices.Contains(got, "edit-video") {
		t.Errorf("installed %q", got)
	}
	// A project's library is the operator's to give a sandbox.
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-02", Task: "T3", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0); err != nil {
		t.Errorf("library: %v", err)
	}
}

func TestASkillThatCannotBeInstalledLeavesTheTaskUndelivered(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	homes := withLibs(t, f)
	homes["agent-01"].fail = errors.New("container gone")
	_, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0)
	if err == nil || !strings.Contains(err.Error(), "container gone") {
		t.Fatalf("err = %v", err)
	}
	if tk, _ := f.db.Task("T1"); tk == nil || tk.Outcome != "undelivered" {
		t.Errorf("task = %+v", tk)
	}
	if got := boxes["agent-01"].snapshotCalls(); slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "relay") }) {
		t.Errorf("briefed anyway: %q", got)
	}

	// With no skills to give, a clear that fails does not stop the task.
	if _, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01", Task: "T2"}, t0); err != nil {
		t.Errorf("no skills: %v", err)
	}
}

func TestAnInstallThatFailsHalfwayPutsTheHomeBack(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	homes := withLibs(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"go-service"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if err := f.Close("agent-01", "T1", "done", "", "", t0); err != nil {
		t.Fatal(err)
	}
	writeSkill(t, filepath.Join(homes["agent-01"].home, ".claude", "skills"), "stray")
	before := installed(t, homes["agent-01"])

	// mv fails as postgres is moved in: go-service and stray are aside by then.
	bin := t.TempDir()
	mv, err := exec.LookPath("mv")
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \"$2\" in */.claude/skills/postgres) echo no room >&2; exit 1 ;; esac\nexec " + mv + " \"$@\"\n"
	testexec.WriteScript(t, filepath.Join(bin, "mv"), script)
	homes["agent-01"].path = bin
	_, err = f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T2", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0)
	if err == nil || !strings.Contains(err.Error(), "no room") {
		t.Fatalf("err = %v", err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, before) {
		t.Errorf("home after the failure: %q, before: %q", got, before)
	}
	if _, ok := f.installed("agent-01"); ok {
		t.Error("a failed install left a record")
	}

	homes["agent-01"].path = ""
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T3", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with("postgres")) {
		t.Errorf("after T3: %q", got)
	}
}

func TestTheScriptNeverReplacesAnImageSkill(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	withLibs(t, f)
	h := f.box("agent-01").(*homeBox)
	before := installed(t, h)
	for _, name := range []string{"worktrunk", "fleet-agent", "karmax"} {
		var tb bytes.Buffer
		tw := tar.NewWriter(&tb)
		body := []byte("---\nname: x\ndescription: x\n---\nnot the image's\n")
		if err := tw.WriteHeader(&tar.Header{Name: name + "/SKILL.md", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write(body)
		tw.Close()
		res, err := h.Rsh(context.Background(), []string{"sh", "-c", installScript, "sh"}, &tb, io.Discard)
		if err != nil || res.Exit != 3 {
			t.Errorf("%s: exit %d, %v: %s", name, res.Exit, err, res.Stderr)
		}
		if b := skillBody(t, h, name); strings.Contains(b, "not the image's") {
			t.Errorf("%s was replaced", name)
		}
	}
	if got := installed(t, h); !slices.Equal(got, before) {
		t.Errorf("home: %q, before: %q", got, before)
	}
}

func TestSlotsOfOneAgentKeepTheSkillsOfEachOthersOpenTasks(t *testing.T) {
	t.Parallel()
	f, _, _ := newSlots(t)
	homes := withLibs(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"go-service"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "y", Agent: "agent-01:2", Task: "T2", Project: "shop", Skills: []string{"postgres", "go-service"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with("go-service", "postgres")) {
		t.Errorf("both slots busy: %q", got)
	}
	if err := f.Close("agent-01", "T1", "done", "", "", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "z", Agent: "agent-01", Task: "T3"}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with("go-service", "postgres")) {
		t.Errorf("slot 1 moved on, slot 2 still has both: %q", got)
	}
}

func TestASiblingsSkillOfTheSameNameMakesTheRunWait(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newSlots(t)
	homes := withLibs(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"go-service"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	_, err := f.Run(ctx, RunRequest{Brief: "y", Agent: "agent-01:2", Task: "T2", Project: "web", Skills: []string{"go-service"}, AdminWork: true}, t0)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "T1") {
		t.Fatalf("no queue: %v", err)
	}
	if tk, _ := f.db.Task("T2"); tk != nil {
		t.Errorf("T2 was placed: %+v", tk)
	}
	if b := skillBody(t, homes["agent-01"], "go-service"); strings.Contains(b, "The web one.") {
		t.Error("swapped under T1")
	}

	// Queued, it waits unplaced and goes once slot 1 is done.
	go func() {
		time.Sleep(50 * time.Millisecond)
		f.Close("agent-01", "T1", "done", "", "", t0)
	}()
	if _, err := f.Run(ctx, RunRequest{Brief: "y", Agent: "agent-01:2", Task: "T2", Project: "web", Skills: []string{"go-service"}, AdminWork: true, Queue: 5 * time.Second}, t0); err != nil {
		t.Fatal(err)
	}
	if b := skillBody(t, homes["agent-01"], "go-service"); !strings.Contains(b, "The web one.") {
		t.Errorf("go-service: %q", b)
	}
	if got := boxes["agent-01:2"].snapshotCalls(); len(slices.DeleteFunc(got, func(c string) bool { return !strings.HasPrefix(c, "relay") })) != 1 {
		t.Errorf("briefs: %q", got)
	}
	if evs, _ := f.Events(EventsQuery{Kinds: []string{"fleet.close"}}); slices.ContainsFunc(evs, func(e ledger.Event) bool { return strings.Contains(e.Detail, "undelivered") }) {
		t.Errorf("the wait assigned and closed: %+v", evs)
	}
}

func TestAPickPassesOverAnAgentWhoseSiblingHoldsAnotherSkillOfTheName(t *testing.T) {
	t.Parallel()
	f, _, _ := newSlots(t)
	homes := withLibs(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"go-service"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "z", Agent: "agent-02", Task: "T3"}, t0); err != nil {
		t.Fatal(err)
	}
	if p := f.Pick("", t0); p.Agent != "agent-01:2" {
		t.Fatalf("without skills the pick is %q, want agent-01:2", p.Agent)
	}
	rep, err := f.Run(ctx, RunRequest{Brief: "y", Task: "T2", Project: "web", Skills: []string{"go-service"}, AdminWork: true}, t0)
	if err != nil || rep.Agent != "agent-02:2" {
		t.Fatalf("picked %+v, %v", rep, err)
	}
	if b := skillBody(t, homes["agent-02"], "go-service"); !strings.Contains(b, "The web one.") {
		t.Errorf("agent-02's go-service: %q", b)
	}
	p := f.pickWith("", "operator", "", nil, []taskSkill{{name: "go-service", source: "project/web", sum: "x"}}, t0)
	for _, c := range p.Candidates {
		if c.Agent == "agent-01:2" && (c.Eligible || !strings.Contains(c.Why, "T1")) {
			t.Errorf("agent-01:2: %+v", c)
		}
	}
}

func TestTwoSlotsInstallingAtOnceBothGetTheirSkills(t *testing.T) {
	t.Parallel()
	f, _, _ := newSlots(t)
	homes := withLibs(t, f)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, in := range []RunRequest{
		{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"go-service"}, AdminWork: true},
		{Brief: "y", Agent: "agent-01:2", Task: "T2", Project: "shop", Skills: []string{"postgres"}, AdminWork: true},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = f.Run(context.Background(), in, t0)
		}()
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with("go-service", "postgres")) {
		t.Errorf("home: %q", got)
	}
	rec, ok := f.installed("agent-01")
	if !ok || len(rec.Skills) != 2 {
		t.Errorf("record: %+v, %v", rec, ok)
	}
}

func TestTheContainerIsClearedUnlessItsRecordSaysItHoldsWhatIsWanted(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	homes := withLibs(t, f)
	ctx := context.Background()
	rshs := func() int {
		return len(slices.DeleteFunc(boxes["agent-01"].snapshotCalls(), func(c string) bool { return c != "rsh" }))
	}

	// Nothing recorded: a stray skill goes, even with none to give.
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1"}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with()) || rshs() != 1 {
		t.Errorf("first run: %q, %d rsh", got, rshs())
	}
	// Recorded as holding nothing more, it is left alone.
	f.Close("agent-01", "T1", "done", "", "", t0)
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T2"}, t0); err != nil {
		t.Fatal(err)
	}
	if rshs() != 1 {
		t.Errorf("rsh %d times", rshs())
	}
	// A record lost is a container cleared again.
	f.Close("agent-01", "T2", "done", "", "", t0)
	writeSkill(t, filepath.Join(homes["agent-01"].home, ".claude", "skills"), "stray")
	if err := f.setInstalled("agent-01", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T3", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with("postgres")) {
		t.Errorf("after T3: %q", got)
	}
	// A task the orchestrator assigns itself clears them too.
	if err := f.Assign(ctx, "agent-01", "T4", "operator", "", t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with()) {
		t.Errorf("after the assign: %q", got)
	}
	if s, _ := f.db.TaskSkills("T4"); len(s) != 0 {
		t.Errorf("T4's skills: %q", s)
	}
}

func TestARetryAfterARestartGivesTheSkillsAndTheBriefOnce(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	homes := withLibs(t, f)
	ctx := context.Background()
	in := RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", From: "operator", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}
	// A fleetd that placed the task and stopped before its skills or brief.
	if _, err := f.place(in, nil, t0); err != nil {
		t.Fatal(err)
	}
	starting.Delete(skillKey{f, "T1"})

	for range 2 {
		rep, err := f.Run(ctx, in, t0)
		if err != nil || rep.Agent != "agent-01" {
			t.Fatalf("retry: %+v, %v", rep, err)
		}
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with("postgres")) {
		t.Errorf("home: %q", got)
	}
	got := boxes["agent-01"].snapshotCalls()
	if len(got) != 2 || got[0] != "rsh" || !strings.HasPrefix(got[1], "relay operator→agent-01: From: the operator <no email known> (operator, fleetctl)\nTask T1") {
		t.Errorf("calls = %q", got)
	}
}

func TestAnotherRunnersTaskIDIsNotTheSameRun(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	homes := withLibs(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	before, calls := installed(t, homes["agent-01"]), len(boxes["agent-01"].snapshotCalls())
	for _, in := range []RunRequest{
		{From: "ram@example.com", Among: []string{"agent-01"}}, // a guest who knows the id
		{From: "ram@example.com"},
		{From: "lead-web", AdminWork: true},
		{From: "operator"}, // the same name without the full scope
	} {
		in.Brief, in.Task, in.Queue = "take it over", "T1", 30*time.Second
		start := time.Now()
		if _, err := f.Run(ctx, in, t0); !errors.Is(err, ErrForbidden) || time.Since(start) >= in.Queue/2 { // refused, not queued
			t.Errorf("%+v: %v after %v", in, err, time.Since(start))
		}
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, before) {
		t.Errorf("home: %q, before: %q", got, before)
	}
	if got := boxes["agent-01"].snapshotCalls(); len(got) != calls {
		t.Errorf("calls: %q", got[calls:])
	}
	if tk, _ := f.db.Task("T1"); tk.Assigner != "operator" || !tk.Closed.IsZero() {
		t.Errorf("T1 = %+v", tk)
	}
	if es, _ := f.db.TaskSkills("T1"); len(es) != 1 || parseEntry(es[0]).name != "postgres" {
		t.Errorf("T1's skills: %q", es)
	}
	// Its own runner's retry is still the same run.
	if rep, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0); err != nil || rep.Agent != "agent-01" {
		t.Errorf("retry: %+v, %v", rep, err)
	}
}

// fakeTar is a tar that reads the archive and places nothing.
func fakeTar(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	testexec.WriteScript(t, filepath.Join(bin, "tar"), "#!/bin/sh\ncat >/dev/null\n")
	return bin
}

func TestARecordIsWrittenOnlyOnAVerifiedInstall(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	homes := withLibs(t, f)
	ctx := context.Background()
	rshs := func() int {
		return len(slices.DeleteFunc(boxes["agent-01"].snapshotCalls(), func(c string) bool { return c != "rsh" }))
	}
	run := func(task string, skills ...string) error {
		_, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: task, Project: "shop", Skills: skills, AdminWork: true}, t0)
		f.Close("agent-01", task, "done", "", "", t0)
		return err
	}
	if err := run("T1", "postgres"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.installed("agent-01"); !ok {
		t.Fatal("no record after a good install")
	}

	// The script ran and said nothing of postgres: a failure, and no record.
	homes["agent-01"].path = fakeTar(t)
	if err := run("T2", "go-service"); err == nil || !strings.Contains(err.Error(), "does not list go-service as sent") {
		t.Fatalf("unlisted: %v", err)
	}
	if _, ok := f.installed("agent-01"); ok {
		t.Error("an unlisted skill left a record")
	}
	homes["agent-01"].path = ""

	// The packer failed partway: the tar the container got may be whole.
	reg := &skills.Registry{Dirs: []string{f.libDir("shop")}}
	pg, _ := reg.Get("postgres")
	want := []taskSkill{{name: "postgres", source: "project/shop", sum: pg.Sum, reg: reg}, {name: "zz-gone", source: "project/shop", sum: "x", reg: reg}}
	if err := f.giveSkills(ctx, "agent-01", "T3", want); err == nil || !strings.Contains(err.Error(), "packing zz-gone") {
		t.Fatalf("packer: %v", err)
	}
	if _, ok := f.installed("agent-01"); ok {
		t.Error("a packing failure left a record")
	}

	// A record that cannot be written stays dropped: the next task runs the script.
	if err := os.MkdirAll(filepath.Join(f.installedDir(), "agent-01.json.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := run("T4"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.installed("agent-01"); ok {
		t.Error("a record was kept")
	}
	n := rshs()
	if err := run("T5"); err != nil {
		t.Fatal(err)
	}
	if rshs() != n+1 {
		t.Errorf("rsh %d times, want %d", rshs(), n+1)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with()) {
		t.Errorf("home: %q", got)
	}
}

func TestASiblingsSkillTheContainerLostIsSentAgain(t *testing.T) {
	t.Parallel()
	f, _, _ := newSlots(t)
	homes := withLibs(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(homes["agent-01"].home, ".claude", "skills", "postgres")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "y", Agent: "agent-01:2", Task: "T2", Project: "shop", Skills: []string{"go-service", "postgres"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with("go-service", "postgres")) {
		t.Errorf("home: %q", got)
	}
	rec, _ := f.installed("agent-01")
	if len(rec.Skills) != 2 {
		t.Errorf("record: %+v", rec)
	}
}

func TestTheImagesSkillsAreFleetdsOwnNotWhatAContainerSays(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	homes := withLibs(t, f)
	if err := os.MkdirAll(f.installedDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.installedDir(), "agent-02.json"), []byte(`{"skills":[],"image":["postgres"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0); err != nil {
		t.Fatalf("a container's say-so reserved a name: %v", err)
	}

	// A name that is no skill's is never listed: not one with a newline, a
	// space or a capital, nor a symlink.
	h := f.box("agent-01").(*homeBox)
	d := filepath.Join(homes["agent-01"].home, ".claude", "skills")
	for _, n := range []string{"evil\nhave go-service", "Bad", "a b"} {
		if err := os.MkdirAll(filepath.Join(d, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/tmp", filepath.Join(d, "linked")); err != nil {
		t.Fatal(err)
	}
	var tb bytes.Buffer
	tar.NewWriter(&tb).Close()
	var out bytes.Buffer
	res, err := h.Rsh(context.Background(), []string{"sh", "-c", installScript, "sh", "evil\nhave go-service", "Bad", "a b", "linked"}, &tb, &out)
	if err != nil || res.Exit != 0 {
		t.Fatalf("exit %d, %v: %s", res.Exit, err, res.Stderr)
	}
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		n, _, _ := strings.Cut(strings.TrimPrefix(l, "have "), " ")
		got = append(got, n)
	}
	if !slices.Equal(got, with()) {
		t.Errorf("listed %q", got)
	}
}

func TestImageSkillsAreThoseTheImageIsBuiltWith(t *testing.T) {
	t.Parallel()
	ents, err := os.ReadDir("../../../packaging/fleet/skills")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"worktrunk"} // the Dockerfile copies worktrunk's in
	for _, e := range ents {
		want = append(want, e.Name())
	}
	df, err := os.ReadFile("../../../packaging/fleet/Dockerfile")
	if err != nil || !strings.Contains(string(df), "/opt/fleet/skills/worktrunk") {
		t.Fatalf("the Dockerfile no longer puts worktrunk in /opt/fleet/skills: %v", err)
	}
	slices.Sort(want)
	if got := slices.Sorted(slices.Values(imageSkills)); !slices.Equal(got, want) {
		t.Errorf("imageSkills = %q, the image has %q", got, want)
	}
}

// skillTgz is a skill as a gzipped tar, as fleetctl skills lib add sends it;
// extra entries go in after its SKILL.md.
func skillTgz(t *testing.T, name string, extra ...tar.Header) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	body := []byte("---\nname: " + name + "\ndescription: " + name + "\n---\nUse it.\n")
	tw.WriteHeader(&tar.Header{Name: name + "/", Mode: 0o755, Typeflag: tar.TypeDir})
	tw.WriteHeader(&tar.Header{Name: name + "/SKILL.md", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	tw.Write(body)
	for _, h := range extra {
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	return &b
}

func TestALibrarySkillWithASymlinkIsRefused(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	withLibs(t, f)
	for _, h := range []tar.Header{
		{Name: "pg-tools/up", Linkname: "/etc", Typeflag: tar.TypeSymlink},
		{Name: "pg-tools/docs/", Mode: 0o755, Typeflag: tar.TypeDir},
	} {
		extra := []tar.Header{h}
		if h.Typeflag == tar.TypeDir {
			extra = append(extra, tar.Header{Name: "pg-tools/docs/x", Linkname: "../SKILL.md", Typeflag: tar.TypeSymlink})
		}
		if _, err := f.AddLibSkill("shop", "operator", skillTgz(t, "pg-tools", extra...)); !errors.Is(err, ErrBadInput) {
			t.Errorf("%s: %v", h.Name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(f.libDir("shop"), "pg-tools")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pg-tools is in the library: %v", err)
	}
	if _, err := f.AddLibSkill("shop", "operator", skillTgz(t, "pg-tools")); err != nil {
		t.Errorf("without a symlink: %v", err)
	}
}

// End to end on projects core: a project added as fleetd adds one, its
// library filled through AddLibSkill, its plan task and a --project run
// given that library's skill.
func TestALibraryOnARealProjectGivesItsPlanTasksAndRunsTheirSkills(t *testing.T) {
	t.Parallel()
	plan := "milestones: [{id: m1, tasks: [{id: cart, brief: docs/tasks/cart.md, skills: [pg-tools]}]}]"
	f, boxes, _, _ := projectFleet(t, plan)
	homes := withSkills(t, f)
	ctx := context.Background()
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	p, err := f.db.Project("shop")
	if err != nil || p.Lead != "lead-shop" {
		t.Fatalf("project: %+v, %v", p, err)
	}
	if cart := planTask(t, f, "cart"); cart.State == ledger.PlanWorking {
		t.Fatalf("cart ran without its skill: %+v", cart)
	}

	if _, err := f.AddLibSkill("shop", "lead-shop", skillTgz(t, "pg-tools")); err != nil {
		t.Fatal(err)
	}
	if l, err := f.LibSkills("shop", "lead-shop"); err != nil || !slices.ContainsFunc(l, func(s skills.Skill) bool { return s.Name == "pg-tools" }) {
		t.Fatalf("lead's list: %+v, %v", l, err)
	}
	if _, err := f.LibSkills("nope", "operator"); !errors.Is(err, ErrBadInput) {
		t.Errorf("no such project: %v", err)
	}

	f.Tick(ctx, t0.Add(time.Minute))
	f.Settle() // the plans pass runs beside the tick
	cart := planTask(t, f, "cart")
	ft, err := f.db.Task(cart.Task)
	if err != nil || cart.State != ledger.PlanWorking {
		t.Fatalf("cart: %+v, %v", cart, err)
	}
	if b := skillBody(t, homes[ft.Agent], "pg-tools"); !strings.Contains(b, "Use it.") {
		t.Errorf("%s's pg-tools: %q", ft.Agent, b)
	}
	if !relayed(boxes[ft.Agent], "Plan task cart of project shop") {
		t.Errorf("brief: %v", boxes[ft.Agent].snapshotCalls())
	}

	rep, err := f.Run(ctx, RunRequest{Brief: "x", Task: "T1", Project: "shop", Skills: []string{"pg-tools"}, AdminWork: true}, t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if b := skillBody(t, homes[identity.Base(rep.Agent)], "pg-tools"); !strings.Contains(b, "Use it.") {
		t.Errorf("%s's pg-tools: %q", rep.Agent, b)
	}
}

func TestATaskIDIsNotTakenOverWhenTheLedgerFails(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1"}, t0); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+filepath.Join(f.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	// T1's row cannot be read; other rows, and a new one, still can.
	if _, err := raw.Exec(`UPDATE tasks SET assigned='not a time' WHERE id='T1'`); err != nil {
		t.Fatal(err)
	}
	_, err = f.Run(ctx, RunRequest{Brief: "take it over", Agent: "agent-02", Task: "T1", From: "ram@example.com"}, t0)
	if err == nil || errors.Is(err, ErrConflict) || errors.Is(err, ErrForbidden) {
		t.Errorf("run: %v", err)
	}
	var agent, assigner string
	if err := raw.QueryRow(`SELECT agent, COALESCE(assigner,'') FROM tasks WHERE id='T1'`).Scan(&agent, &assigner); err != nil || agent != "agent-01" || assigner != "operator" {
		t.Errorf("T1 is %s's, from %q: %v", agent, assigner, err)
	}
}

func TestAFailedInstallLeavesTheTaskNoSkills(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	homes := withLibs(t, f)
	homes["agent-01"].fail = errors.New("container gone")
	_, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0)
	if err == nil || !strings.Contains(err.Error(), "container gone") {
		t.Fatalf("run: %v", err)
	}
	if es, _ := f.db.TaskSkills("T1"); len(es) != 0 {
		t.Errorf("T1's skills: %q", es)
	}
}

func TestASiblingsSkillIsKeptOnlyWhereTheContainerHoldsTheSameSum(t *testing.T) {
	t.Parallel()
	f, _, _ := newSlots(t)
	homes := withLibs(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(homes["agent-01"].home, ".claude", "skills", "postgres", skills.Marker)
	es, _ := f.db.TaskSkills("T1")
	if b, _ := os.ReadFile(marker); strings.TrimSpace(string(b)) != parseEntry(es[0]).sum {
		t.Fatalf("marker %q, T1's skills %q", b, es)
	}

	// As a fleetd that stopped mid-install leaves it: T1's postgres recorded,
	// an older copy in the container, no record of what it holds.
	writeSkill(t, filepath.Join(homes["agent-01"].home, ".claude", "skills"), "postgres", " An older one.")
	if err := os.WriteFile(marker, []byte("0123456789abcdef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.setInstalled("agent-01", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "y", Agent: "agent-01:2", Task: "T2", Project: "shop", Skills: []string{"go-service"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	rec, _ := f.installed("agent-01")
	if len(rec.Skills) != 1 || parseEntry(rec.Skills[0]).name != "go-service" {
		t.Errorf("record: %+v", rec)
	}
	f.Close("agent-01:2", "T2", "done", "", "", t0)
	_, err := f.Run(ctx, RunRequest{Brief: "z", Agent: "agent-01:2", Task: "T3", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}, t0)
	if err == nil || !strings.Contains(err.Error(), "does not list postgres as sent") {
		t.Errorf("the older copy was taken for T3's: %v", err)
	}
}

func TestAFailedStartLeavesAnotherRunsStartingEntry(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	homes := withLibs(t, f)
	in := RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", From: "operator", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}
	rep, err := f.place(in, nil, t0)
	if err != nil {
		t.Fatal(err)
	}
	key := skillKey{f, "T1"}
	defer starting.Delete(key)
	starting.Store(key, rep.token+1000) // a later run's, placed since
	homes["agent-01"].fail = errors.New("container gone")
	if _, err := f.start(context.Background(), in, rep, true, t0); err == nil {
		t.Fatal("start worked")
	}
	if v, ok := starting.Load(key); !ok || v != rep.token+1000 {
		t.Errorf("starting = %v, %v", v, ok)
	}
}
