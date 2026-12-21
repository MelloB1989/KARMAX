package daemon

import (
	"archive/tar"
	"bytes"
	"context"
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

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/target"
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

// withSkills gives f projects shop (go-service, postgres; led by lead-shop)
// and web (another go-service; led by lead-web), the operator's published
// edit-video, and a home per agent holding the fleet's and the image's skills
// and a stray one.
func withSkills(t *testing.T, f *Fleet) map[string]*homeBox {
	t.Helper()
	root := t.TempDir()
	f.cfg.Projects.SkillsDir = filepath.Join(root, "lib")
	writeSkill(t, filepath.Join(root, "lib", "shop"), "go-service")
	writeSkill(t, filepath.Join(root, "lib", "shop"), "postgres")
	writeSkill(t, filepath.Join(root, "lib", "web"), "go-service", " The web one.")
	for _, p := range []ledger.Project{{ID: "shop", Lead: "lead-shop"}, {ID: "web", Lead: "lead-web"}} {
		p.Repo, p.PlanPath, p.Base = p.ID, "plan.yaml", "main"
		if err := f.db.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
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
	f, boxes := newPool(t)
	homes := withSkills(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "build the cart", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"go-service,edit-video", "go-service"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, with("edit-video", "go-service")) {
		t.Errorf("after T1: %q", got)
	}
	if got := boxes["agent-01"].snapshotCalls(); len(got) != 2 || got[0] != "rsh" || !strings.HasPrefix(got[1], "relay operator→agent-01: Task T1") {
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
	f, boxes := newPool(t)
	withSkills(t, f)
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
	f, boxes := newPool(t)
	homes := withSkills(t, f)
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
	f, boxes := newPool(t)
	homes := withSkills(t, f)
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
	f, _ := newPool(t)
	homes := withSkills(t, f)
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
	if err := os.WriteFile(filepath.Join(bin, "mv"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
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
	f, _ := newPool(t)
	withSkills(t, f)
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
	f, _, _ := newSlots(t)
	homes := withSkills(t, f)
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
	f, boxes, _ := newSlots(t)
	homes := withSkills(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"go-service"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	_, err := f.Run(ctx, RunRequest{Brief: "y", Agent: "agent-01:2", Task: "T2", Project: "web", Skills: []string{"go-service"}, AdminWork: true}, t0)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "T1") {
		t.Fatalf("no queue: %v", err)
	}
	if tk, _ := f.db.Task("T2"); tk == nil || tk.Outcome != "undelivered" {
		t.Errorf("T2 = %+v", tk)
	}
	if b := skillBody(t, homes["agent-01"], "go-service"); strings.Contains(b, "The web one.") {
		t.Error("swapped under T1")
	}

	// Queued, it goes once slot 1 is done.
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
}

func TestTwoSlotsInstallingAtOnceBothGetTheirSkills(t *testing.T) {
	f, _, _ := newSlots(t)
	homes := withSkills(t, f)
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
	if !ok || len(rec.Skills) != 2 || !slices.Equal(rec.Image, image) {
		t.Errorf("record: %+v, %v", rec, ok)
	}
}

func TestTheContainerIsClearedUnlessItsRecordSaysItHoldsWhatIsWanted(t *testing.T) {
	f, boxes := newPool(t)
	homes := withSkills(t, f)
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
	f, boxes := newPool(t)
	homes := withSkills(t, f)
	ctx := context.Background()
	in := RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", From: "operator", Project: "shop", Skills: []string{"postgres"}, AdminWork: true}
	// A fleetd that placed the task and stopped before its skills or brief.
	if _, err := f.place(in, t0); err != nil {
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
	if len(got) != 2 || got[0] != "rsh" || !strings.HasPrefix(got[1], "relay operator→agent-01: Task T1") {
		t.Errorf("calls = %q", got)
	}
}
