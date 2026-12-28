package store

import (
	"os"
	"testing"

	"go.uber.org/zap"
)

func TestReview22Source(t *testing.T) {
	if os.Getenv("R21DB") == "" {
		t.Skip()
	}
	s, err := New(os.Getenv("R21DB"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, _, err := s.GetTask("one")
	t.Logf("source of one: %q %v", got.Source, err)
	if os.Getenv("SET") != "" {
		if err := s.UpdateTask("one", TaskUpdate{Status: TaskOpen, Source: `[{"channel":"app"}]`}); err != nil {
			t.Fatal(err)
		}
		got, _, _ = s.GetTask("one")
		t.Logf("set: %q", got.Source)
	}
}
