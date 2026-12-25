package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/clock"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func started(t *testing.T, s *Scheduler) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestFinishedOneShotsAreFoundAndKept(t *testing.T) {
	s := testScheduler(t)
	for _, j := range []ScheduledJob{
		{ID: "done", Name: "check build", Cron: "30 14 5 11 *", AgentID: "main", Enabled: true, RunCount: 1},
		{ID: "leap", Name: "leap", Cron: "0 9 29 FEB ?", AgentID: "main", Enabled: true, RunCount: 1},
		{ID: "pending", Name: "not yet", Cron: "30 14 5 11 *", AgentID: "main", Enabled: true},
		{ID: "said", Name: "birthday", Cron: "30 14 5 11 *", AgentID: "main", Enabled: true, RunCount: 3, Mark: MarkYearly},
		{ID: "daily", Name: "daily", Cron: "0 9 * * *", AgentID: "main", Enabled: true, RunCount: 9},
		{ID: "monthly", Name: "monthly", Cron: "0 9 1 * *", AgentID: "main", Enabled: true, RunCount: 9},
		{ID: "every", Name: "every", Cron: "@every 1h", AgentID: "main", Enabled: true, RunCount: 9},
		// Declared in a file, so its author wrote that date on purpose.
		{ID: "recipe:birthday", Name: "recipe:birthday", Cron: "0 9 5 11 *", Enabled: true, RunCount: 1},
	} {
		if err := s.AddJob(j); err != nil {
			t.Fatal(err)
		}
	}
	started(t, s)
	got := s.FinishedOneShots()
	if len(got) != 2 || got[0].ID != "done" || got[1].ID != "leap" || got[0].NextRun == nil {
		t.Fatalf("finished one-shots = %+v", got)
	}
	if n := len(s.ListJobs()); n != 8 {
		t.Errorf("%d jobs left, want all 8 untouched", n)
	}
	// Told once, and still there; what the operator says holds after a restart.
	if err := s.Asked(s.Unasked()); err != nil {
		t.Fatal(err)
	}
	if err := s.Retire("done"); err != nil {
		t.Fatal(err)
	}
	if err := s.KeepYearly("leap"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"daily", "recipe:birthday", "none"} {
		if s.Retire(id) == nil || s.KeepYearly(id) == nil {
			t.Errorf("%s was settled as a one-date job", id)
		}
	}
	again := New(s.store, nil, zap.NewNop())
	started(t, again)
	if un, n := again.FinishedOneShots(), len(again.ListJobs()); len(un) != 0 || n != 7 {
		t.Errorf("after a restart: %+v, %d jobs", un, n)
	}
	row, err := s.store.GetJob("done")
	if err != nil || row.Enabled || row.Mark != MarkFinished {
		t.Fatalf("the retired row is %+v (%v)", row, err)
	}
	if err := again.KeepYearly("done"); err != nil {
		t.Fatal(err)
	}
	if n := len(again.ListJobs()); n != 8 {
		t.Errorf("a retired job said to be yearly did not come back: %d jobs", n)
	}
}

// delayed is a job as "in 20 minutes" used to be stored, after it ran.
type delayed struct {
	ran      time.Time
	job      ScheduledJob
	born     time.Time
	said     time.Time
	calls    []map[string]any
	cronCall bool
}

func aDelayed(ran time.Time) *delayed {
	last := ran.Add(80 * time.Millisecond)
	set := ran.Add(-20*time.Minute + 25*time.Second)
	return &delayed{ran: ran, born: set, said: set.Add(40 * time.Second),
		job: ScheduledJob{ID: "j", Name: "Check build", AgentID: "main", Enabled: true, RunCount: 1, LastRun: &last,
			Cron: fmt.Sprintf("0 %d %d %d %d *", ran.Minute(), ran.Hour(), ran.Day(), int(ran.Month())), Payload: map[string]any{"task": "look", "memory_source": "x"}},
		calls: []map[string]any{{"name": "scheduler.add", "input": map[string]any{"name": "check-build", "delay_minutes": 20, "payload": `{"task":"look"}`}}}}
}

func (d *delayed) startIn(t *testing.T) *store.StoredJob {
	t.Helper()
	s := testScheduler(t)
	if err := s.AddJob(d.job); err != nil {
		t.Fatal(err)
	}
	calls, _ := json.Marshal(append([]map[string]any{{"name": "file.write", "input": map[string]any{"name": 7}}}, d.calls...))
	if err := s.store.AppendChatMessage(store.StoredChatMessage{ID: "m", AgentID: "main", Role: "assistant", ToolCalls: string(calls)}); err != nil {
		t.Fatal(err)
	}
	const as = "2006-01-02 15:04:05"
	for q, at := range map[string]time.Time{`UPDATE scheduled_jobs SET created_at = ?`: d.born, `UPDATE chat_history SET created_at = ?`: d.said} {
		if _, err := s.store.DB().Exec(q, at.UTC().Format(as)); err != nil {
			t.Fatal(err)
		}
	}
	again := New(s.store, nil, zap.NewNop())
	again.zone = d.ran.Location()
	started(t, again)
	row, err := s.store.GetJob("j")
	if err != nil {
		t.Fatalf("the row is gone: %v", err)
	}
	return row
}

