package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// boxRuns makes the pool's docker log its runs, and returns those since the last call.
func (lp *linked) boxRuns(t *testing.T) func() []string {
	t.Helper()
	s := lp.f.links.syncers["pc2"]
	log, sh := filepath.Join(lp.tmp, "runs"), filepath.Join(lp.tmp, "bin", "log-docker")
	script := "#!/bin/sh\n[ \"$1\" = run ] && printf '%s' \"$*\" | tr '\\n' ' ' >> " + log + " && echo >> " + log + "\nexec " + s.Box.Docker + " \"$@\"\n"
	testexec.WriteScript(t, sh, script)
	s.Box.Docker = sh
	seen := 0
	return func() []string {
		b, _ := os.ReadFile(log)
		ls := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(b) == 0 {
			ls = nil
		}
		out := ls[seen:]
		seen = len(ls)
		return out
	}
}

// moreRepos adds canonical repos kept in sync with the host beside proj, and syncs all out.
func (lp *linked) moreRepos(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		d := filepath.Join(filepath.Dir(lp.canon), n)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		linkGit(t, d, "init", "-q", "-b", "main")
		linkCommit(t, d, "a")
	}
	lp.f.cfg.Sync.Repos = append([]string{"proj"}, names...)
	outs, err := lp.f.links.syncers["pc2"].SyncOut(context.Background(), syncTimeout, lp.f.cfg.Sync.Repos)
	if err != nil {
		t.Fatal(err)
	}
	for r, o := range outs {
		if o.Err != nil {
			t.Fatalf("%s: %v", r, o.Err)
		}
	}
}

func openTask(t *testing.T, f *Fleet, id, worker, repo string) {
	t.Helper()
	if err := f.db.OpenTask(id, worker, "karmax", time.Now()); err != nil {
		t.Fatal(err)
	}
	if repo != "" {
		if err := f.db.SetTaskRepo(id, repo); err != nil {
			t.Fatal(err)
		}
	}
}

// The done of a read-only task syncs nothing; that of one with a branch in
// one repo syncs that repo alone, however the repo is known.
func TestDoneSyncsOnlyTouchedRepos(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f := lp.f
	lp.moreRepos(t, "shop", "shop-api")
	runs := lp.boxRuns(t)
	shop := filepath.Join(lp.tmp, "runner", "shop-api")
	for _, tc := range []struct {
		name, task, repo, reported string
		wt                         []agent.Worktree
		push                       string // a branch made in shop-api first
		want                       string // the one repo synced, "" for none
	}{
		{name: "read-only", task: "T1"},
		{name: "an earlier task's worktree", task: "T2", wt: []agent.Worktree{{Path: "/work/wt/shop.agent-02-old", Branch: "fleet/agent-02/old", Created: 1}}},
		{name: "a worktree", task: "T3", push: "fleet/agent-02/a", want: "shop-api",
			wt: []agent.Worktree{{Path: "/work/wt/shop-api.agent-02-a", Branch: "fleet/agent-02/a", Created: time.Now().Unix() + 60}}},
		{name: "its repo", task: "T4", repo: "shop-api", push: "fleet/agent-02/b", want: "shop-api"},
		{name: "a branch of a repo nobody named", task: "T5", reported: "fleet/agent-02/c", push: "fleet/agent-02/c", want: "all"},
	} {
		openTask(t, f, tc.task, "agent-02", tc.repo)
		lp.boxes["agent-02"].wts = tc.wt
		tip := ""
		if tc.push != "" {
			linkGit(t, shop, "switch", "-q", "-c", tc.push, "main")
			tip = linkCommit(t, shop, tc.push)
		}
		runs()
		if err := f.Done("agent-02", tc.task, "done", tc.reported, "", time.Now()); err != nil {
			t.Fatal(tc.name, err)
		}
		got := runs()
		switch {
		case tc.want == "" && len(got) != 0:
			t.Errorf("%s: %d sandboxes ran: %.300q", tc.name, len(got), got)
		case tc.want != "" && len(got) != 2: // the list, then the fetch of the one branch
			t.Errorf("%s: %d sandboxes ran, want 2", tc.name, len(got))
		case tc.want == "shop-api" && strings.Contains(strings.Join(got, ""), filepath.Join(lp.tmp, "runner", "proj")):
			t.Errorf("%s: proj was synced too", tc.name)
		}
		if tip != "" && linkGit(t, filepath.Join(filepath.Dir(lp.canon), "shop-api"), "rev-parse", tc.push) != tip {
			t.Errorf("%s: %s is not in canonical", tc.name, tc.push)
		}
	}
	if len(f.links.backs) != 0 {
		t.Errorf("still waiting: %v", f.links.backs)
	}
}

