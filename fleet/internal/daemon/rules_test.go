package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/check"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
	"github.com/MelloB1989/karmax/fleet/internal/rules"
)

const testRules = `rules:
  - name: code
    repos: [shop]
    kinds: [backend]
    skills: [write-tests]
    core: ["Take the test command from CI."]
    checks: [tests, report, job]
  - name: screen
    repos: [shop]
    paths: ["web/**"]
    skills: [browser-tests]
    checks: [browser]
`

// withRules gives f a skills library with rules and the two skills they name.
func withRules(t *testing.T, f *Fleet, text string) string {
	t.Helper()
	lib := t.TempDir()
	writeSkill(t, lib, "write-tests")
	writeSkill(t, lib, "browser-tests")
	writeFile(t, filepath.Join(lib, rules.FileName), text)
	f.cfg.Skills.Library = []string{lib}
	return lib
}

func TestTheRulesChooseATasksSkillsAndPutTheirCoreInItsBrief(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, boxes := newPool(t)
	homes := withLibs(t, f)
	withRules(t, f, testRules)
	run := func(in RunRequest) error {
		in.Brief, in.AdminWork = "add the cart", true
		_, err := f.Run(ctx, in, t0)
		return err
	}
	if err := run(RunRequest{Task: "T0", Agent: "agent-01", Repo: "shop", Kind: "backnd"}); !errors.Is(err, ErrBadInput) || !strings.Contains(err.Error(), "backend") {
		t.Fatalf("a kind no rule knows: %v", err)
	}
	if err := run(RunRequest{Task: "T1", Agent: "agent-01", Repo: "shop", Kind: "backend", Skills: []string{"edit-video"}}); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(installed(t, homes["agent-01"]), " ")
	for _, s := range []string{"write-tests", "browser-tests", "edit-video"} {
		if !strings.Contains(got, s) {
			t.Errorf("no %s in %s", s, got)
		}
	}
	calls := strings.Join(boxes["agent-01"].snapshotCalls(), "\n")
	for _, want := range []string{"add the cart", "Take the test command from CI.", "~/.claude/skills/write-tests/SKILL.md", "If you change web/**", "Check job:"} {
		if !strings.Contains(calls, want) {
			t.Errorf("no %q in the brief:\n%s", want, calls)
		}
	}
	// A task of another repo has none of it.
	if err := run(RunRequest{Task: "T2", Agent: "agent-02", Repo: "blog"}); err != nil {
		t.Fatal(err)
	}
	if calls := strings.Join(boxes["agent-02"].snapshotCalls(), "\n"); !strings.Contains(calls, "add the cart") || strings.Contains(calls, "chose this by rule") {
		t.Fatalf("rules of another repo in the brief:\n%s", calls)
	}
	if got := strings.Join(installed(t, homes["agent-02"]), " "); strings.Contains(got, "write-tests") {
		t.Fatalf("skills of another repo: %s", got)
	}
}

func TestRulesThatCannotBeReadStopTheRunAndDoNotLookLikeNone(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	withLibs(t, f)
	withRules(t, f, "rules: [{name: a, kinds: [backend], cheks: [tests]}]")
	if _, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", AdminWork: true}, t0); err == nil || !strings.Contains(err.Error(), "cheks") {
		t.Fatalf("err = %v", err)
	}
}

// ruled is a merge rig whose cart task is backend work under testRules, on its branch.
func ruled(t *testing.T, plan, text string) (r *mergeRig, agent, task, branch string) {
	t.Helper()
	r = newMergeRig(t, plan)
	withRules(t, r.f, text)
	task = planTask(t, r.f, "cart").Task
	if err := r.f.db.SetTaskKind(task, "backend"); err != nil {
		t.Fatal(err)
	}
	agent = r.cartAgent(t)
	return r, agent, task, "fleet/" + agent + "/cart"
}

func (r *mergeRig) proofJob(t *testing.T, id, agent, task, commit string, exit int, results string) {
	t.Helper()
	r.proofCmd(t, id, agent, task, commit, "go test ./...", exit, results)
}