func TestOnlyASurelyFinishedOneShotIsRetired(t *testing.T) {
	for _, zone := range []string{"UTC", "Asia/Kolkata", "America/Los_Angeles"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		for _, ran := range []time.Time{time.Date(2026, 3, 3, 9, 0, 0, 0, loc), time.Date(2024, 2, 29, 0, 10, 0, 0, loc)} {
			if row := aDelayed(ran).startIn(t); row.Enabled || row.Mark != MarkFinished {
				t.Errorf("%s: a finished delay goes on: %+v", ran, row)
			}
		}
	}
	input := func(d *delayed) map[string]any { return d.calls[0]["input"].(map[string]any) }
	for name, change := range map[string]func(*delayed){
		"no record of the call": func(d *delayed) { d.calls = nil },
		"set by a cron":         func(d *delayed) { delete(input(d), "delay_minutes"); input(d)["cron"] = "0 9 3 3 *" },
		"also set by a cron": func(d *delayed) {
			d.calls = append(d.calls, map[string]any{"name": "scheduler_add", "input": map[string]any{"name": "Check build", "cron": "0 9 3 3 *"}})
		},
		"restated since":                  func(d *delayed) { d.born = d.born.Add(10 * time.Minute); d.said = d.said.Add(10 * time.Minute) },
		"restated after its run":          func(d *delayed) { d.job.LastRun = nil },
		"another delay":                   func(d *delayed) { input(d)["delay_minutes"] = 45 },
		"another job":                     func(d *delayed) { input(d)["name"] = "check mail" },
		"another text":                    func(d *delayed) { input(d)["payload"] = `{"task":"wish them well"}` },
		"another agent's":                 func(d *delayed) { d.job.AgentID = "other" },
		"the call failed":                 func(d *delayed) { d.calls[0]["error"] = "no" },
		"it ran twice":                    func(d *delayed) { d.job.RunCount = 2 },
		"it was run by hand another time": func(d *delayed) { at := d.ran.Add(3 * time.Hour); d.job.LastRun = &at },
		"its date is another":             func(d *delayed) { d.job.Cron = "0 30 9 3 3 *" },
		"it did not run":                  func(d *delayed) { d.job.RunCount, d.job.LastRun = 0, nil },
		"said to be yearly":               func(d *delayed) { d.job.Mark = MarkYearly },
	} {
		d := aDelayed(time.Date(2026, 3, 3, 9, 0, 0, 0, time.Local))
		change(d)
		if row := d.startIn(t); !row.Enabled || row.Mark == MarkFinished {
			t.Errorf("%s: retired", name)
		}
	}
}

// A one-time job over restarts: missed while the daemon was down it goes off at
// the start, and a stop between going off and saying so does not repeat it.
func TestAOneShotGoesOffOnceOverRestarts(t *testing.T) {
	s := testScheduler(t)
	b := bus.NewLog(s.store, store.DefaultWorkspace, zap.NewNop())
	fired := func() int {
		t.Helper()
		evs, err := s.store.LogEventsAfter(store.DefaultWorkspace, 0, []string{string(bus.EventScheduledJob)}, 10)
		if err != nil {
			t.Fatal(err)
		}
		return len(evs)
	}
	start := func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		clock.New(s.store, b, "", zap.NewNop()).Start(ctx)
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if due, err := s.store.DueTimers("", time.Now(), 10); err == nil && len(due) == 0 {
				return
			}
		}
		t.Fatal("the job is still due")
	}
	job := OneShot("main", "dentist", map[string]any{"task": "go"}, time.Now().Add(-26*time.Hour))
	if err := clock.New(s.store, b, "", zap.NewNop()).Arm(job); err != nil {
		t.Fatal(err)
	}
	start()
	if n := fired(); n != 1 {
		t.Fatalf("went off %d times after it was missed", n)
	}
	if _, err := s.store.DB().Exec(`UPDATE timers SET fired_at = NULL`); err != nil { // stopped before it said so
		t.Fatal(err)
	}
	start()
	start()
	if n := fired(); n != 1 {
		t.Errorf("went off %d times over restarts", n)
	}
	// Moved to later while it goes off: the later time still holds.
	later := OneShot("main", "dentist", nil, time.Now().Add(time.Hour))
	if err := s.store.SetTimer(later); err != nil {
		t.Fatal(err)
	}
	if marked, err := s.store.MarkTimerFired(later.ID, time.Now()); err != nil || marked {
		t.Errorf("a job moved to later was lost (%v)", err)
	}
}
