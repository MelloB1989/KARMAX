package main

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
)

// Two documents moved into one page: the undo file must be a plan that runs.
func TestR11AnUndoOfTwoMovesIntoOnePageIsAPlan(t *testing.T) {
	s := planStore(t)
	p, err := readPlan(writePlan(t, `{"from":"facts/people/omar.md","person":"omar-haddad","file":"profile","sure":true}
{"from":"facts/people/omar-bhai.md","person":"omar-haddad","file":"profile","sure":true}`), s)
	if err != nil || len(p.bad) > 0 {
		t.Fatal(err, p.bad)
	}
	undo := &bytes.Buffer{}
	m, ul := &fakeMover{calls: map[string]int{}}, &undoLog{w: undo, had: map[string]string{}}
	for range 3 {
		if _, err := applyPlan(context.Background(), p, s, m, ul, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	back, err := readPlan(writePlan(t, undo.String()), s)
	if err != nil || len(back.bad) > 0 {
		t.Fatalf("the undo file is refused, all of it: %v %v", back.bad, err)
	}
}

// The same plan again after an undo moves again.
func TestR11APlanMovesAgainAfterItsUndo(t *testing.T) {
	s := planStore(t)
	p, err := readPlan(writePlan(t, `{"from":"facts/people/omar.md","person":"omar-haddad","file":"profile","sure":true}`), s)
	if err != nil {
		t.Fatal(err)
	}
	undo := &bytes.Buffer{}
	run := func(p planned) (*fakeMover, map[memory.MoveStep]int) {
		m, ul := &fakeMover{calls: map[string]int{}}, &undoLog{w: undo, had: map[string]string{}}
		var c map[memory.MoveStep]int
		for range 3 {
			if c, err = applyPlan(context.Background(), p, s, m, ul, io.Discard); err != nil {
				t.Fatal(err)
			}
		}
		return m, c
	}
	run(p)
	back, err := readPlan(writePlan(t, undo.String()), s)
	if err != nil || len(back.bad) > 0 {
		t.Fatal(err, back.bad)
	}
	run(back)
	if m, c := run(p); m.calls["facts/people/omar.md"] == 0 {
		t.Fatalf("nothing was moved, and it says %v", c)
	}
}