func (r *mergeRig) proofCmd(t *testing.T, id, agent, task, commit, cmd string, exit int, results string) {
	t.Helper()
	if err := r.f.db.AddJob(ledger.Job{ID: id, Agent: agent, Task: task, Project: "shop", Kind: ledger.JobTest, Cmd: cmd, Dir: "/work/wt/cart", State: ledger.JobQueued, Queued: r.now}); err != nil {
		t.Fatal(err)
	}
	st := ledger.JobDone
	if exit != 0 {
		st = ledger.JobFailed
	}
	if err := r.f.db.UpdateJob(id, ledger.JobUpdate{State: &st, ExitCode: &exit}); err != nil {
		t.Fatal(err)
	}
	if err := r.f.db.SetJobCommit(id, commit); err != nil {
		t.Fatal(err)
	}
	if results != "" {
		file := filepath.Join(t.TempDir(), check.BrowserFile)
		if err := os.WriteFile(file, []byte(results), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := r.f.db.AddArtifact(ledger.Artifact{Task: task, Project: "shop", Job: id, Agent: agent, Name: "out/" + check.BrowserFile, Kind: "file", Path: file, At: r.now}); err != nil {
			t.Fatal(err)
		}
	}
}

const (
	job1 = "j-20261228-101112-aaaaaa"
	job2 = "j-20261228-101112-bbbbbb"
	job3 = "j-20261228-101112-cccccc"
)

func reportOf(branch, sha, job string) string {
	return "branch: " + branch + " @ " + sha[:8] + ", pushed\ndid: cart.go: the cart\ntests: `go test ./...` → ok, " + job + "\nundone: none\nneeds: none\ndone"
}

func TestAReportThatDoesNotHoldIsSentBackAndAGoodOneDelivered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, agent, task, branch := ruled(t, mergePlan, testRules)
	first := r.work(t, branch, "cart.go", "package cart\n")
	r.proofJob(t, job1, agent, task, first, 0, "")
	tell := func(text string) error { return r.f.Tell(ctx, agent, "lead-shop", text, r.tick()) }
	filed := func() int {
		rs, err := r.f.db.TaskReports(task, 0)
		if err != nil {
			t.Fatal(err)
		}
		return len(rs)
	}
	back := func(text, want string) {
		t.Helper()
		if err := tell(text); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), want) {
			t.Fatalf("want it back for %q, got %v", want, err)
		}
		r.f.ruling.back = nil
	}
	back("All finished.\n\ndone", "no commit")
	back(reportOf(branch, first, job1), "no test did")
	head := r.work(t, branch, "cart_test.go", "package cart\n")
	back(reportOf(branch, first, job1), "is at "+shortSHA(head))
	back(reportOf(branch, head, job1), "ran on "+shortSHA(first))
	back(reportOf(branch, head, job3), "is not a job of this task")
	r.proofJob(t, job2, agent, task, head, 1, "")
	back(reportOf(branch, head, job2), "did not end 0")
	r.proofJob(t, job3, agent, task, "", 0, "")
	back(reportOf(branch, head, job3), "uncommitted")
	if n := filed(); n != 0 {
		t.Fatalf("%d reports were filed", n)
	}
	// What is no report of finished work goes through as it is.
	if err := tell("blocked. on: the contract\nbranch: " + branch + " @ " + head[:8]); err != nil {
		t.Fatal(err)
	}
	if err := r.f.TellKind(ctx, agent, "lead-shop", "half way\ndone", ledger.KindProgress, r.tick()); err != nil {
		t.Fatal(err)
	}
	good := "j-20261228-101112-dddddd"
	r.proofJob(t, good, agent, task, head, 0, "")
	n := filed()
	if err := tell(reportOf(branch, head, good)); err != nil {
		t.Fatal(err)
	}
	rs, err := r.f.db.TaskReports(task, 0)
	if err != nil || len(rs) != n+1 || !strings.Contains(rs[n].Text, "command not checked") || !strings.Contains(rs[n].Text, "rule code") {
		t.Fatalf("the good report, whose rule names no command: %+v %v", rs, err)
	}
}

