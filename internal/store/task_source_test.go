package store

import (
	"testing"
	"time"
)

func TestATasksSourceIsOfTheProgressItWasWrittenWith(t *testing.T) {
	s := newTestStore(t)
	const from, more = `[{"channel":"app"}]`, `[{"channel":"app"},{"channel":"slack"}]`
	task, err := s.CreateTask(Task{AgentID: "a", Title: "t", Goal: "g", Progress: "begun", Source: from})
	if err != nil {
		t.Fatal(err)
	}
	is := func(what, want string) {
		t.Helper()
		if got, _, err := s.GetTask(task.ID); err != nil || got.Source != want {
			t.Errorf("%s: %q, %v, want %q", what, got.Source, err, want)
		}
	}
	update := func(u TaskUpdate) {
		t.Helper()
		if err := s.UpdateTask(task.ID, u); err != nil {
			t.Fatal(err)
		}
	}
	is("as it was made", from)
	update(TaskUpdate{Status: TaskWorking, LastError: "x"})
	is("after an update without progress", from)
	update(TaskUpdate{Source: more})
	is("after an update of the source alone", more)
	bare, err := s.CreateTask(Task{AgentID: "a", Title: "t", Goal: "g"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateTask(bare.ID, TaskUpdate{Source: from}); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.GetTask(bare.ID); err != nil || got.Source != from || got.Progress != "" {
		t.Errorf("a task without progress: %+v, %v", got, err)
	}
	update(TaskUpdate{Source: from})
	update(TaskUpdate{Progress: "half way", Source: more})
	is("after a round", more)
	if err := s.CompleteTaskRound(task.ID, TaskUpdate{Status: TaskBlocked, Progress: "asked", Source: from, Reported: "r"}, nil); err != nil {
		t.Fatal(err)
	}
	is("after a round that is reported", from)
	if err := s.SetTaskProgress(task.ID, TaskProgress{Sent: 1, LastAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	is("after its counts", from)
	// An older version writes the one column and does not know the other.
	if _, err := s.exec(`UPDATE tasks SET progress = 'theirs' WHERE id = ?`, task.ID); err != nil {
		t.Fatal(err)
	}
	is("after an older version's round", "")
	if err := s.SetTaskProgress(task.ID, TaskProgress{Sent: 2}); err != nil {
		t.Fatal(err)
	}
	is("after its counts, once it is not known", "")
	update(TaskUpdate{Progress: "known again", Source: from})
	update(TaskUpdate{Progress: "by who says nothing"})
	is("after progress without a source", "")
}
