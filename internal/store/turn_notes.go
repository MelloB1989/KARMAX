package store

import (
	"database/sql"
	"errors"
	"time"
)

// turnNotesGroup has, by event, what a stop wrote down about the answer of a
// message whose turn it left open (agent/startsends.go says what). A note is of
// use only while the turn is open: whatever closes the turn deletes it. A turn
// that a start gives up as dead keeps it until that start has read it.
const turnNotesGroup = "agent.not_answers"

// NoteOpenTurn writes a note about a turn, and reports false when the turn is
// not open or not in the journal.
func (s *Store) NoteOpenTurn(eventID, note string, kept time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var one int
	err := s.queryRow(`SELECT 1 FROM agent_turns WHERE event_id = ? AND status IN ('running', 'interrupted')`, eventID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err == nil {
		_, err = s.exec(kvUpsert, turnNotesGroup, eventID, note, kvExpiry(kept))
	}
	return err == nil, err
}

// TurnNote reads a turn's note.
func (s *Store) TurnNote(eventID string) (note string, found bool, err error) {
	return s.KVGet(turnNotesGroup, eventID)
}

// ForgetTurnNote deletes a turn's note.
func (s *Store) ForgetTurnNote(eventID string) error { return s.KVDelete(turnNotesGroup, eventID) }
