package store

import (
	"testing"
	"time"
)

// A note is of an open turn, and whatever closes the turn deletes it.
func TestAClosedTurnHasNoNote(t *testing.T) {
	for name, end := range map[string]func(*Store) error{
		"finished": func(s *Store) error { return s.FinishAgentTurn("e1", TurnOK, "") },
		"its lane": func(s *Store) error { return s.CloseLaneEvent("e1", LaneDone, "") },
		"a task's": func(s *Store) error {
			_, _, err := s.TakeOverRequest(Task{RequestID: "e1", AgentID: "a", Title: "x", Goal: "y"}, "long")
			return err
		},
		"refused":   func(s *Store) error { return s.RefuseAgentTurn("e1", "too far behind") },
		"forgotten": func(s *Store) error { return s.ForgetTurnNote("e1") },
	} {
		t.Run(name, func(t *testing.T) {
			s := laneStore(t)
			addLane(t, s, "e1", "l", 1)
			addLane(t, s, "e2", "l", 2)
			for _, id := range []string{"e1", "e2"} {
				if ok, err := s.NoteOpenTurn(id, "n", time.Hour); err != nil || !ok {
					t.Fatalf("noting %s: %v %v", id, ok, err)
				}
			}
			if err := end(s); err != nil {
				t.Fatal(err)
			}
			if _, found, err := s.TurnNote("e1"); err != nil || found {
				t.Errorf("the note is still there: %v %v", found, err)
			}
			if _, found, err := s.TurnNote("e2"); err != nil || !found {
				t.Errorf("another turn's note is gone: %v %v", found, err)
			}
			if name == "forgotten" {
				return
			}
			if ok, err := s.NoteOpenTurn("e1", "n", time.Hour); err != nil || ok {
				t.Errorf("a closed turn was noted: %v %v", ok, err)
			}
		})
	}
}

// A row and its note close together or not at all.
func TestATurnAndItsNoteCloseTogether(t *testing.T) {
	for name, end := range map[string]func(*Store) error{
		"finished": func(s *Store) error { return s.FinishAgentTurn("e1", TurnOK, "") },
		"refused":  func(s *Store) error { return s.RefuseAgentTurn("e1", "too far behind") },
	} {
		t.Run(name, func(t *testing.T) {
			s := laneStore(t)
			addLane(t, s, "e1", "l", 1)
			if ok, err := s.NoteOpenTurn("e1", "n", time.Hour); err != nil || !ok {
				t.Fatalf("noting: %v %v", ok, err)
			}
			if _, err := s.DB().Exec(`CREATE TRIGGER keep BEFORE DELETE ON kv_memory BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
				t.Fatal(err)
			}
			if err := end(s); err == nil {
				t.Fatal("no error")
			}
			if got := rowStatus(t, s, "e1"); got != TurnRunning {
				t.Errorf("its row is %s and its note is still there", got)
			}
		})
	}
}
