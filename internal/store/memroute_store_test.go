package store

import (
	"path/filepath"
	"testing"

	"go.uber.org/zap"
)

func TestMemoryRoutesAreKeptOnce(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r := MemoryRouteRow{ID: "r1", At: 5, Mode: "shadow", Handle: "h1", Audience: "operators", Layer: "unsure", Was: "operators", Source: "{}", Decision: "{}"}
	for range 2 {
		if err := s.AddMemoryRoute(r); err != nil {
			t.Fatal(err)
		}
	}
	for name, find := range map[string]func() ([]MemoryRouteRow, error){
		"since":  func() ([]MemoryRouteRow, error) { return s.MemoryRoutesSince(5) },
		"id":     func() ([]MemoryRouteRow, error) { return s.MemoryRoutesOf("r1") },
		"handle": func() ([]MemoryRouteRow, error) { return s.MemoryRoutesOf("h1") },
	} {
		if got, err := find(); err != nil || len(got) != 1 || got[0] != r {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}