func TestAJobProvesAChangeOnlyWithACommandTheRuleNames(t *testing.T) {
	t.Parallel()
	named := strings.Replace(testRules, "checks: [tests, report, job]", `checks: [tests, report, job]
    commands: ["go test ./..."]`, 1)
	named = strings.Replace(named, "checks: [browser]", `checks: [browser]
    command_patterns: ['npx playwright test( --reporter=json)?']`, 1)
	r, agent, task, branch := ruled(t, mergePlan, named)
	r.work(t, branch, "cart.go", "package cart\n")
	head := r.work(t, branch, "cart_test.go", "package cart\n")
	n := 0
	id := func() string { n++; return fmt.Sprintf("j-20261228-101112-%06x", n) }
	tell := func(jobs string) error {
		r.f.ruling.back = nil
		return r.f.Tell(context.Background(), agent, "lead-shop", reportOf(branch, head, jobs), r.tick())
	}
	for _, cmd := range []string{"true", "go test ./... || true", "go test ./...; true", "go test ./cart", "cd cart && go test ./..."} {
		j := id()
		r.proofCmd(t, j, agent, task, head, cmd, 0, "")
		if err := tell(j); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "counts for rule code") || !strings.Contains(err.Error(), "`go test ./...`") {
			t.Errorf("%s: %v", cmd, err)
		}
	}
	// The right command does not count when it failed, or beside the report's own job.
	failed := id()
	r.proofCmd(t, failed, agent, task, head, "go test ./...", 1, "")
	if err := tell(failed); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "did not end 0") {
		t.Errorf("failed: %v", err)
	}
	right := id()
	r.proofCmd(t, right, agent, task, head, "go test ./...", 0, "")
	if err := tell("j-20261228-101112-000001"); !errors.Is(err, ErrRefused) {
		t.Errorf("the right job is not the one named: %v", err)
	}
	if err := tell(right); err != nil {
		t.Fatal(err)
	}
	if rs, err := r.f.db.TaskReports(task, 0); err != nil || strings.Contains(rs[len(rs)-1].Text, "command not checked") {
		t.Fatalf("%+v %v", rs, err)
	}
	// The browser's results count only from a command that runs the browser.
	const passed = `{"stats":{"expected":3,"unexpected":0}}`
	r.work(t, branch, "web/cart.tsx", "export {}\n")
	head = r.work(t, branch, "web/cart.test.tsx", "it('x')\n")
	right, written := id(), id()
	r.proofCmd(t, right, agent, task, head, "go test ./...", 0, "")
	r.proofCmd(t, written, agent, task, head, "cp old.json browser-results.json", 0, passed)
	if err := tell(right); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "counts for rule screen") {
		t.Fatalf("a written result: %v", err)
	}
	r.proofCmd(t, id(), agent, task, head, "npx playwright test --reporter=json", 0, passed)
	if err := tell(right); err != nil {
		t.Fatal(err)
	}
}

func TestTheMergeGateTakesNoOtherCommandEither(t *testing.T) {
	t.Parallel()
	r, agent, task, _ := ruled(t, mergePlan, strings.Replace(testRules, "checks: [tests, report, job]", `checks: [job]
    commands: ["go test ./..."]`, 1))
	head := r.reported(t, "cart_test.go", "package cart\n")
	r.proofCmd(t, job1, agent, task, head, "true", 0, "")
	if err := r.f.db.AddRelay(ledger.Relay{From: agent, To: "lead-shop", Task: task, Text: reportOf("fleet/"+agent+"/cart", head, job1), Kind: ledger.KindReport, At: r.now, Delivered: true}); err != nil {
		t.Fatal(err)
	}
	if m := r.queue(t); m.CI != ledger.GateFailed || !strings.Contains(m.Error, "counts for rule code") {
		t.Fatalf("%+v", m)
	}
}

func TestARunPassedOnFromADeadLoginKeepsItsRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n") // its agent is free again: the rig has two
	for _, n := range r.f.cfg.WorkerNames() {
		set(r.f, n, func(s *reconcile.State) { s.Phase, s.Task, s.Done = reconcile.Standby, "", false })
	}
	homes := withLibs(t, r.f)
	withRules(t, r.f, strings.Replace(testRules, "checks: [tests, report, job]", `checks: [tests, report, job]
    commands: ["go test ./..."]`, 1))
	dead := r.f.PickFor("shop", "operator", "", r.tick()).Agent
	if dead == "" {
		t.Fatal("no agent is free")
	}
	r.boxes[dead].relayErr = loginRefused
	skill := func(name string) string {
		return filepath.Join(homes[name].home, ".claude", "skills", "write-tests", "SKILL.md")
	}
	early := map[string]bool{} // agents whose brief came before their skill
	for name := range homes {
		if b := r.boxes[name]; b != nil {
			b.onRelay = func() {
				if _, err := os.Stat(skill(name)); err != nil {
					early[name] = true
				}
			}
		}
	}
	rep, err := r.f.Run(ctx, RunRequest{Brief: "add the till", Task: "T-till", Repo: "shop", Kind: "backend", AdminWork: true}, r.tick())
	if err != nil || rep.Agent == dead || !strings.Contains(rep.Why, dead+" was passed over") {
		t.Fatalf("%+v, %v; dead is %s", rep, err, dead)
	}
	if !relayed(r.boxes[dead], "add the till") {
		t.Fatal("the dead login was never tried, so nothing was passed on")
	}
	if early[dead] || early[rep.Agent] {
		t.Errorf("a brief came before its skills: %v", early)
	}
	for _, want := range []string{"add the till", "Take the test command from CI.", "~/.claude/skills/write-tests/SKILL.md", "only a job counts whose command is `go test ./...`"} {
		if !relayed(r.boxes[rep.Agent], want) {
			t.Errorf("no %q in the new agent's brief", want)
		}
	}
	if kind, ruled, err := r.f.db.TaskKind("T-till"); kind != "backend" || !ruled || err != nil {
		t.Errorf("kind %q, ruled %v, %v", kind, ruled, err)
	}
	// The new agent's report is held to the same command.
	branch := "fleet/" + rep.Agent + "/till"
	r.work(t, branch, "till.go", "package till\n")
	head := r.work(t, branch, "till_test.go", "package till\n")
	r.proofCmd(t, job1, rep.Agent, "T-till", head, "true", 0, "")
	r.proofCmd(t, job2, rep.Agent, "T-till", head, "go test ./...", 0, "")
	if err := r.f.Tell(ctx, rep.Agent, "operator", reportOf(branch, head, job1), r.tick()); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "counts for rule code") {
		t.Errorf("another command: %v", err)
	}
	if err := r.f.Tell(ctx, rep.Agent, "operator", reportOf(branch, head, job2), r.tick()); err != nil {
		t.Errorf("the right one: %v", err)
	}
}

