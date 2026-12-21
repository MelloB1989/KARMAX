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
)

// A view's command runs on fleetd's host only once the operator approved
// its hash: in the project's repo, with a scrubbed environment, a timeout
// and an output cap. Nobody else decides, and a guest never asks.
func TestAViewCommandRunsOnlyOnceTheOperatorApprovedIt(t *testing.T) {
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
		if _, err := f.Decide(id, ledger.Operator, true, "", now); err != nil {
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
		if _, err := f.Decide(id, by, true, "", now); !errors.Is(err, ErrRefused) {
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
	if _, err := f.Decide(run(denied, true, 0).Approval, ledger.Operator, false, "no network", now); err != nil {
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
