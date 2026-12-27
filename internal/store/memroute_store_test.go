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
		"id":     func() ([]MemoryRouteRow, error) { return s.MemoryRoutesOf("r1", nil) },
		"handle": func() ([]MemoryRouteRow, error) { return s.MemoryRoutesOf("h1", nil) },
	} {
		if got, err := find(); err != nil || len(got) != 1 || got[0] != r {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}

func TestAMemoryIsFoundByItsFacts(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, r := range []MemoryRouteRow{{ID: "r1", Namespace: "a", Fact: "f1"}, {ID: "r2", Namespace: "a", Fact: "f2"}, {ID: "r3", Namespace: "b", Fact: "f1"}} {
		if err := s.AddMemoryRoute(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddMemorySources([]MemorySourceRow{{ID: "s1", Namespace: "a", Doc: "a/facts/x.md", Fact: "f1"}}); err != nil {
		t.Fatal(err)
	}
	docOf := func(ns, handle string) string { return ns + "/" + handle }
	if got, err := s.MemoryRoutesOf("facts/x.md", docOf); err != nil || len(got) != 1 || got[0].ID != "r1" {
		t.Fatalf("%+v, %v", got, err)
	}
	if got, err := s.MemoryRoutesOf("", docOf); err != nil || len(got) != 0 {
		t.Fatalf("no id found %+v, %v", got, err)
	}
}