func TestAReportIsNeverHeldForGood(t *testing.T) {
	t.Parallel()
	r, agent, task, _ := ruled(t, mergePlan, testRules)
	for i := range maxSentBack + 1 {
		err := r.f.Tell(context.Background(), agent, "lead-shop", "It works.\n\ndone", r.tick())
		if (err == nil) != (i == maxSentBack) {
			t.Fatalf("try %d: %v", i+1, err)
		}
	}
	rs, err := r.f.db.TaskReports(task, 0)
	if err != nil || len(rs) != 1 || !strings.Contains(rs[0].Text, "[fleetd] This report does not hold") {
		t.Fatalf("%+v %v", rs, err)
	}
	// Rules that cannot be read hold no report either.
	writeFile(t, filepath.Join(r.f.cfg.Skills.Library[0], rules.FileName), "rules: 1")
	if err := r.f.Tell(context.Background(), agent, "lead-shop", "It works.\n\ndone", r.tick()); err != nil {
		t.Fatal(err)
	}
}

func TestAReportQueuedWhileFleetdWasAwayIsDeliveredWithWhatItLacks(t *testing.T) {
	t.Parallel()
	r, agent, task, _ := ruled(t, mergePlan, testRules)
	r.f.deliverOutbox(context.Background(), agent, r.boxes[agent], []reconcile.Outboxed{{File: "1-1.json", To: "lead-shop", Text: "It works.\n\ndone", At: r.now}}, r.tick())
	rs, err := r.f.db.TaskReports(task, 0)
	if err != nil || len(rs) != 1 || !strings.Contains(rs[0].Text, "does not hold") {
		t.Fatalf("%+v %v", rs, err)
	}
}