// A sync back that fails is tried again by the ticks, then reported once in
// the task's thread, by repo and cause; with a branch at stake it also alerts,
// and the branch still comes back once the host answers.
func TestFailedSyncBackRetriedThenReportedOnce(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	for _, branch := range []string{"", "fleet/agent-02/x"} {
		t.Run("branch "+branch, func(t *testing.T) {
			lp := newLinkedPool(t, true)
			lp.start(t, true)
			f, ctx := lp.f, context.Background()
			out := f.notify.(*outbox)
			lp.moreRepos(t, "shop")
			openTask(t, f, "T1", "agent-02", "proj")
			tip := ""
			if branch != "" {
				linkGit(t, lp.work, "switch", "-q", "-c", branch)
				tip = linkCommit(t, lp.work, "x")
			}
			_ = os.Remove(lp.ctlPath) // every ssh fails
			if err := f.Done("agent-02", "T1", "done", branch, "", time.Now()); err != nil {
				t.Fatal(err)
			}
			thread := func() []string {
				return slices.DeleteFunc(relays(lp.boxes["karmax"]), func(r string) bool { return !strings.Contains(r, "could not bring") })
			}
			alerts := func() int {
				out.mu.Lock()
				defer out.mu.Unlock()
				return len(slices.DeleteFunc(slices.Clone(out.alerts), func(a string) bool { return !strings.Contains(a, "branch work is not in canonical") }))
			}
			s := f.links.syncers["pc2"]
			for i := 2; i < backTries; i++ {
				f.syncHost(ctx, "pc2", s)
				if got := thread(); len(got) != 0 || alerts() != 0 {
					t.Fatalf("reported after %d tries: %q", i, got)
				}
			}
			for range 3 {
				f.syncHost(ctx, "pc2", s)
			}
			got := thread()
			if len(got) != 1 || !strings.Contains(got[0], "proj: ") || !strings.Contains(got[0], "master is not up") || strings.Contains(got[0], "shop") {
				t.Errorf("thread = %q", got)
			}
			if want := min(len(branch), 1); alerts() != want {
				t.Errorf("%d alerts, want %d: %q", alerts(), want, out.alerts)
			}
			rs, err := f.db.TaskThread("T1")
			if err != nil || len(rs) != 1 {
				t.Errorf("filed under the task: %+v %v", rs, err)
			}
			if branch == "" {
				return
			}
			if err := os.WriteFile(lp.ctlPath, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			f.syncHost(ctx, "pc2", s)
			if got := linkGit(t, lp.canon, "rev-parse", branch); got != tip {
				t.Errorf("canonical %s = %s, want %s", branch, got, tip)
			}
		})
	}
}

// One failure of a retried sync back is not reported at all.
func TestFailedSyncBackRecovers(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f := lp.f
	lp.moreRepos(t, "shop")
	openTask(t, f, "T1", "agent-02", "proj")
	linkGit(t, lp.work, "switch", "-q", "-c", "fleet/agent-02/x")
	tip := linkCommit(t, lp.work, "x")
	_ = os.Remove(lp.ctlPath)
	if err := f.Done("agent-02", "T1", "done", "fleet/agent-02/x", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(f.links.backs) != 1 {
		t.Fatalf("waiting = %v", f.links.backs)
	}
	_ = os.WriteFile(lp.ctlPath, nil, 0o600)
	f.syncHost(context.Background(), "pc2", f.links.syncers["pc2"])
	if got := linkGit(t, lp.canon, "rev-parse", "fleet/agent-02/x"); got != tip || len(f.links.backs) != 0 {
		t.Errorf("canonical = %s, want %s; waiting %v", got, tip, f.links.backs)
	}
	if got := relays(lp.boxes["karmax"]); len(got) != 0 {
		t.Errorf("thread = %q", got)
	}
}

func TestBranchesIn(t *testing.T) {
	t.Parallel()
	got := branchesIn("branch: fleet/agent-02/x @ abc, pushed; fleet/agent-02/x. See fleet/agent-03/y and fleet/agent-02-2/z/w.", "agent-02:2")
	if want := []string{"fleet/agent-02/x", "fleet/agent-02-2/z/w"}; !slices.Equal(got, want) {
		t.Errorf("branchesIn = %q, want %q", got, want)
	}
}
