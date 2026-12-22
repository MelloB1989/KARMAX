package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A parked session's pick passes over the container it parked in when a sibling slot there holds another skill of the name.
func TestPickForPassesOverASlotWhoseSiblingHoldsTheSkillsName(t *testing.T) {
	t.Parallel()
	f, _, _ := newSlots(t)
	withLibs(t, f)
	ctx := context.Background()
	if _, err := f.Run(ctx, RunRequest{Brief: "x", Agent: "agent-01", Task: "T1", Project: "shop", Skills: []string{"go-service"}, AdminWork: true}, t0); err != nil {
		t.Fatal(err)
	}
	if got := f.pickFor("agent-01", "", "operator", nil, t0); got != "agent-01:2" {
		t.Fatalf("without skills: %q, want the parked container's agent-01:2", got)
	}
	want := []taskSkill{{name: "go-service", source: "project/web", sum: "x"}}
	if got := f.pickFor("agent-01", "", "operator", want, t0); got == "agent-01:2" || got == "" {
		t.Fatalf("with web's go-service: %q, want a slot of agent-02", got)
	}
}

// A resume whose skills cannot go in parks the task again with the try counted, so it stops after maxTries.
func TestAResumeWhoseSkillsFailCountsATry(t *testing.T) {
	t.Parallel()
	f, boxes, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart}, {id: checkout, skills: [postgres]}]}]`)
	homes := withSkills(t, f)
	ctx := context.Background()
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	parked, sid := parkCheckout(t, f, boxes)
	for n, h := range homes {
		h.fail = errors.New("container gone")
		if err := f.setInstalled(n, nil); err != nil { // what dispatch installed is forgotten, so the resume installs again
			t.Fatal(err)
		}
	}
	merge(t, f, "cart", t0.Add(3*time.Minute))
	for i := 1; i <= maxTries; i++ {
		f.tickPlans(ctx, t0.Add(3*time.Minute))
		c := planTask(t, f, "checkout")
		if c.State != ledger.PlanParked || c.Session != sid || c.Tries != i {
			t.Fatalf("after resume %d: %+v, want parked with %d tries", i, c, i)
		}
	}
	f.tickPlans(ctx, t0.Add(4*time.Minute))
	if c := planTask(t, f, "checkout"); c.Tries != maxTries {
		t.Fatalf("tried past maxTries: %+v", c)
	}
	if open, _ := f.db.Tasks(true, parked, 0); len(open) != 0 {
		t.Fatalf("a reservation stays open: %+v", open)
	}
}

// A plans pass stuck in git holds up neither the tick nor the next tick, which starts no second pass; Shutdown cancels it and waits.
func TestAStuckPlansPassStallsNeitherTheTickNorShutdown(t *testing.T) {
	t.Parallel()
	f, _, _, repo := shop(t, twoTasks)
	entered := make(chan struct{}, 8)
	var cut atomic.Bool
	f.git = func(ctx context.Context, dir string, args ...string) (string, error) {
		if args[0] != "rev-parse" {
			return repo.git(ctx, dir, args...)
		}
		entered <- struct{}{}
		<-ctx.Done()
		cut.Store(true)
		return "", ctx.Err()
	}
	ctx := context.Background()
	later := t0.Add(time.Hour)
	ticked := make(chan struct{})
	go func() {
		f.Tick(ctx, later)
		f.Tick(ctx, later.Add(time.Minute))
		close(ticked)
	}()
	select {
	case <-ticked:
	case <-time.After(10 * time.Second):
		t.Fatal("the tick waited on the plans pass")
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no plans pass started")
	}
	if len(entered) != 0 {
		t.Fatal("a second plans pass started while the first ran")
	}
	done := make(chan struct{})
	go func() { f.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Shutdown did not end the plans pass")
	}
	if !cut.Load() {
		t.Fatal("the pass's git was not cancelled")
	}
	f.tickProjects(ctx, later.Add(2*time.Minute))
	f.Settle()
	if len(entered) != 0 {
		t.Fatal("a plans pass started after Shutdown")
	}
}

// A pass dispatches no more than its room; none once shutdown has begun.
func TestAPlansPassDispatchesAtMostItsRoom(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, twoTasks)
	f.cfg.Projects.AutoDispatch = ptr(false)
	ctx := context.Background()
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	f.cfg.Projects.AutoDispatch = nil
	working := func() int {
		n := 0
		for _, id := range []string{"cart", "checkout"} {
			if planTask(t, f, id).State == ledger.PlanWorking {
				n++
			}
		}
		return n
	}
	room := 1
	f.advanceWith(ctx, "shop", t0, &room)
	if n := working(); n != 1 || room != 0 {
		t.Fatalf("%d dispatched with room for 1 (room left %d)", n, room)
	}
	f.advanceWith(ctx, "shop", t0, &room)
	if n := working(); n != 1 {
		t.Fatalf("%d dispatched with no room left", n)
	}
	f.Shutdown()
	room = 5
	f.advanceWith(ctx, "shop", t0, &room)
	if n := working(); n != 1 {
		t.Fatalf("%d dispatched after Shutdown", n)
	}
}

// Snapshots and their diffs serve every task: they run with projects off.
func TestSnapshotsRunWithProjectsOff(t *testing.T) {
	t.Parallel()
	r := newSnapRig(t)
	off := false
	r.f.cfg.Projects.Enabled = &off
	writeSnapFile(t, filepath.Join(r.wt, "a.go"), "package main\n")
	r.f.tickProjects(context.Background(), t0)
	r.f.Settle()
	if s, _ := r.f.db.Snapshots("T1"); len(s) != 1 {
		t.Fatalf("%d snapshots with projects off, want 1", len(s))
	}
}

// Shutdown cancels a snapshot pass and waits for it; no pass starts after.
func TestShutdownCancelsTheSnapshotPass(t *testing.T) {
	t.Parallel()
	r := newSnapRig(t)
	entered := make(chan struct{}, 4)
	var cut atomic.Bool
	r.f.snaps.in = func(ctx context.Context, worker, script string, args ...string) ([]byte, error) {
		entered <- struct{}{}
		<-ctx.Done()
		cut.Store(true)
		return nil, ctx.Err()
	}
	r.f.tickSnapshots(context.Background(), t0)
	<-entered
	done := make(chan struct{})
	go func() { r.f.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Shutdown did not end the snapshot pass")
	}
	if !cut.Load() {
		t.Fatal("the pass was not cancelled")
	}
	r.f.tickSnapshots(context.Background(), t0.Add(time.Hour))
	r.f.Settle()
	if len(entered) != 0 {
		t.Fatal("a snapshot pass started after Shutdown")
	}
	if !r.f.snaps.mu.TryLock() {
		t.Fatal("the pass lock is still held")
	}
}

// The refs of a task closed past snapshots.keep with no ledger rows are deleted; an open task's, a recently closed one's and an unknown one's stay.
func TestTheSnapshotSweepDeletesRefsOfClosedTasksWithNoRows(t *testing.T) {
	t.Parallel()
	r := newSnapRig(t)
	ctx := context.Background()
	repo := filepath.Join(r.code, "app")
	now := t0.Add(r.f.cfg.Snapshots.Keep + 2*time.Hour)
	for _, id := range []string{"T2", "T3"} {
		if err := r.f.db.OpenTask(id, "agent-05", "karmax", t0); err != nil {
			t.Fatal(err)
		}
		if err := r.f.db.SetTaskRepo(id, "app"); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.f.db.CloseTask("T1", t0.Add(time.Minute), "done", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := r.f.db.CloseTask("T3", now.Add(-time.Minute), "done", "", ""); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"T1/1", "T1/2", "T2/1", "T3/1", "T9/1"} {
		snapGit(t, repo, "update-ref", "refs/fleet/snap/"+ref, "HEAD")
	}
	r.f.dropSnapshots(ctx, now)
	refs := snapGit(t, repo, "for-each-ref", "--format=%(refname)", "refs/fleet/snap/")
	if want := "refs/fleet/snap/T2/1\nrefs/fleet/snap/T3/1\nrefs/fleet/snap/T9/1"; refs != want {
		t.Fatalf("refs left:\n%s\nwant:\n%s", refs, want)
	}
}