func TestAPlanTasksKindReachesItsRulesOnDispatch(t *testing.T) {
	t.Parallel()
	f, boxes, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart, kind: backend}, {id: docs}]}]`)
	homes := withSkills(t, f)
	withRules(t, f, testRules)
	if _, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	for item, core := range map[string]bool{"cart": true, "docs": false} {
		pt := planTask(t, f, item)
		ft, err := f.db.Task(pt.Task)
		if err != nil {
			t.Fatalf("%s: %+v %v", item, pt, err)
		}
		if _, ruled, err := f.db.TaskKind(pt.Task); err != nil || !ruled {
			t.Errorf("%s: ruled %v %v", item, ruled, err)
		}
		if got := relayed(boxes[ft.Agent], "- Take the test command from CI."); got != core {
			t.Errorf("%s: core rules in its brief: %v", item, got)
		}
		if got := strings.Join(installed(t, homes[ft.Agent]), " "); strings.Contains(got, "write-tests") != core || !strings.Contains(got, "browser-tests") {
			t.Errorf("%s: skills %s", item, got)
		}
	}
}

func TestAChangedScreenNeedsABrowserResultOfItsCommit(t *testing.T) {
	t.Parallel()
	r, agent, task, branch := ruled(t, mergePlan, testRules)
	r.work(t, branch, "web/cart.tsx", "export {}\n")
	head := r.work(t, branch, "web/cart.test.tsx", "it('x')\n")
	r.proofJob(t, job1, agent, task, head, 0, "")
	tell := func(id string) error {
		r.f.ruling.back = nil
		return r.f.Tell(context.Background(), agent, "lead-shop", reportOf(branch, head, id), r.tick())
	}
	if err := tell(job1); err == nil || !strings.Contains(err.Error(), check.BrowserFile) || !strings.Contains(err.Error(), "browser-tests") {
		t.Fatalf("no browser result: %v", err)
	}
	r.proofJob(t, job2, agent, task, head, 0, `{"stats":{"expected":0,"unexpected":0,"skipped":3}}`)
	if err := tell(job2); err == nil || !strings.Contains(err.Error(), "no browser test passed") {
		t.Fatalf("nothing ran: %v", err)
	}
	r.proofJob(t, job3, agent, task, head, 0, `{"stats":{"expected":3,"unexpected":0}}`)
	if err := tell(job3); err != nil {
		t.Fatal(err)
	}
}

func TestTheMergeGateHoldsAChangeToTheRulesAgain(t *testing.T) {
	t.Parallel()
	r, _, _, _ := ruled(t, mergePlan, testRules)
	r.reported(t, "cart.go", "package cart\n") // done, with no report the rules saw
	m := r.queue(t)
	if m.CI != ledger.GateFailed || !strings.Contains(m.Error, "no test did") || !strings.Contains(m.Error, "names no job") || m.CIJob != "" {
		t.Fatalf("%+v", m)
	}
}

func TestAMergeThatHoldsTheRulesGoesOnToItsChecks(t *testing.T) {
	t.Parallel()
	r, _, _, _ := ruled(t, mergePlan, strings.Replace(testRules, "checks: [tests, report, job]", "checks: [tests]", 1))
	r.reported(t, "cart_test.go", "package cart\n")
	if m := r.queue(t); m.CI != ledger.GatePending || m.CIJob == "" {
		t.Fatalf("%+v", m)
	}
}

func TestAPlanThatRequiresChecksAndNamesNoneDoesNotPass(t *testing.T) {
	t.Parallel()
	none := strings.Replace(mergePlan, "checks:\n  - {name: test, run: \"go test ./...\"}\n", "", 1)
	if none == mergePlan {
		t.Fatal("the plan still has its check")
	}
	r := newMergeRig(t, none)
	r.reported(t, "cart.go", "package cart\n")
	if m := r.queue(t); m.CI != ledger.GateSkipped {
		t.Fatalf("without the setting: %+v", m)
	}
	r = newMergeRig(t, "require_checks: true\n"+none)
	r.reported(t, "cart.go", "package cart\n")
	if m := r.queue(t); m.CI != ledger.GateFailed || !strings.Contains(m.Error, "require_checks") {
		t.Fatalf("with it: %+v", m)
	}
}

func TestAJobRecordsItsCommitOnlyFromACleanWorktree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, agent, _, branch := ruled(t, mergePlan, testRules)
	head := r.work(t, branch, "cart.go", "package cart\n")
	wt := filepath.Join(r.f.cfg.Code, ".worktrees", agent, "cart") // where an agent's worktrees are
	gitIn(t, r.canon, "worktree", "add", "--quiet", "--detach", wt, head)
	inner := r.f.box
	r.f.box = func(name string) Box {
		if b, ok := inner(name).(*box); ok {
			return &homeBox{box: b, home: r.root}
		}
		return inner(name)
	}
	commit := func(dir string) string {
		j, err := r.f.SubmitJob(ctx, fleetapi.JobRequest{From: agent, Cmd: "go test ./...", Dir: dir}, r.tick())
		if err != nil {
			t.Fatal(err)
		}
		r.runChecks()
		got, err := r.f.db.GetJob(j.ID)
		if err != nil || got.State != ledger.JobDone {
			t.Fatalf("%+v %v", got, err)
		}
		return got.CleanCommit
	}
	if got := commit(wt); got != head {
		t.Fatalf("clean: %q, want %q", got, head)
	}
	sub := filepath.Join(wt, "sub")
	writeFile(t, filepath.Join(sub, "a.go"), "package sub\n")
	gitIn(t, wt, "add", "-A")
	gitIn(t, wt, "commit", "--quiet", "-m", "sub")
	if got := commit(sub); got != "" {
		t.Fatalf("from below the top: %q", got)
	}
	writeFile(t, filepath.Join(wt, "new.go"), "package cart\n")
	if got := commit(wt); got != "" {
		t.Fatalf("with an uncommitted file: %q", got)
	}
}
