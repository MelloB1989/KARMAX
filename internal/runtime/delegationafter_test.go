package runtime

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

func askedTask(t *testing.T, rt *KarmaxRuntime) store.Task {
	t.Helper()
	task, _, err := rt.store.TakeOverRequest(store.Task{RequestID: "req-asha", Title: "figures", Goal: "find the figures",
		AgentID: "a", ChannelID: "wa-1", Target: "asha"}, "out of time")
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// A result that comes after its task was over stays on the task, and the
// operator hears of it once.
func TestAResultAfterItsTaskIsKeptAndToldToTheOperator(t *testing.T) {
	for _, status := range []string{store.TaskDone, store.TaskFailed, store.TaskCancelled} {
		t.Run(status, func(t *testing.T) {
			rt := sessionRuntime(t)
			task := askedTask(t, rt)
			if err := rt.store.UpdateTask(task.ID, store.TaskUpdate{Status: status}); err != nil {
				t.Fatal(err)
			}
			evt := bus.Event{ID: "delegation-done-j", Kind: bus.EventDelegationDone, AgentID: "a", Payload: map[string]any{
				"origin_request": "req-asha", "job_id": "j", "status": "completed", "output": "the-figures"}}
			for range 2 {
				if !rt.delegationToTask(evt) {
					t.Fatal("the result went to a new turn")
				}
			}
			got, _, _ := rt.store.GetTask(task.ID)
			if got.Status != status || got.NextActionAt != nil || !strings.Contains(got.Progress, "the-figures") {
				t.Errorf("task = %s, next %v, progress %q", got.Status, got.NextActionAt, got.Progress)
			}
			var n int
			if err := rt.store.DB().QueryRow(`SELECT COUNT(*) FROM deliveries WHERE delivery_key = ? AND status = 'sent' AND content LIKE '%the-figures%'`,
				"after-task:"+evt.ID).Scan(&n); err != nil || n != 1 {
				t.Errorf("told the operator %d times (%v), want 1", n, err)
			}
		})
	}
}

// The same question is not put twice, unless it was answered in between.
func TestABlockedTaskAsksAgainOnlyAfterAnAnswer(t *testing.T) {
	rt := sessionRuntime(t)
	task := askedTask(t, rt)
	ask := func() int {
		t.Helper()
		cur, _, _ := rt.store.GetTask(task.ID)
		u, owed := rt.roundOwes(cur, cur.Reported, store.TaskUpdate{Status: store.TaskBlocked}, store.TaskBlocked, "which year?", nil, nil)
		if err := rt.store.UpdateTask(task.ID, u); err != nil {
			t.Fatal(err)
		}
		return len(owed)
	}
	if first, second := ask(), ask(); first != 1 || second != 0 {
		t.Fatalf("asked %d times, then %d, want 1 and 0", first, second)
	}
	res, err := (&taskUpdateTool{ref: &harnessRef{rt: rt}}).Execute(t.Context(), map[string]any{
		"task_id": task.ID, "status": store.TaskWorking, "note": "last year"})
	if err != nil || res.Error != "" {
		t.Fatal(err, res.Error)
	}
	if again, more := ask(), ask(); again != 1 || more != 0 {
		t.Errorf("after an answer asked %d times, then %d, want 1 and 0", again, more)
	}
}
