package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A turn that has begun to act is never run again: a restart that runs it
// from the start sends the invoice twice. acted names what it began, written
// before the tool runs, so a crash in the middle of it is still known.
var turnActedMigrations = []string{
	`ALTER TABLE agent_turns ADD COLUMN acted TEXT NOT NULL DEFAULT ''`,
}

func init() { migrations = append(migrations, turnActedMigrations...) }

// MarkBatchActed writes down that an open turn of lanes began what, before it
// runs, and on the journal's row of each of its events that has one.
func (s *Store) MarkBatchActed(batchID string, eventIDs []string, what string) error {
	var had string
	err := s.queryRow(`SELECT acted FROM turn_batches WHERE id = ? AND status = 'open'`, batchID).Scan(&had)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // not open: nothing to resume, so nothing to guard
	} else if err != nil {
		return fmt.Errorf("read what the turn began: %w", err)
	}
	if !slicesHas(strings.Split(had, ", "), what) && len(had) <= 200 {
		if had != "" {
			what = had + ", " + what
		}
		if _, err := s.exec(`UPDATE turn_batches SET acted = ? WHERE id = ? AND status = 'open'`, what, batchID); err != nil {
			return fmt.Errorf("write what the turn began: %w", err)
		}
	}
	for _, id := range eventIDs {
		if err := s.MarkTurnActed(id, what); err != nil {
			return err
		}
	}
	return nil
}

// MarkTurnActed writes down that a running turn began what, before it runs.
func (s *Store) MarkTurnActed(eventID, what string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var had string
	err := s.queryRow(`SELECT acted FROM agent_turns WHERE event_id = ? AND status = 'running'`, eventID).Scan(&had)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (slicesHas(strings.Split(had, ", "), what) || len(had) > 200)) {
		return nil // no running row: nothing to resume, so nothing to guard
	}
	if err != nil {
		return fmt.Errorf("read what the turn began: %w", err)
	}
	if had != "" {
		what = had + ", " + what
	}
	_, err = s.exec(`UPDATE agent_turns SET acted = ? WHERE event_id = ? AND status = 'running'`, what, eventID)
	return err
}

func slicesHas(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// TurnMayHaveActed says what a turn began, if it may have begun anything: a
// tool it marked, or, with sent, a message that went out since it started. A
// send of another chat's turn in the same seconds counts too: a turn closed
// for nothing is told of, a turn run twice cannot be taken back. A restart
// leaves sent out, for it knows a reply in the turn's own chat apart
// (runtime's turnAlreadySpoke), and every other send passes a marked tool.
func (s *Store) TurnMayHaveActed(t AgentTurn, sent bool) (string, bool, error) {
	var acted string
	s.mu.RLock()
	err := s.queryRow(`SELECT acted FROM agent_turns WHERE event_id = ?`, t.EventID).Scan(&acted)
	s.mu.RUnlock()
	if err != nil {
		return "", true, fmt.Errorf("read what a turn began: %w", err)
	}
	if acted != "" {
		return acted, true, nil
	}
	if !sent {
		return "", false, nil
	}
	out, err := s.ListOutboundSince(t.StartedAt, 1)
	if err != nil {
		return "", true, err
	}
	if len(out) > 0 {
		return fmt.Sprintf("a message to %s", out[0].ChannelID), true, nil
	}
	return "", false, nil
}

// cutAfterActing is the journal's reason for a turn closed because it had
// begun to act when it was cut.
func cutAfterActing(what string, at time.Time) string {
	return fmt.Sprintf("cut after it had begun (%s) at %s; not run again", what, at.UTC().Format(time.RFC3339))
}

// CutAfterActing is that reason, for a turn the agent closes itself.
func CutAfterActing(what string) string { return cutAfterActing(what, time.Now()) }
