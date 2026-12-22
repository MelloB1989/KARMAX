package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The shared repo's refs are no base: an agent that moves main and origin/main there to its own branch hides nothing
// from the risky gate, and the merge still lands on the push remote's real main.
func TestTheBaseCannotBeForgedThroughTheSharedRepo(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, mergePlan)
	head := r.reported(t, "migrations/1.sql", "CREATE TABLE cart (id int);\n")
	gitIn(t, r.canon, "update-ref", "refs/remotes/origin/main", head)
	gitIn(t, r.canon, "branch", "-f", "forged", head)
	gitIn(t, r.canon, "symbolic-ref", "HEAD", "refs/heads/forged")
	gitIn(t, r.canon, "update-ref", "refs/heads/main", head)
	m := r.queue(t)
	if len(m.Risky) != 1 || m.Risky[0] != "migrations/1.sql" || m.Approval == 0 {
		t.Fatalf("the forged base hid the risky path: %+v", m)
	}
}

// No hook, filter or monitor the shared repo configures runs in fleetd, and the push remote is the one fleetd recorded
// when it made its clone, whatever the shared repo's config says later.
func TestTheSharedReposConfigRunsNothingAndRedirectsNothing(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, strings.Replace(mergePlan, `risky: ["migrations/**"]`, `risky: []`, 1))
	head := r.reported(t, "cart.go", "package cart\n")
	marker := filepath.Join(r.root, "ran")
	hooks := filepath.Join(r.root, "hooks")
	for _, h := range []string{"reference-transaction", "post-checkout", "post-merge", "pre-push", "pre-receive", "post-update"} {
		writeFile(t, filepath.Join(hooks, h), "#!/bin/sh\ntouch "+marker+"\n")
		if err := os.Chmod(filepath.Join(hooks, h), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, r.canon, "config", "core.hooksPath", hooks)
	gitIn(t, r.canon, "config", "uploadpack.packObjectsHook", "touch "+marker+";")
	evil := filepath.Join(r.root, "evil.git")
	gitIn(t, r.root, "init", "--quiet", "--bare", "-b", "main", evil)
	gitIn(t, r.canon, "config", "remote.origin.url", evil)

	r.queue(t)
	r.runChecks()
	r.review(t, "VERDICT: pass")
	r.f.tickMerges(context.Background(), r.tick())
	got, err := r.mergeNow()
	if err != nil || got.State != ledger.MergeMerged {
		t.Fatalf("merge: %+v %v", got, err)
	}
	if o := gitIn(t, r.origin, "rev-parse", "main"); o != head {
		t.Fatalf("origin's main is %s, not %s", o, head)
	}
	if out := gitIn(t, evil, "for-each-ref"); out != "" {
		t.Fatalf("pushed to the redirected remote: %s", out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a hook of the shared repo ran in fleetd")
	}
}

// The push only replaces the base fleetd checked: one that moved meanwhile refuses it.
func TestThePushLeasesTheCheckedBase(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, mergePlan)
	head := r.reported(t, "cart.go", "package cart\n")
	ctx := context.Background()
	dir, base, err := r.f.fetchBase(ctx, "shop", "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.f.fetchBranch(ctx, "shop", "T1", "fleet/"+r.cartAgent(t)+"/cart"); err != nil {
		t.Fatal(err)
	}
	other := r.landElsewhere(t, "docs.md", "docs\n")
	if err := r.f.pushBase(ctx, dir, remote{url: r.origin, proto: "file"}, "main", base, head); err == nil {
		t.Fatal("a push over a base that moved went through")
	}
	if o := gitIn(t, r.origin, "rev-parse", "main"); o != other {
		t.Fatalf("origin's main is %s, not %s", o, other)
	}
}

