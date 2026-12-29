package ledger

import (
	"path/filepath"
	"testing"
	"time"
)

func TestWhetherDockerGotAJobsCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var level int // 2 is FULL: a commit is on the disk before it returns
	if err := db.sql.QueryRow(`PRAGMA synchronous`).Scan(&level); err != nil || level < 2 {
		t.Fatalf("synchronous is %d, %v", level, err)
	}
	now, no, yes, st, host := time.Unix(1_800_000_000, 0), false, true, JobStarting, "build-1"
	if err := db.AddJob(Job{ID: "j-1", Agent: "agent-03", Kind: JobBuild, Cmd: "make", Queued: now}); err != nil {
		t.Fatal(err)
	}
	want := func(what string, w *bool) {
		t.Helper()
		j, err := db.GetJob("j-1")
		if err != nil || (j.Handed == nil) != (w == nil) || w != nil && *j.Handed != *w {
			t.Errorf("%s: %v, %v", what, j.Handed, err)
		}
	}
	want("queued", nil)
	place := func() {
		t.Helper()
		if err := db.UpdateJob("j-1", JobUpdate{State: &st, Host: &host, Started: &now, Handed: &no, If: []string{JobQueued}}); err != nil {
			t.Fatal(err)
		}
	}
	place()
	want("placed", &no)
	if err := db.UpdateJob("j-1", JobUpdate{Handed: &yes, If: []string{JobStarting}}); err != nil {
		t.Fatal(err)
	}
	want("given to docker", &yes)
	// Back in the queue it is not known again: an older fleetd that places it writes nothing.
	if ok, err := db.KeepPrivate("j-1", host); !ok || err != nil {
		t.Fatal(ok, err)
	}
	want("kept private", nil)
	place()
	if ok, err := db.RerunJob("j-1", host, now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	want("queued again", nil)
	place()
	// An older fleetd queues it again and places it, and knows nothing of the mark.
	if _, err := db.sql.Exec(`UPDATE jobs SET started=started+60 WHERE id='j-1'`); err != nil {
		t.Fatal(err)
	}
	want("placed again by an older fleetd", nil)
}

// Nobody sees a job without its directory: both rows come at once, or none.
func TestAJobComesWithItsDirectoryOrNotAtAll(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.sql.Exec(`CREATE TRIGGER full BEFORE INSERT ON job_specs BEGIN SELECT RAISE(ABORT, 'full'); END`); err != nil {
		t.Fatal(err)
	}
	j := Job{ID: "j-1", Agent: "agent-03", Kind: JobBuild, Cmd: "make", Dir: "/work/wt/shop", Queued: time.Unix(1_800_000_000, 0)}
	if err := db.AddJob(j); err == nil {
		t.Fatal("no error")
	}
	if l, err := db.Jobs(JobQuery{}); err != nil || len(l) != 0 {
		t.Errorf("a job without its directory is in the queue: %+v, %v", l, err)
	}
	if _, err := db.sql.Exec(`DROP TRIGGER full`); err != nil {
		t.Fatal(err)
	}
	if err := db.AddJob(j); err != nil {
		t.Fatal(err)
	}
	if got, err := db.GetJob("j-1"); err != nil || got.Dir != j.Dir {
		t.Errorf("%+v, %v", got, err)
	}
}
