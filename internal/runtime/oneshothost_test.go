package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/scheduler"
	"go.uber.org/zap"
)

func TestTheOperatorIsAskedOnceOfJobsThatMayBeOneTime(t *testing.T) {
	rt := loopRuntime(t)
	rt.scheduler = scheduler.New(rt.store, nil, zap.NewNop())
	for id, name := range map[string]string{"id-1": "birthday of Ram", "id-2": "dentist"} {
		if err := rt.scheduler.AddJob(scheduler.ScheduledJob{ID: id, Name: name, Cron: "0 9 29 2 *", AgentID: "main", Enabled: true, RunCount: 1,
			Payload: map[string]any{"task": "about " + name}}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := rt.scheduler.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var told []string
	if err := rt.askOneShots(func(string, string) error { return errors.New("down") }); err == nil {
		t.Fatal("a notice that did not go counts as told")
	}
	tell := func(title, text string) error { told = append(told, title+"\n"+text); return nil }
	for range 2 {
		if err := rt.askOneShots(tell); err != nil {
			t.Fatal(err)
		}
	}
	if len(told) != 1 {
		t.Fatalf("told %d times", len(told))
	}
	for _, want := range []string{"id-1", "id-2", "about dentist", "karmax scheduler yearly <id>", "karmax scheduler retire <id>", "29 Feb"} {
		if !strings.Contains(told[0], want) {
			t.Errorf("%q is not in:\n%s", want, told[0])
		}
	}
	if n := len(rt.scheduler.ListJobs()); n != 2 {
		t.Errorf("%d jobs go on, want both", n)
	}
}
