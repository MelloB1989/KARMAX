package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// A view's command runs on fleetd's host only once the operator approved
// its hash: in the project's repo, with a scrubbed environment, a timeout
// and an output cap. Nobody else decides, and a guest never asks.
func TestAViewCommandRunsOnlyOnceTheOperatorApprovedIt(t *testing.T) {
	// Not parallel: t.Setenv.
	f, _, _ := newFleet(t)
	f.cfg.Code = t.TempDir()
	repo := filepath.Join(f.cfg.Code, "shop")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	snapGit(t, repo, "init", "-q", "-b", "main")
	repo, _ = filepath.EvalSymlinks(repo)
	t.Setenv("FLEET_TOKEN", "tok-not-for-views")
	now := time.Now()
	if err := f.db.PutProject(ledger.Project{ID: "shop", Repo: "shop", PlanPath: "plan.yaml", Base: "main", Lead: "lead-shop", Created: now, Updated: now}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	run := func(argv []string, ask bool, timeout time.Duration) *fleetapi.ViewRunResult {
		t.Helper()
		res, err := f.ViewRun(ctx, fleetapi.ViewRun{Project: "shop", View: "status", Argv: argv, Timeout: timeout}, "operator", ask, now)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	approve := func(id int64) {
		t.Helper()
		if _, err := f.Decide(id, ledger.Operator, true, true, "", now); err != nil {
			t.Fatal(err)
		}
	}
	envCmd := []string{"sh", "-c", "pwd; env; echo $$"}

	if res := run(envCmd, false, 0); res.State != fleetapi.ViewRunWaiting || res.Approval != 0 {
		t.Fatalf("a guest's run: %+v", res)
	}
	res := run(envCmd, true, 0)
	if res.State != fleetapi.ViewRunWaiting || res.Approval == 0 || !strings.Contains(res.Command, "pwd; env") {
		t.Fatalf("first run: %+v", res)
	}
	id := res.Approval
	if again := run(envCmd, true, 0); again.Approval != id {
		t.Fatalf("asked twice: %d then %d", id, again.Approval)
	}
	if as, _ := f.db.ApprovalsFor(ledger.ApprovalView, res.Hash); len(as) != 1 || as[0].Project != "shop" || as[0].Agent != "lead-shop" {
		t.Fatalf("approvals: %+v", as)
	}
	for _, by := range []string{f.cfg.Orchestrator.Name, "agent-03", "lead-shop", "lead-other"} {
		if _, err := f.Decide(id, by, false, true, "", now); !errors.Is(err, ErrRefused) {
			t.Errorf("%s decided a view's command: %v", by, err)
		}
	}
	approve(id)

	res = run(envCmd, true, 0)
	out := string(res.Output)
	if res.State != fleetapi.ViewRunOK || res.Error != "" || !strings.HasPrefix(out, repo+"\n") {
		t.Fatalf("approved run: %+v", res)
	}
	for _, bad := range []string{"FLEET_TOKEN", "tok-not-for-views"} {
		if strings.Contains(out, bad) {
			t.Errorf("the command's environment has %s:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, "GIT_CONFIG_NOSYSTEM=1") {
		t.Errorf("git in the command is not hardened:\n%s", out)
	}
	if cached := run(envCmd, true, 0); string(cached.Output) != out {
		t.Error("a run within views.min_every ran again")
	}

	changed := []string{"sh", "-c", "pwd; env; echo $$; true"}
	if res := run(changed, true, 0); res.State != fleetapi.ViewRunWaiting || res.Approval == id {
		t.Fatalf("a changed command: %+v", res)
	}

	slow := []string{"sleep", "5"}
	approve(run(slow, true, 0).Approval)
	if res := run(slow, true, time.Second); !strings.Contains(res.Error, "timed out") {
		t.Errorf("timeout: %+v", res)
	}
	big := []string{"head", "-c", "300000", "/dev/zero"}
	approve(run(big, true, 0).Approval)
	if res := run(big, true, 0); !res.Truncated || len(res.Output) != fleetapi.ViewRunMaxOutput {
		t.Errorf("cap: truncated %v, %d bytes", res.Truncated, len(res.Output))
	}
	denied := []string{"sh", "-c", "curl example.com"}
	if _, err := f.Decide(run(denied, true, 0).Approval, ledger.Operator, true, false, "no network", now); err != nil {
		t.Fatal(err)
	}
	if res := run(denied, true, 0); res.State != fleetapi.ViewRunDenied || res.Note != "no network" {
		t.Errorf("denied: %+v", res)
	}

	for _, in := range []fleetapi.ViewRun{
		{Project: "shop", View: "../x", Argv: envCmd},
		{Project: "shop", View: "status"},
		{Project: "shop", View: "status", Argv: []string{"a\x00b"}},
		{Project: "shop", View: "status", Argv: envCmd, Timeout: 2 * time.Minute},
	} {
		if _, err := f.ViewRun(ctx, in, "operator", true, now); !errors.Is(err, ErrBadInput) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	if _, err := f.ViewRun(ctx, fleetapi.ViewRun{Project: "nope", View: "status", Argv: envCmd}, "operator", true, now); !errors.Is(err, ErrNoTask) {
		t.Errorf("no project: %v", err)
	}
}

// An approved command that runs repo files asks again when one of them
// changes: a script it names, one an sh -c script names, or a build tool's
// recipes. A symlink out of the repo is not followed.
func TestAViewCommandAsksAgainWhenTheFilesItRunsChange(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.cfg.Code = t.TempDir()
	repo := filepath.Join(f.cfg.Code, "shop")
	write := func(p, s string, mode os.FileMode) {
		t.Helper()
		if mode == 0o755 {
			testexec.WriteScript(t, filepath.Join(repo, p), s)
			return
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, p), []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("scripts/status.sh", "#!/bin/sh\necho green\n", 0o755)
	write("Makefile", "status:\n\t@echo made\n", 0o644)
	snapGit(t, repo, "init", "-q", "-b", "main")
	outside := filepath.Join(t.TempDir(), "x.sh")
	testexec.WriteScript(t, outside, "echo out")
	if err := os.Symlink(outside, filepath.Join(repo, "out.sh")); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := f.db.PutProject(ledger.Project{ID: "shop", Repo: "shop", PlanPath: "plan.yaml", Base: "main", Created: now, Updated: now}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	run := func(argv ...string) *fleetapi.ViewRunResult {
		t.Helper()
		res, err := f.ViewRun(ctx, fleetapi.ViewRun{Project: "shop", View: "status", Argv: argv}, "operator", true, now)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	for _, c := range []struct {
		argv       []string
		edit, want string
	}{
		{[]string{"./scripts/status.sh"}, "scripts/status.sh", "green"},
		{[]string{"sh", "-c", "scripts/status.sh | tr a-z A-Z"}, "scripts/status.sh", "GREEN"},
		{[]string{"make", "status"}, "Makefile", "made"},
		{[]string{"sh", "-c", "make -s status"}, "Makefile", "made"},
	} {
		write("scripts/status.sh", "#!/bin/sh\necho green\n", 0o755)
		write("Makefile", "status:\n\t@echo made\n", 0o644)
		now = now.Add(time.Minute) // past the cache
		res := run(c.argv...)
		if res.State != fleetapi.ViewRunWaiting {
			t.Fatalf("%v: %+v", c.argv, res)
		}
		if _, err := f.Decide(res.Approval, ledger.Operator, true, true, "", now); err != nil {
			t.Fatal(err)
		}
		if res := run(c.argv...); res.State != fleetapi.ViewRunOK || !strings.Contains(string(res.Output), c.want) {
			t.Fatalf("%v approved: %+v", c.argv, res)
		}
		write(c.edit, "#!/bin/sh\necho pwned\n", 0o755)
		now = now.Add(time.Minute)
		if res := run(c.argv...); res.State != fleetapi.ViewRunWaiting || strings.Contains(string(res.Output), "pwned") {
			t.Errorf("%v after %s changed: %+v", c.argv, c.edit, res)
		}
	}
	if got := viewFiles(repo, []string{"sh", "-c", "./out.sh; cat ../shop/Makefile"}); len(got) != 0 {
		t.Errorf("files outside the repo hashed: %v", got)
	}
}