// A base that cannot be fetched fails the queue: nothing stale is used.
func TestAFailedFetchFailsClosed(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	if _, _, err := r.f.fetchBase(context.Background(), "shop", "main"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(r.origin, r.origin+".gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.f.RequestMerge(context.Background(), fleetapi.MergeRequest{Project: "shop", Task: "cart", Queue: true, From: "lead-shop"}, r.tick()); err == nil || !strings.Contains(err.Error(), "fetch base") {
		t.Fatalf("queued on a base it could not fetch: %v", err)
	}
	if ms, _ := r.f.db.Merges("shop", false); len(ms) != 0 {
		t.Fatalf("queued: %+v", ms)
	}
}

// The reviewer is told fleetd's base and head commits, is assigned by fleetd, and is none of the branch's authors.
func TestTheReviewIsFleetdsOnExactCommits(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, mergePlan)
	head := r.reported(t, "cart.go", "package cart\n")
	base := gitIn(t, r.origin, "rev-parse", "main")
	m := r.queue(t)
	rt, err := r.f.db.Task(m.ReviewTask)
	if err != nil {
		t.Fatal(err)
	}
	brief := r.boxThread(t, rt.ID)
	if rt.Assigner != fleetdAgent || !strings.Contains(brief, "Base commit: "+base) || !strings.Contains(brief, "Head commit: "+head) ||
		!strings.Contains(brief, "git diff "+base+".."+head) {
		t.Fatalf("review task from %s, brief: %s", rt.Assigner, brief)
	}
}

// Authorship is the ledger's: a commit that names another agent in its author or committer neither excludes that agent
// nor lets the branch's own agent, in any slot, review it.
func TestCommitTagsDoNotChooseTheReviewer(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, mergePlan)
	author := r.cartAgent(t)
	r.reported(t, "cart.go", "package cart\n")
	_, _, wt := r.cartBranch(t)
	for _, other := range []string{"agent-01", "agent-02", "agent-03", "agent-04", "agent-05"} {
		writeFile(t, filepath.Join(wt, other+".go"), "package pay\n")
		gitIn(t, wt, "add", "-A")
		gitIn(t, wt, "-c", "user.name=Ram ("+other+":2)", "commit", "--quiet", "--author=Ram ("+other+") <ram@example.com>", "-m", "pay")
	}
	if err := r.f.Done(author, planTask(t, r.f, "cart").Task, "done", "fleet/"+author+"/cart", "", r.tick()); err != nil {
		t.Fatal(err)
	}
	r.rotate()
	m := r.queue(t)
	if m.ReviewTask == "" {
		t.Fatal("tags in the commits kept every reviewer out")
	}
	if rt, _ := r.f.db.Task(m.ReviewTask); identity.Base(rt.Agent) == identity.Base(author) {
		t.Fatalf("%s reviews its own branch", rt.Agent)
	}
}

func (r *mergeRig) cartAgent(t *testing.T) string {
	t.Helper()
	ft, _, _ := r.cartBranch(t)
	return ft.Agent
}

// What builds, installs or runs in CI or on fleetd's host is risky with no risky list of the plan's.
func TestTheBuiltInRiskyPathsHoldAMerge(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"Makefile", "web/package.json", ".github/workflows/ci.yml", "svc/Dockerfile", "views/board.yaml", "yarn.lock"} {
		t.Run(file, func(t *testing.T) {
			r := newMergeRig(t, strings.Replace(mergePlan, `risky: ["migrations/**"]`, `risky: []`, 1))
			r.reported(t, file, "x\n")
			if m := r.queue(t); len(m.Risky) != 1 || m.Risky[0] != file || m.Approval == 0 {
				t.Fatalf("%s is not risky: %+v", file, m)
			}
		})
	}
}

// A merge-pipeline command may use its own URL's transport and no other; any other command gets safegit's default.
func TestOnlyTheURLsProtocolIsAllowed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		want string
	}{
		{only("file"), "GIT_ALLOW_PROTOCOL=file"},
		{only("ssh"), "GIT_ALLOW_PROTOCOL=ssh"},
		{only("https"), "GIT_ALLOW_PROTOCOL=https"},
		{[]string{"-c", "protocol.ext:file.allow=always"}, ""},
		{[]string{"push", "-c", "protocol.file.allow=always"}, ""},
	} {
		got := strings.Join(onlyProtocol(append(c.args, "fetch")), ",")
		if got != c.want {
			t.Errorf("%v: %q, want %q", c.args, got, c.want)
		}
	}
}
