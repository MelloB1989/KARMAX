package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// homeBox runs Rsh here, in a home shared by an agent's slots, with the
// image's skills in opt.
type homeBox struct {
	*box
	home, opt string
	fail      error
}

func (b *homeBox) Rsh(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) (target.Result, error) {
	b.log("rsh")
	if b.fail != nil {
		return target.Result{}, b.fail
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "HOME="+b.home, "FLEET_OPT="+b.opt)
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

// writeSkill makes a skill at dir/name.
func writeSkill(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: " + name + "\n---\nUse it.\n"
	if err := os.WriteFile(filepath.Join(dir, name, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// withSkills gives f a project library "shop" (go-service, postgres), the
// operator's published edit-video, and a home per agent holding fleet's
// skills, the image's worktrunk and a stray one.
func withSkills(t *testing.T, f *Fleet) map[string]*homeBox {
	t.Helper()
	root := t.TempDir()
	f.cfg.Projects.SkillsDir = filepath.Join(root, "lib")
	writeSkill(t, filepath.Join(root, "lib", "shop"), "go-service")
	writeSkill(t, filepath.Join(root, "lib", "shop"), "postgres")
	f.cfg.Skills.Dirs = []string{filepath.Join(root, "published")}
	writeSkill(t, filepath.Join(root, "published"), "edit-video")
	opt := filepath.Join(root, "opt")
	writeSkill(t, filepath.Join(opt, "skills"), "worktrunk")
	homes := map[string]*homeBox{}
	inner := f.box
	f.box = func(name string) Box {
		b, ok := inner(name).(*box)
		if !ok || name == "karmax" {
			return inner(name)
		}
		base, _, _ := strings.Cut(name, ":")
		if homes[base] == nil {
			home := filepath.Join(root, "home-"+base)
			for _, s := range []string{"fleet", "fleet-memory", "karmax", "worktrunk", "stray"} {
				writeSkill(t, filepath.Join(home, ".claude", "skills"), s)
			}
			homes[base] = &homeBox{home: home, opt: opt}
		}
		return &homeBox{box: b, home: homes[base].home, opt: opt, fail: homes[base].fail}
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

func TestATaskGetsItsSkillsBeforeItsBriefAndTheNextTaskClearsThem(t *testing.T) {
	f, boxes := newPool(t)
	homes := withSkills(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "build the cart", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"go-service,edit-video", "fleet"}}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, []string{"edit-video", "fleet", "fleet-memory", "go-service", "karmax", "worktrunk"}) {
		t.Errorf("after T1: %q", got)
	}
	if got := boxes["agent-01"].snapshotCalls(); len(got) != 2 || got[0] != "rsh" || !strings.HasPrefix(got[1], "relay operator→agent-01: Task T1") {
		t.Errorf("calls = %q", got)
	}
	if s, _ := f.db.TaskSkills("T1"); !slices.Equal(s, []string{"go-service", "edit-video"}) {
		t.Errorf("T1's skills: %q", s)
	}
	if b, err := os.ReadFile(filepath.Join(homes["agent-01"].home, ".claude", "skills", "go-service", "SKILL.md")); err != nil || !strings.Contains(string(b), "Use it.") {
		t.Errorf("go-service's SKILL.md: %q, %v", b, err)
	}

	if err := f.Close("agent-01", "T1", "done", "", "", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "add the db", Agent: "agent-01", Task: "T2", Project: "shop", Skills: []string{"postgres"}}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, []string{"fleet", "fleet-memory", "karmax", "postgres", "worktrunk"}) {
		t.Errorf("after T2: %q", got)
	}

	// A task with no skills clears them all the same.
	if err := f.Close("agent-01", "T2", "done", "", "", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "tidy up", Agent: "agent-01", Task: "T3"}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, []string{"fleet", "fleet-memory", "karmax", "worktrunk"}) {
		t.Errorf("after T3: %q", got)
	}
}

func TestAnUnknownSkillIsRefusedBeforeAnythingIsDelivered(t *testing.T) {
	f, boxes := newPool(t)
	withSkills(t, f)
	for _, in := range []RunRequest{
		{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"nope"}},
		{Brief: "x", Agent: "agent-01", Task: "T2", Skills: []string{"postgres"}}, // no project: its library is not looked in
		{Brief: "x", Agent: "agent-01", Task: "T3", From: "ram@example.com", Skills: []string{"edit-video"}},
		{Brief: "x", Agent: "agent-01", Task: "T4", Project: "../shop", Skills: []string{"postgres"}},
	} {
		if _, err := f.Run(context.Background(), in, t0); !errors.Is(err, ErrBadInput) {
			t.Errorf("%s: err = %v", in.Task, err)
		}
		if _, err := f.db.Task(in.Task); err == nil {
			t.Errorf("%s was placed", in.Task)
		}
	}
	if got := boxes["agent-01"].snapshotCalls(); len(got) != 0 {
		t.Errorf("calls = %q", got)
	}
}

func TestASkillThatCannotBeInstalledLeavesTheTaskUndelivered(t *testing.T) {
	f, boxes := newPool(t)
	homes := withSkills(t, f)
	homes["agent-01"].fail = errors.New("container gone")
	_, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"postgres"}}, t0)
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

func TestSlotsOfOneAgentKeepTheSkillsOfEachOthersOpenTasks(t *testing.T) {
	f, _, _ := newSlots(t)
	homes := withSkills(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"go-service"}}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "y", Agent: "agent-01:2", Task: "T2", Project: "shop", Skills: []string{"postgres"}}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, []string{"fleet", "fleet-memory", "go-service", "karmax", "postgres", "worktrunk"}) {
		t.Errorf("both slots busy: %q", got)
	}
	if err := f.Close("agent-01", "T1", "done", "", "", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "z", Agent: "agent-01", Task: "T3"}, t0); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, homes["agent-01"]); !slices.Equal(got, []string{"fleet", "fleet-memory", "karmax", "postgres", "worktrunk"}) {
		t.Errorf("slot 1 moved on: %q", got)
	}
}

func TestARunWithNoSkillsAfterNoneLeavesTheContainerAlone(t *testing.T) {
	f, boxes := newPool(t)
	homes := withSkills(t, f)
	if _, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01", Task: "T1"}, t0); err != nil {
		t.Fatal(err)
	}
	if got := boxes["agent-01"].snapshotCalls(); len(got) != 1 || !strings.HasPrefix(got[0], "relay") {
		t.Errorf("calls = %q", got)
	}
	if got := installed(t, homes["agent-01"]); !slices.Contains(got, "stray") {
		t.Errorf("cleared with nothing to clear: %q", got)
	}
}
