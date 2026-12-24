package store

import (
	"testing"
	"time"
)

// Holds on lanes go by the database's time; its unit and zone must be ours.
func TestTheDatabasesClockIsTheTime(t *testing.T) {
	s := newTestStore(t)
	got, err := s.Clock()
	if err != nil {
		t.Fatal(err)
	}
	if off := time.Since(got).Abs(); off > 5*time.Second {
		t.Fatalf("the database says %v, %v off", got, off)
	}
}
