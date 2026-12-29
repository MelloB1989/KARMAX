package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// reviewRound runs one round of task that ends with status, and calls during
// while the round is at work.
func reviewRound(t *testing.T, rt *KarmaxRuntime, task store.Task, status, report string, during func()) store.Task {
	t.Helper()
	dir := t.TempDir()
	gate, began := filepath.Join(dir, "go"), filepath.Join(dir, "began")
	script := "#!/bin/bash\nwhile IFS= read -r line; do\n  : > " + began + "\n  while [ ! -e " + gate + " ]; do /usr/bin/sleep 0.02; done\n" +
		"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"STATUS: " + status + "\\nREPORT: " + report + "\",\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\ndone\n"
	if err := os.WriteFile(rt.cfg.Harness.Binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rt.harness = rt.startHarness()
	defer rt.harness.Shutdown()
	over := make(chan struct{})
	go func() { defer close(over); rt.runTaskRound(t.Context(), task) }()
	waitUntil(t, "the round", func() bool { _, err := os.Stat(began); return err == nil })
	if during != nil {
		during()
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-over:
	case <-time.After(20 * time.Second):
		t.Fatal("the round never ended")
	}
	got, _, err := rt.store.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func reviewTask(t *testing.T) (*KarmaxRuntime, store.Task, *[]string) {
	t.Helper()
	rt := sessionRuntime(t)
	said := &[]string{}
	rt.taskHooks.send = func(_, target, text string) error { *said = append(*said, target+": "+text); return nil }
	task, _, err := rt.store.TakeOverRequest(store.Task{RequestID: "req-asha", Title: "figures", Goal: "find the figures",
		AgentID: "a", ChannelID: "wa-1", Target: "asha"}, "out of time")
	if err != nil {
		t.Fatal(err)
	}
	return rt, task, said
}

func reviewResult(id string) bus.Event {
	return bus.Event{ID: "delegation-done-" + id, Kind: bus.EventDelegationDone, AgentID: "a", Payload: map[string]any{
		"origin_request": "req-asha", "job_id": id, "status": "completed", "output": "result-" + id}}
}

func reviewUpdate(t *testing.T, rt *KarmaxRuntime, id, status, note string) {
	t.Helper()
	res, err := (&taskUpdateTool{ref: &harnessRef{rt: rt}}).Execute(t.Context(), map[string]any{"task_id": id, "status": status, "note": note})
	if err != nil || res.Error != "" {
		t.Fatal(err, res.Error)
	}
}

// An answer that comes while a round runs that something else woke is read
// before the same question is put again.
func TestReviewAnAnswerDuringARoundIsNotAskedForAgain(t *testing.T) {
	rt, task, said := reviewTask(t)
	blocked := reviewRound(t, rt, task, "blocked", "which year?", nil)
	rt.delegationToTask(reviewResult("j1"))
	woken, _, _ := rt.store.GetTask(blocked.ID)
	got := reviewRound(t, rt, woken, "blocked", "which year?", func() { reviewUpdate(t, rt, task.ID, "working", "last year") })
	t.Logf("status=%s next=%v said=%q", got.Status, got.NextActionAt, *said)
	if len(*said) != 1 || got.Status != store.TaskWorking {
		t.Errorf("asked %d times, task %s, though the answer is in its progress: %v", len(*said), got.Status, strings.Contains(got.Progress, "last year"))
	}
}

// A task whose every round fails while a result comes ends at the round limit.
func TestReviewAFailingTaskStillEnds(t *testing.T) {
	rt, task, said := reviewTask(t)
	for range maxTaskRounds - 1 {
		if err := rt.store.UpdateTask(task.ID, store.TaskUpdate{BumpAttempt: true}); err != nil {
			t.Fatal(err)
		}
	}
	task, _, _ = rt.store.GetTask(task.ID)
	got := reviewRound(t, rt, task, "failed", "no luck", func() { rt.delegationToTask(reviewResult("j1")) })
	if got.Status != store.TaskWorking || got.Attempts != maxTaskRounds || len(*said) != 0 {
		t.Fatalf("after the last round: %s, %d rounds, said %q", got.Status, got.Attempts, *said)
	}
	rt.runTaskRound(t.Context(), got)
	got, _, _ = rt.store.GetTask(task.ID)
	if got.Status != store.TaskFailed || len(*said) != 1 {
		t.Errorf("at the limit: %s, said %q", got.Status, *said)
	}
}

// Results, answers, readers and a round's end at once neither block nor lose a result.
func TestReviewWritersAtOnceDoNotBlock(t *testing.T) {
	rt, task, _ := reviewTask(t)
	ids := []string{"r0", "r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8", "r9"}
	var wg sync.WaitGroup
	got := reviewRound(t, rt, task, "blocked", "which year?", func() {
		for _, id := range ids {
			wg.Go(func() { time.Sleep(20 * time.Millisecond); rt.delegationToTask(reviewResult(id)) })
			wg.Go(func() { _, _ = rt.store.DueTasks(time.Now(), 5); _, _ = rt.store.ListTasks("", 50) })
		}
	})
	wg.Wait()
	got, _, _ = rt.store.GetTask(got.ID)
	for _, id := range ids {
		if !strings.Contains(got.Progress, "result-"+id) {
			t.Errorf("%s is lost", id)
		}
	}
	if got.Status != store.TaskWorking {
		t.Errorf("status %s with results unread", got.Status)
	}
}

// What a task called off during its round comes to (the older question).
func TestReviewATaskCalledOffDuringItsRound(t *testing.T) {
	for _, status := range []string{"done", "working"} {
		t.Run(status, func(t *testing.T) {
			rt, task, said := reviewTask(t)
			got := reviewRound(t, rt, task, status, "here it is", func() { reviewUpdate(t, rt, task.ID, "failed", "never mind") })
			t.Logf("called off, then the round said %s: status=%s said=%q", status, got.Status, *said)
			if got.Status != store.TaskFailed {
				t.Errorf("a task called off is %s again", got.Status)
			}
		})
	}
}
