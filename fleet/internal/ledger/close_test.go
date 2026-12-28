package ledger

import (
	"cmp"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func shopProject(t *testing.T, db *DB) {
	t.Helper()
	if err := db.PutProject(Project{ID: "shop", Repo: "shop", PlanPath: ".fleet/plan.yaml", Base: "main", Lead: "lead-shop", State: ProjectActive, Created: t0, Updated: t0}); err != nil {
		t.Fatal(err)
	}
}

func getShop(t *testing.T, db *DB) Project {
	t.Helper()
	p, err := db.Project("shop")
	if err != nil || p == nil {
		t.Fatal(p, err)
	}
	return *p
}

func TestAClosedProjectStaysListed(t *testing.T) {
	t.Parallel()
	db := open(t)
	shopProject(t, db)
	if ok, err := db.CloseProject("shop", t0.Add(time.Hour)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := db.CloseProject("shop", t0.Add(2*time.Hour)); ok {
		t.Fatal("closed twice")
	}
	ps, err := db.Projects(false)
	if err != nil || len(ps) != 1 || ps[0].State != ProjectClosed || !ps[0].ClosedAt.Equal(t0.Add(time.Hour)) || !ps[0].CloseAt.IsZero() {
		t.Fatalf("%+v %v", ps, err)
	}
}

func TestScheduleAndCancelClose(t *testing.T) {
	t.Parallel()
	db := open(t)
	shopProject(t, db)
	at := t0.Add(30 * time.Minute)
	if ok, err := db.ScheduleClose("shop", at); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := db.ScheduleClose("shop", t0.Add(time.Hour)); ok {
		t.Fatal("scheduled twice")
	}
	p := getShop(t, db)
	p.Lead = "lead-shop2"
	if err := db.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if p := getShop(t, db); !p.CloseAt.Equal(at) || p.Lead != "lead-shop2" {
		t.Fatalf("PutProject lost close_at: %+v", p)
	}
	if ok, err := db.CancelClose("shop"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := db.CancelClose("shop"); ok {
		t.Fatal("cancelled twice")
	}
	if p := getShop(t, db); !p.CloseAt.IsZero() {
		t.Fatalf("%+v", p)
	}
	db.CloseProject("shop", t0)
	if ok, _ := db.ScheduleClose("shop", at); ok {
		t.Fatal("scheduled a closed project")
	}
}

func TestReopenClearsBothStamps(t *testing.T) {
	t.Parallel()
	db := open(t)
	shopProject(t, db)
	db.ScheduleClose("shop", t0.Add(30*time.Minute))
	db.CloseProject("shop", t0.Add(30*time.Minute))
	if ok, err := db.ReopenProject("shop", t0.Add(2*time.Hour)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	p := getShop(t, db)
	if p.State != ProjectActive || !p.CloseAt.IsZero() || !p.ClosedAt.IsZero() || !p.Updated.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("%+v", p)
	}
	if ok, _ := db.ReopenProject("shop", t0.Add(3*time.Hour)); ok {
		t.Fatal("reopened twice")
	}
}

func TestOpenWorkCountsWhatAProjectStillHas(t *testing.T) {
	t.Parallel()
	db := open(t)
	shopProject(t, db)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.OpenTask("T1", "agent-01", "lead-shop", t0))
	must(db.SetTaskPlan("T1", "shop", "m1", "api"))
	must(db.OpenTask("T2", "agent-02", "lead-shop", t0))
	must(db.OpenTask("T3", "agent-03", "lead-shop", t0))
	must(db.CloseTask("T3", t0, "done", "", ""))
	must(db.OpenTask("T4", "agent-04", "operator", t0))
	mid, err := db.AddMerge(Merge{Project: "shop", Task: "T1", Repo: "shop", Branch: "b1", Base: "main"})
	must(err)
	mid2, err := db.AddMerge(Merge{Project: "shop", Task: "T3", Repo: "shop", Branch: "b3", Base: "main"})
	must(err)
	merged := MergeMerged
	must(db.UpdateMerge(mid2, MergeUpdate{State: &merged}, t0))
	aid, err := db.AddApproval(Approval{Agent: "lead-shop", Tool: "x", Reason: "r", State: Pending, Project: "shop", At: t0, Expires: t0.Add(time.Hour)})
	must(err)
	must(db.AddJob(Job{ID: "j1", Project: "shop", Agent: "agent-01", Kind: "cmd", Cmd: "true", State: JobRunning}))
	must(db.AddRelay(Relay{From: "lead-shop", To: "operator", Kind: KindQuestion, Text: "?", At: t0}))

	w, err := db.ProjectOpenWork("shop", []string{"lead-shop"})
	if err != nil || w != (OpenWork{Tasks: 2, Merges: 1, Approvals: 1, Jobs: 1, Questions: 1, QuestionAt: t0}) || w.None() {
		t.Fatalf("%+v %v", w, err)
	}
	if got := w.String(); got != "2 tasks, 1 merge, 1 approval, 1 job, 1 question open" {
		t.Fatal(got)
	}

	must(db.AddRelay(Relay{From: "operator", To: "lead-shop", Kind: KindAnswer, Text: "!", At: t0.Add(time.Minute)}))
	must(db.CloseTask("T1", t0, "done", "", ""))
	must(db.CloseTask("T2", t0, "done", "", ""))
	must(db.UpdateMerge(mid, MergeUpdate{State: &merged}, t0))
	done := JobDone
	must(db.UpdateJob("j1", JobUpdate{State: &done}))
	if ok, err := db.DecideApproval(aid, "approved", "operator", "", t0); !ok || err != nil {
		t.Fatal(ok, err)
	}
	w, err = db.ProjectOpenWork("shop", []string{"lead-shop"})
	if err != nil || !w.None() || w.String() != "" {
		t.Fatalf("%+v %q %v", w, w.String(), err)
	}
}

func TestLeadArchiveRows(t *testing.T) {
	t.Parallel()
	db := open(t)
	if a, err := db.LeadArchiveOf("shop"); a != nil || err != nil {
		t.Fatal(a, err)
	}
	id1, err := db.AddLeadArchive(LeadArchive{Project: "shop", Lead: "lead-shop", Session: "s1", Dir: "/code/shop", Kept: "/state/a1", Closed: t0})
	if err != nil {
		t.Fatal(err)
	}
	id2, err := db.AddLeadArchive(LeadArchive{Project: "shop", Lead: "lead-shop", Session: "s2", Dir: "/code/shop", Kept: "/state/a2", LastLine: "Done.", Closed: t0.Add(time.Hour)})
	if err != nil || id2 <= id1 {
		t.Fatal(id1, id2, err)
	}
	a, err := db.LeadArchiveOf("shop")
	if err != nil || a.ID != id2 || a.Session != "s2" || a.LastLine != "Done." || !a.Closed.Equal(t0.Add(time.Hour)) || !a.Ended.IsZero() {
		t.Fatalf("%+v %v", a, err)
	}
	if err := db.SetLeadArchiveEnded(id2, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.SetLeadArchiveReopened(id2, t0.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	a, _ = db.LeadArchiveOf("shop")
	if !a.Ended.Equal(t0.Add(2*time.Hour)) || !a.Reopened.Equal(t0.Add(3*time.Hour)) {
		t.Fatalf("%+v", a)
	}
	var n int
	db.sql.QueryRow(`SELECT count(*) FROM lead_archives WHERE id=? AND ended IS NULL AND reopened IS NULL`, id1).Scan(&n)
	if n != 1 {
		t.Fatal("the older row changed too")
	}
}

func TestAnOldLedgerGainsTheCloseColumns(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "fleet.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE projects (
  id TEXT PRIMARY KEY, repo TEXT NOT NULL, plan_path TEXT NOT NULL, base TEXT NOT NULL,
  lead TEXT, state TEXT NOT NULL, plan_commit TEXT, settings TEXT,
  created INTEGER NOT NULL, updated INTEGER NOT NULL);
INSERT INTO projects(id, repo, plan_path, base, state, created, updated) VALUES('shop','shop','.fleet/plan.yaml','main','active',1,1);`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p := getShop(t, db)
	if !p.CloseAt.IsZero() || !p.ClosedAt.IsZero() {
		t.Fatalf("%+v", p)
	}
}

// A lead's desk name and the name its token acts as differ (lead-shop-2, lead-shop): both count.
func TestOpenWorkCountsEveryNameTheLeadGoesBy(t *testing.T) {
	t.Parallel()
	db := open(t)
	shopProject(t, db)
	if err := db.OpenTask("T1", "agent-01", "lead-shop", t0); err != nil {
		t.Fatal(err)
	}
	if err := db.AddRelay(Relay{From: "lead-shop", To: "operator", Kind: KindQuestion, Text: "?", At: t0}); err != nil {
		t.Fatal(err)
	}
	w, err := db.ProjectOpenWork("shop", []string{"lead-shop-2", "lead-shop"})
	if err != nil || w.Tasks != 1 || w.Questions != 1 {
		t.Fatalf("%+v %v", w, err)
	}
	if w, _ := db.ProjectOpenWork("shop", nil); w.Tasks != 0 || w.Questions != 0 {
		t.Fatalf("no lead: %+v", w)
	}
}

// A question is answered by a later message to the lead on it, not by any message to the lead.
func TestAQuestionIsAnsweredOnlyOnItsThread(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		q, a     Relay
		answered bool
	}{
		"an fyi is no answer":       {Relay{Kind: KindQuestion}, Relay{Kind: KindFYI, From: "agent-07"}, false},
		"a word from whom it asked": {Relay{Kind: KindQuestion}, Relay{Kind: KindFYI}, true},
		"an answer answers":         {Relay{Kind: KindQuestion}, Relay{Kind: KindAnswer}, true},
		"another task's answer":     {Relay{Kind: KindQuestion, Task: "T1"}, Relay{Kind: KindAnswer, Task: "T2"}, false},
		"its task's answer":         {Relay{Kind: KindQuestion, Task: "T1"}, Relay{Kind: KindAnswer, Task: "T1"}, true},
		"another thread's message":  {Relay{Kind: KindQuestion, Thread: 1}, Relay{Kind: KindFYI, Thread: 9}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := open(t)
			shopProject(t, db)
			c.q.From, c.q.To, c.q.Text, c.q.At = "lead-shop", "operator", "?", t0
			c.a.From, c.a.To, c.a.Text, c.a.At = cmp.Or(c.a.From, "operator"), "lead-shop", "!", t0.Add(time.Minute)
			if err := db.AddRelay(c.q); err != nil {
				t.Fatal(err)
			}
			if err := db.AddRelay(c.a); err != nil {
				t.Fatal(err)
			}
			w, err := db.ProjectOpenWork("shop", []string{"lead-shop"})
			if err != nil || (w.Questions == 0) != c.answered {
				t.Fatalf("%+v %v", w, err)
			}
		})
	}
	db := open(t)
	shopProject(t, db)
	if err := db.AddRelay(Relay{From: "lead-shop", To: "operator", Kind: KindQuestion, Text: "?", At: t0}); err != nil {
		t.Fatal(err)
	}
	id, err := db.addRelay(Relay{From: "operator", To: "lead-shop", Kind: KindFYI, Text: "!", At: t0, ReplyTo: 1})
	if err != nil || id != 2 {
		t.Fatal(id, err)
	}
	if w, _ := db.ProjectOpenWork("shop", []string{"lead-shop"}); w.Questions != 0 {
		t.Fatalf("a reply to it: %+v", w)
	}
}

func TestTheQuestionsQueryUsesAnIndex(t *testing.T) {
	t.Parallel()
	db := open(t)
	for _, ix := range []string{"relays_sender", "relays_recipient"} {
		var n int
		if err := db.sql.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name=?`, ix).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s: %d %v", ix, n, err)
		}
	}
}

// A ledger from before the lead's session and the outcome opens with its projects as they were.
func TestAnOlderLedgersProjectsOpen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "fleet.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PutProject(Project{ID: "shop", Repo: "shop", PlanPath: "p", Base: "main", Lead: "lead-shop", State: ProjectActive, Created: t0, Updated: t0}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"lead_session", "outcome", "close_reason"} {
		if _, err := db.sql.Exec(`ALTER TABLE projects DROP COLUMN ` + c); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, err := db.Project("shop")
	if err != nil || p.Lead != "lead-shop" || p.LeadSession != "" || p.Outcome != "" {
		t.Fatalf("%+v %v", p, err)
	}
	if moved, err := db.SetLeadSession("shop", "s1"); err != nil || !moved {
		t.Fatal(moved, err)
	}
	if moved, err := db.SetLeadSession("shop", "s1"); err != nil || moved {
		t.Fatal(moved, err)
	}
	if err := db.PutProject(*p); err != nil {
		t.Fatal(err)
	}
	if p, _ = db.Project("shop"); p.LeadSession != "s1" {
		t.Fatal("PutProject lost the lead's session")
	}
}
