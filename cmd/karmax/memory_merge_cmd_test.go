package main

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memmerge"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func TestMergePlanOnADatabaseOpenedToRead(t *testing.T) {
	t.Setenv("GITLOOM_API_KEY", "")
	dsn := filepath.Join(t.TempDir(), "k.db")
	s, err := store.New(dsn, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 24 {
		word := fmt.Sprintf("falcon%c", 'a'+i/2)
		text := "The " + word + " checklist lives in the shared drive folder" + strings.Repeat(" for engineers", i%2)
		if err := s.InsertMemoryEntry(store.StoredMemoryEntry{ID: fmt.Sprintf("facts/projects/%s.md#%d", word, i), Namespace: "nexus", Content: text, Tags: "[]"}); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	ro, err := store.OpenReadOnly(dsn, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	m, done, err := mergeMemory(&config.KarmaxConfig{}, ro)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	p, err := memmerge.New(memmerge.Config{Namespace: "nexus"}, ro, m, zap.NewNop()).Plan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printMergePlan(&out, p)
	for _, want := range []string{"24 entries, 24 of them comparable", "12 groups of near-duplicates; at most 12 entries would go", "\n10. 2 entries", "nothing was changed"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "\n11. ") || strings.Contains(out.String(), "checklist") {
		t.Errorf("more than ten groups, or a text:\n%s", out.String())
	}
}

func TestDoctorListsWhatTheMergeSetAside(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.PutMergePairs([]store.MergePair{{ID: "1", Namespace: "nexus", A: "a", B: "b", State: store.MergeAside, Tries: 3,
		Reason: "the merged text lacks 1 number(s) of the originals", Label: "facts/x.md + facts/y.md", At: time.Now().UnixMilli()}}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	t.Setenv("KARMAX_MEMORY_MERGE_SWEEP", "")
	if mergeDoctor(&out, s, "nexus"); out.Len() != 0 {
		t.Fatalf("unset, it says %q", out.String())
	}
	t.Setenv("KARMAX_MEMORY_MERGE_SWEEP", "on")
	mergeDoctor(&out, s, "nexus")
	if got := out.String(); !strings.Contains(got, "Memory merge: OK (on)") || !strings.Contains(got, "note: 1 pairs") ||
		!strings.Contains(got, "facts/x.md + facts/y.md") || !strings.Contains(got, "lacks 1 number") {
		t.Fatal(got)
	}
}
