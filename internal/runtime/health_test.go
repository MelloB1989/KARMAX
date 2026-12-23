package runtime

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/recipes"
	"github.com/MelloB1989/karmax/internal/scheduler"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func TestTheHealthReportIncludesRecipesAndBrokenFiles(t *testing.T) {
	rt := loopRuntime(t)
	rt.recipeLoops = map[string]*recipes.Recipe{
		"digest": {Name: "digest", On: recipes.Trigger{Schedule: "@every 1h"}},
		"watch":  {Name: "watch", On: recipes.Trigger{Event: "comms.message"}},
	}
	if err := rt.store.StartLoopRun(store.LoopRun{ID: "r", Loop: "recipe:digest", Attempt: 1, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := rt.store.FinishLoopRun("r", "recipe:digest", "failed", "http: 502", 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recipes.Dir(), "torn.yaml"), []byte("name: torn\nsteps: ["), 0o644); err != nil {
		t.Fatal(err)
	}

	rt.startedAt = time.Now()
	report, err := rt.LoopHealthReport()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]LoopHealth{}
	for _, h := range report {
		got[h.Name] = h
	}
	if h := got["recipe:digest"]; h.ConsecFails != 1 || h.LastError != "http: 502" || h.Schedule != "@every 1h" {
		t.Errorf("digest = %+v", h)
	}
	if h, ok := got["recipe:watch"]; !ok || h.Dark || h.ConsecFails != 0 {
		t.Errorf("watch = %+v, listed %v", h, ok)
	}
	if h := got["recipe:torn"]; !h.Broken || h.LastError == "" {
		t.Errorf("torn = %+v", h)
	}
}

func TestTheSystemReportCountsTheLastDay(t *testing.T) {
	rt := loopRuntime(t)
	rt.scheduler = scheduler.New(rt.store, nil, zap.NewNop())
	if err := rt.scheduler.AddJob(scheduler.ScheduledJob{ID: "old", Name: "check build", Cron: "30 14 5 11 *",
		AgentID: "main", Enabled: true, RunCount: 1}); err != nil {
		t.Fatal(err)
	}
	if err := rt.store.RecordDeadLetter(store.DeadLetter{Subscriber: "loops", EventID: "e", Kind: "k", Attempts: 3, LastError: "boom"}); err != nil {
		t.Fatal(err)
	}
	h, err := rt.SystemHealthReport()
	if err != nil {
		t.Fatal(err)
	}
	if len(h.DeadLetters) != 1 || len(h.FailedRuns) != 0 || len(h.FailedTurns) != 0 {
		t.Errorf("report = %+v", h)
	}
	if len(h.FinishedOneShots) != 1 || h.FinishedOneShots[0].ID != "old" {
		t.Errorf("one-shots = %+v", h.FinishedOneShots)
	}
	if h.LogErrorsSince.IsZero() || h.Since.IsZero() {
		t.Errorf("windows = %v %v", h.Since, h.LogErrorsSince)
	}
}
