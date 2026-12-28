package ledger

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAJobKeepsItsWorktreeAndArtifactGlobs(t *testing.T) {
	t.Parallel()
	db := open(t)
	if err := db.AddJob(Job{ID: "j1", Agent: "agent-01", Kind: JobBuild, Cmd: "make", Queued: t0,
		Dir: "/work/wt/shop", Artifacts: []string{"out/**", "report.html"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.AddJob(Job{ID: "j2", Agent: "agent-01", Kind: JobBuild, Cmd: "make", Queued: t0}); err != nil {
		t.Fatal(err)
	}
	j, err := db.GetJob("j1")
	if err != nil || j.Dir != "/work/wt/shop" || len(j.Artifacts) != 2 || j.Artifacts[1] != "report.html" {
		t.Fatalf("job: %+v %v", j, err)
	}
	js, err := db.Jobs(JobQuery{Agent: "agent-01"})
	if err != nil || len(js) != 2 || js[1].Dir != "" || js[1].Artifacts != nil {
		t.Fatalf("jobs: %+v %v", js, err)
	}
}

func TestATasksProjectIsReadFromTheLedger(t *testing.T) {
	t.Parallel()
	db := open(t)
	if err := db.OpenTask("t1", "agent-01", "operator", t0); err != nil {
		t.Fatal(err)
	}
	if p, ok := db.TaskProject("t1"); ok || p != "" {
		t.Fatalf("before: %q %v", p, ok)
	}
	if err := db.SetTaskPlan("t1", "shop", "m1", "api"); err != nil {
		t.Fatal(err)
	}
	if p, ok := db.TaskProject("t1"); !ok || p != "shop" {
		t.Fatalf("after: %q %v", p, ok)
	}
	if p, ok := db.TaskProject("nope"); ok || p != "" {
		t.Fatalf("unknown task: %q %v", p, ok)
	}
}

func TestOldArtifactsAreDroppedAndAJobsAreListed(t *testing.T) {
	t.Parallel()
	db := open(t)
	for i, a := range []Artifact{
		{Task: "t1", Job: "j1", Name: "old.log", Path: "/a/old.log", At: t0},
		{Task: "t1", Job: "j1", Name: "new.log", Path: "/a/new.log", At: t0.Add(48 * time.Hour)},
		{Task: "t1", Name: "shot.png", Path: "/a/shot.png", At: t0.Add(48 * time.Hour)},
	} {
		if _, err := db.AddArtifact(a); err != nil {
			t.Fatal(i, err)
		}
	}
	if as, err := db.JobArtifacts("j1"); err != nil || len(as) != 2 || as[0].Name != "new.log" {
		t.Fatalf("job artifacts: %+v %v", as, err)
	}
	old, err := db.DropArtifactsBefore(t0.Add(time.Hour))
	if err != nil || len(old) != 1 || old[0].Path != "/a/old.log" {
		t.Fatalf("dropped: %+v %v", old, err)
	}
	if as, _ := db.Artifacts("", "t1"); len(as) != 2 {
		t.Fatalf("left: %+v", as)
	}
}

func TestAJobMovesOnlyFromTheStateItWasIn(t *testing.T) {
	t.Parallel()
	db := open(t)
	if err := db.AddJob(Job{ID: "j1", Agent: "agent-01", Kind: JobBuild, Cmd: "make", State: JobQueued, Queued: t0}); err != nil {
		t.Fatal(err)
	}
	cancelled, starting := JobCancelled, JobStarting
	if err := db.UpdateJob("j1", JobUpdate{State: &cancelled, If: []string{JobQueued}}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateJob("j1", JobUpdate{State: &starting, If: []string{JobQueued}}); err != ErrJobMoved {
		t.Fatalf("placing a cancelled job: %v", err)
	}
	if j, _ := db.GetJob("j1"); j.State != JobCancelled {
		t.Errorf("state %s", j.State)
	}
	if err := db.UpdateJob("nope", JobUpdate{State: &starting, If: []string{JobQueued}}); err != ErrNoJob {
		t.Errorf("unknown job: %v", err)
	}
}

func TestNewestJobsComeFirstWithinTheLimit(t *testing.T) {
	t.Parallel()
	db := open(t)
	for i, id := range []string{"j1", "j2", "j3"} {
		if err := db.AddJob(Job{ID: id, Agent: "agent-01", Kind: JobBuild, Cmd: "make", State: JobDone, Queued: t0.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	js, err := db.Jobs(JobQuery{Newest: true, Limit: 2})
	if err != nil || len(js) != 2 || js[0].ID != "j3" || js[1].ID != "j2" {
		t.Fatalf("jobs: %+v %v", js, err)
	}
}

// A ledger of either older fleetd opens: one before both looks at a job's commit, and one with only the agent's.
func TestAnOlderLedgerOpensAndKeepsBothLooksAtAJobsCommitApart(t *testing.T) {
	t.Parallel()
	for name, drop := range map[string][]string{
		"before both":   {"jobs commit_sha", "jobs clean", "jobs held", "jobs held_count", "jobs public", "jobs reruns", "job_specs commit_sha"},
		"the agent's":   {"jobs commit_sha", "jobs clean", "jobs held", "jobs held_count", "jobs public", "jobs reruns"},
		"fleetd's only": {"job_specs commit_sha"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "fleet.db")
			db, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"j1", "j2"} {
				if err := db.AddJob(Job{ID: id, Agent: "agent-01", Kind: JobTest, Cmd: "make", Queued: t0, Dir: "/work/wt/shop"}); err != nil {
					t.Fatal(err)
				}
			}
			if name == "the agent's" {
				if err := db.SetJobCommit("j1", "aaa"); err != nil {
					t.Fatal(err)
				}
			}
			for _, c := range drop {
				table, col, _ := strings.Cut(c, " ")
				if _, err := db.sql.Exec(`ALTER TABLE ` + table + ` DROP COLUMN ` + col); err != nil {
					t.Fatal(err)
				}
			}
			db.Close()
			if db, err = Open(path); err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if j, err := db.GetJob("j1"); err != nil || j.Commit != "" || j.Clean != nil || j.Public || (j.CleanCommit == "aaa") != (name == "the agent's") {
				t.Fatalf("opened: %+v, %v", j, err)
			}
			commit, clean := "bbb", false
			if err := db.UpdateJob("j1", JobUpdate{Commit: &commit, Clean: &clean, Held: []string{".npmrc"}}); err != nil {
				t.Fatal(err)
			}
			if err := db.SetJobCommit("j2", "ccc"); err != nil {
				t.Fatal(err)
			}
			js, err := db.Jobs(JobQuery{Agent: "agent-01"})
			if err != nil || len(js) != 2 {
				t.Fatalf("%+v, %v", js, err)
			}
			for _, j := range js {
				if j.ID == "j1" && (j.Commit != "bbb" || j.Clean == nil || *j.Clean || len(j.Held) != 1) || j.ID == "j2" && (j.Commit != "" || j.CleanCommit != "ccc") {
					t.Errorf("%+v", j)
				}
			}
		})
	}
}
