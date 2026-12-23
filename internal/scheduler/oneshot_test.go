package scheduler

import (
	"context"
	"testing"
)

func TestFinishedOneShotsAreFoundAndKept(t *testing.T) {
	s := testScheduler(t)
	for _, j := range []ScheduledJob{
		{ID: "done", Name: "check build", Cron: "30 14 5 11 *", AgentID: "main", Enabled: true, RunCount: 1},
		{ID: "pending", Name: "not yet", Cron: "30 14 5 11 *", AgentID: "main", Enabled: true},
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	got := s.FinishedOneShots()
	if len(got) != 1 || got[0].ID != "done" || got[0].NextRun == nil {
		t.Fatalf("finished one-shots = %+v", got)
	}
	if n := len(s.ListJobs()); n != 6 {
		t.Errorf("%d jobs left, want all 6 untouched", n)
	}
}
