package store

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

// Writers that each add to a task's progress at once lose nothing.
func TestReviseTaskLosesNoAddition(t *testing.T) {
	s := newTestStore(t)
	task, err := s.CreateTask(Task{Goal: "g"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if err := s.ReviseTask(task.ID, func(cur Task) (TaskUpdate, []Delivery) {
				return TaskUpdate{Progress: cur.Progress + fmt.Sprintf("<%d>", i)}, nil
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got, _, _ := s.GetTask(task.ID)
	for i := range 20 {
		if !strings.Contains(got.Progress, fmt.Sprintf("<%d>", i)) {
			t.Errorf("addition %d is lost: %q", i, got.Progress)
		}
	}
	if err := s.ReviseTask("none", func(Task) (TaskUpdate, []Delivery) { return TaskUpdate{}, nil }); err == nil {
		t.Error("a task that is not there was revised")
	}
}
