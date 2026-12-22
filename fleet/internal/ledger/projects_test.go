package ledger

import (
	"errors"
	"testing"
	"time"
)

// An import keeps a task's live state, cancels one dropped from the plan and replaces depends_on links.
func TestImportPlanKeepsLiveStateAndCancelsDropped(t *testing.T) {
	t.Parallel()
	db := open(t)
	if err := db.PutProject(Project{ID: "shop", Repo: "shop", PlanPath: ".fleet/plan.yaml", Base: "main", Created: t0, Updated: t0}); err != nil {
		t.Fatal(err)
	}
	plan := Plan{Commit: "a1", Milestones: []Milestone{{ID: "m1", Ord: 1, Title: "Accounts"}},
		Tasks:   []PlanTask{{ID: "api", Milestone: "m1", Title: "API"}, {ID: "web", Milestone: "m1", Title: "Web", Skills: []string{"react"}}},
		Depends: []TaskLink{{Src: "web", Dst: "api"}}}
	if err := db.ImportPlan("shop", plan, t0); err != nil {
		t.Fatal(err)
	}
	working, task := PlanWorking, "20261221-api-1"
	if err := db.UpdatePlanTask("shop", "api", PlanTaskUpdate{State: &working, Task: &task}, t0); err != nil {
		t.Fatal(err)
	}
	plan.Commit = "a2"
	plan.Tasks = plan.Tasks[:1]
	plan.Tasks[0].Title = "Accounts API"
	plan.Depends = nil
	if err := db.ImportPlan("shop", plan, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	ts, err := db.PlanTasks("shop", "")
	if err != nil || len(ts) != 2 {
		t.Fatalf("tasks: %v %v", ts, err)
	}
	if ts[0].ID != "api" || ts[0].State != PlanWorking || ts[0].Task != task || ts[0].Title != "Accounts API" {
		t.Fatalf("api lost its live state: %+v", ts[0])
	}
	if ts[1].State != PlanCancelled {
		t.Fatalf("web was dropped, want cancelled: %+v", ts[1])
	}
	if l, _ := db.Links("shop", false); len(l) != 0 {
		t.Fatalf("links after the import dropped them: %v", l)
	}
	if p, _ := db.Project("shop"); p.PlanCommit != "a2" {
		t.Fatalf("plan commit %q", p.PlanCommit)
	}
	if got, _ := db.PlanTaskOf(task); got == nil || got.ID != "api" {
		t.Fatalf("plan task of %s: %+v", task, got)
	}
	if err := db.ImportPlan("nope", plan, t0); !errors.Is(err, ErrNoProject) {
		t.Fatalf("unknown project: %v", err)
	}
}

// A blocked_on link resolves when its target merges.
func TestBlockedLinkResolves(t *testing.T) {
	t.Parallel()
	db := open(t)
	id, err := db.AddLink(TaskLink{Project: "shop", Src: "checkout", Dst: "cart", Kind: LinkBlockedOn, Reason: "Reserve()", By: "agent-06", At: t0})
	if err != nil || id == 0 {
		t.Fatal(id, err)
	}
	if again, _ := db.AddLink(TaskLink{Project: "shop", Src: "checkout", Dst: "cart", Kind: LinkBlockedOn, At: t0}); again != id {
		t.Fatalf("the same link twice is one: %d %d", id, again)
	}
	got, err := db.ResolveLinks("shop", "cart", t0.Add(time.Hour))
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	if open, _ := db.Links("shop", true); len(open) != 0 {
		t.Fatalf("still open: %v", open)
	}
}

// Jobs, artifacts, snapshots, merges and peer messages round-trip.
func TestBigProjectRowsRoundTrip(t *testing.T) {
	t.Parallel()
	db := open(t)
	if err := db.AddJob(Job{ID: "j1", Task: "t1", Project: "shop", Agent: "agent-01", Kind: JobTest, Cmd: "go test ./...",
		CPU: 4, MemGB: 8, DiskGB: 10, Timeout: time.Hour, Secrets: []string{"npm"}, Queued: t0}); err != nil {
		t.Fatal(err)
	}
	running, host, zero := JobRunning, "build-1", 0
	if err := db.UpdateJob("j1", JobUpdate{State: &running, Host: &host, ExitCode: &zero}); err != nil {
		t.Fatal(err)
	}
	j, err := db.GetJob("j1")
	if err != nil || j.State != JobRunning || j.Host != "build-1" || j.Timeout != time.Hour || len(j.Secrets) != 1 || j.ExitCode == nil {
		t.Fatalf("job: %+v %v", j, err)
	}
	if js, _ := db.Jobs(JobQuery{States: []string{JobQueued}}); len(js) != 0 {
		t.Fatalf("queued: %v", js)
	}
	if _, err := db.AddArtifact(Artifact{Task: "t1", Project: "shop", Name: "shot.png", Kind: ArtifactScreenshot, Path: "/a/shot.png", Size: 10, At: t0}); err != nil {
		t.Fatal(err)
	}
	if as, _ := db.Artifacts("shop", ""); len(as) != 1 || as[0].Kind != ArtifactScreenshot {
		t.Fatalf("artifacts: %v", as)
	}
	if _, err := db.AddSnapshot(Snapshot{Task: "t1", Agent: "agent-01", Repo: "shop", Base: "main", Ref: "refs/fleet/snap/t1/1", Files: 2, Added: 9, At: t0}); err != nil {
		t.Fatal(err)
	}
	if refs, _ := db.DropSnapshotsBefore("t1", t0.Add(time.Second)); len(refs) != 1 {
		t.Fatalf("dropped: %v", refs)
	}
	mid, err := db.AddMerge(Merge{Project: "shop", Task: "t1", Repo: "shop", Branch: "fleet/agent-01/x", Base: "main", Risky: []string{"migrations/1.sql"}, At: t0})
	if err != nil {
		t.Fatal(err)
	}
	passed := GatePassed
	if err := db.UpdateMerge(mid, MergeUpdate{Review: &passed, CI: &passed}, t0); err != nil {
		t.Fatal(err)
	}
	if ms, _ := db.Merges("shop", true); len(ms) != 1 || ms[0].Review != GatePassed || len(ms[0].Risky) != 1 {
		t.Fatalf("merges: %+v", ms)
	}
	if err := db.AddRelay(Relay{From: "agent-06", To: "agent-01", Text: "need Reserve", Kind: KindBlocker, Task: "t2", ToTask: "t1", Project: "shop", At: t0}); err != nil {
		t.Fatal(err)
	}
	if err := db.AddRelay(Relay{From: "agent-06", To: "operator", Text: "a report", At: t0}); err != nil {
		t.Fatal(err)
	}
	msgs, err := db.PeerMessages(ThreadQuery{Project: "shop"})
	if err != nil || len(msgs) != 1 || msgs[0].ToTask != "t1" || msgs[0].Kind != KindBlocker {
		t.Fatalf("peer messages: %+v %v", msgs, err)
	}
	if err := db.MarkRead(msgs[0].ID, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if msgs, _ := db.PeerMessages(ThreadQuery{Task: "t1"}); len(msgs) != 1 || msgs[0].ReadAt.IsZero() {
		t.Fatalf("read: %+v", msgs)
	}
	if _, err := db.AddApproval(Approval{Agent: "lead-shop", Tool: "merge", Kind: ApprovalMerge, Project: "shop", Ref: "merge 1", At: t0, Expires: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if as, _ := db.Approvals(Pending, 0); len(as) != 1 || as[0].Kind != ApprovalMerge || as[0].Project != "shop" {
		t.Fatalf("approvals: %+v", as)
	}
	if err := db.OpenTask("t1", "agent-01", "lead-shop", t0); err != nil {
		t.Fatal(err)
	}
	if err := db.SetTaskSkills("t1", []string{"go-service"}); err != nil {
		t.Fatal(err)
	}
	if s, _ := db.TaskSkills("t1"); len(s) != 1 || s[0] != "go-service" {
		t.Fatalf("skills: %v", s)
	}
}
