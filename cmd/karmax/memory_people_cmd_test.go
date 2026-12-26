package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

func planStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, name := range []string{"Omar Haddad", "Priya Raman"} {
		p, err := s.CreatePerson(store.Person{Name: name, Role: "colleague"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.GivePersonSlug(p.ID, name); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func writePlan(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "plan.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The dry run checks every line and counts what the plan holds back.
func TestAPlanIsCheckedLineByLine(t *testing.T) {
	s := planStore(t)
	p, err := readPlan(writePlan(t,
		`{"from":"facts/people/omar.md","person":"omar-haddad","file":"profile","sure":true}`,
		`{"from":"facts/people/omar.md","section":"2026-01-01-tea","person":"omar-haddad","file":"trait","sure":true}`,
		`{"from":"incidents/2026/11/omar.md","person":"omar-haddad","file":"incidents/2026/11/omar-haddad.md","sure":true}`,
		`{"from":"facts/people/priya.md","person":"priya-raman","file":"facts","pending":"Q3","sure":true}`,
		`{"from":"facts/people/pr.md","person":"priya-raman","file":"facts","sure":false}`,
		`{"from":"facts/people/ps.md","person":"priya-raman","file":"facts"}`,
		`{"from":"facts/people/omar.md","person":"omar-haddad","file":"rules","sure":true}`,
		`{"from":"facts/people/x.md","person":"nobody","file":"facts","sure":true}`,
		`{"from":"facts/people/y.md","person":"omar-haddad","file":"diary","sure":true}`,
		`{"from":"incidents/2026/11/y.md","person":"omar-haddad","file":"incidents/2026/11/priya-raman.md","sure":true}`,
		`{"from":"facts/people/z.md","person":"omar-haddad","file":"facts","colour":"red"}`,
	), s)
	if err != nil {
		t.Fatal(err)
	}
	if p.pending != 1 || p.unsure != 2 || p.incident != 1 || len(p.bad) != 5 {
		t.Fatalf("pending %d unsure %d incidents %d bad %v", p.pending, p.unsure, p.incident, p.bad)
	}
	if p.targets[0] != "facts/people/omar-haddad/profile.md" || p.targets[1] != "facts/people/omar-haddad/personality.md" {
		t.Fatalf("%v", p.targets)
	}
	for i, want := range []string{"line 7: facts/people/omar.md is moved by line 1", "line 8: no person", "line 9: file \"diary\"", "line 10: incidents/2026/11/priya-raman.md is not omar-haddad's", "line 11: not a plan line"} {
		if !strings.HasPrefix(p.bad[i], want) {
			t.Errorf("%q, want %q", p.bad[i], want)
		}
	}
}

// fakeMover moves a line in steps: queued, then removing, then done.
type fakeMover struct{ calls map[string]int }

func (f *fakeMover) Holds(_ context.Context, from string, _ []string) ([]string, error) {
	if f.calls[from] > 1 { // the old place is empty
		return nil, nil
	}
	return []string{"fact of " + from}, nil
}

func (f *fakeMover) Move(_ context.Context, from, to string, only []string) (memory.Moved, error) {
	f.calls[from]++
	switch f.calls[from] {
	case 1:
		return memory.Moved{Step: memory.MoveQueued, Facts: []string{"fact of " + from}}, nil
	case 2:
		return memory.Moved{Step: memory.MoveRemoving, Facts: []string{"fact of " + from}}, nil
	}
	return memory.Moved{Step: memory.MoveDone}, nil
}

func (f *fakeMover) MoveBack(ctx context.Context, from, to string, only []string, _ memory.Standing) (memory.Moved, error) {
	return f.Move(ctx, from, to, only)
}

func (f *fakeMover) Finds(context.Context, string, string, []string) (memory.Standing, error) {
	return memory.Standing{}, nil
}

// An apply goes on where it stopped, skips what the plan holds back, and
// writes one undo line a move.
func TestAnApplyResumesAndWritesTheUndoOnce(t *testing.T) {
	s := planStore(t)
	p, err := readPlan(writePlan(t,
		`{"from":"facts/people/omar.md","person":"omar-haddad","file":"profile","sure":true}`,
		`{"from":"facts/people/priya.md","person":"priya-raman","file":"facts","pending":"Q3","sure":true}`,
		`{"from":"facts/people/omar-h.md","section":"s1","person":"omar-haddad","file":"rules","sure":true}`,
		`{"from":"facts/people/raj.md","person":"priya-raman","file":"facts"}`,
	), s)
	if err != nil || len(p.bad) != 0 {
		t.Fatal(err, p.bad)
	}
	m, undo, out := &fakeMover{calls: map[string]int{}}, &bytes.Buffer{}, &bytes.Buffer{}
	ul := &undoLog{w: undo, had: map[string]string{}}
	for run := range 4 {
		counts, err := applyPlan(context.Background(), p, s, m, ul, out)
		if err != nil {
			t.Fatal(err)
		}
		if run == 3 && counts[memory.MoveDone] != 2 {
			t.Fatalf("%v", counts)
		}
	}
	if m.calls["facts/people/priya.md"] != 0 {
		t.Fatal("a pending line moved")
	}
	if m.calls["facts/people/raj.md"] != 0 {
		t.Fatal("a line nobody said was sure moved")
	}
	if m.calls["facts/people/omar.md"] != 3 {
		t.Fatalf("a done line was moved again: %v", m.calls)
	}
	lines := strings.Split(strings.TrimSpace(undo.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("%q", undo.String())
	}
	var back moveLine
	if err := json.Unmarshal([]byte(lines[1]), &back); err != nil || back.From != "facts/people/omar-haddad/rules.md" || back.To != "facts/people/omar-h.md" || len(back.Facts) != 1 {
		t.Fatalf("%+v %v", back, err)
	}
	// The undo file is a plan itself.
	u, err := readPlan(writePlan(t, lines...), s)
	if err != nil || len(u.bad) != 0 || u.targets[0] != "facts/people/omar.md" {
		t.Fatalf("%+v %v", u, err)
	}
}

// The doctor says how notes about people are filed, and nothing when off.
func TestTheDoctorCountsUnresolvedNamesAndMoves(t *testing.T) {
	s := planStore(t)
	t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", "")
	if got := peopleDirsLine(s); got != "" {
		t.Fatal(got)
	}
	t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", "shadow")
	if err := s.CountUnresolvedName("Raj", "facts/people/raj.md", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.AliasMemoryPath("facts/people/omar.md", "facts/people/omar-haddad/facts.md", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := peopleDirsLine(s); got != "shadow, 1 names nobody's (karmax memory people unresolved), 1 documents moved" {
		t.Fatal(got)
	}
}

// Nothing moves while notes are not filed in people's folders.
func TestAnApplyNeedsTheSwitchOn(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for name, text := range map[string]string{"karmax.yaml": "{}\n", "plan.jsonl": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"", "shadow"} {
		t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", mode)
		cmd := memoryPeopleMoveCmd()
		cmd.SetArgs([]string{"--plan", "plan.jsonl", "--apply", "--undo", "undo.jsonl"})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "KARMAX_MEMORY_PEOPLE_DIRS=on") {
			t.Errorf("%q: %v", mode, err)
		}
		if _, err := os.Stat("undo.jsonl"); err == nil {
			t.Error("an undo file was made")
		}
	}
}

// killedMover is a run that ends in the middle of its first move.
type killedMover struct{ fakeMover }

func (k *killedMover) Move(context.Context, string, string, []string) (memory.Moved, error) {
	return memory.Moved{}, errors.New("killed")
}

// What undoes a move is on the disk before the move, and a second run does not
// write it twice.
func TestTheUndoLineIsWrittenBeforeTheMove(t *testing.T) {
	s := planStore(t)
	p, err := readPlan(writePlan(t, `{"from":"facts/people/omar.md","person":"omar-haddad","file":"profile","sure":true}`), s)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "undo.jsonl")
	for range 2 {
		undo, done, err := openUndo(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := applyPlan(context.Background(), p, s, &killedMover{fakeMover{calls: map[string]int{}}}, undo, io.Discard); err == nil {
			t.Fatal("the run was not killed")
		}
		if err := done(); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.Count(string(raw), "\n") != 1 || !strings.Contains(string(raw), "fact of facts/people/omar.md") {
		t.Fatalf("%q %v", raw, err)
	}
	if err := os.WriteFile(path, raw[:len(raw)-5], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openUndo(path); err == nil {
		t.Fatal("a cut line was added to")
	}
}
