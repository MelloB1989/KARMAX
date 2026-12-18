package store

import (
	"database/sql"
	"fmt"
	"time"
)

// Durable state for agent turns.
//
// The bus is at-least-once and resumes each subscriber from its own offset, but
// the agent router acknowledged an event the moment it reached the mailbox —
// an in-memory channel — not when the turn finished. So a crash mid-turn lost
// both the work and the event: the offset had already advanced past it and it
// was never redelivered.
//
// Loops solved this years earlier with loop_runs plus a lease. This is the same
// shape for turns: the row is written before the work starts, finished when it
// ends, and anything left running when the process died is reaped on the next
// boot and retried.

// TurnStatus values.
const (
	TurnRunning     = "running"
	TurnOK          = "ok"
	TurnFailed      = "failed"
	TurnInterrupted = "interrupted"
	TurnDead        = "dead"
	// TurnHandedOff is a turn whose request a task took over (see
	// TakeOverRequest). Final: the task owns the work from then on, so the
	// turn is neither finished over nor resumed.
	TurnHandedOff = "handed_off"
	// TurnWaiting is a turn parked because the brain (Claude Code, in
	// exclusive mode) could not take it: redelivered at retry_at.
	TurnWaiting = "waiting"
)

// AgentTurn is one attempt at handling one event.
type AgentTurn struct {
	ID         string
	AgentID    string
	EventID    string
	EventKind  string
	EventJSON  string
	Status     string
	Attempt    int
	StartedAt  time.Time
	FinishedAt *time.Time
	Error      string
}

// StartAgentTurn records a turn as running.
//
// Conditional on the event, not the turn id: an event redelivered after a crash
// must resume the existing row rather than open a second turn beside it. The
// returned bool reports whether this caller owns the turn — false means another
// attempt is already in flight and this delivery is a duplicate.
func (s *Store) StartAgentTurn(t AgentTurn) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if t.StartedAt.IsZero() {
		t.StartedAt = time.Now()
	}
	res, err := s.exec(startTurnSQL(s.Kind()),
		t.ID, t.AgentID, t.EventID, t.EventKind, t.EventJSON, t.Attempt, t.StartedAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// startTurnSQL resumes a turn only from a state that has stopped.
//
// The guard is a compare-and-set, and MySQL has no WHERE on ON DUPLICATE KEY
// UPDATE — so it moves into every assignment, with status written LAST because
// MySQL evaluates them left to right and status is what the others test.
func startTurnSQL(k Kind) string {
	if k == MySQL {
		return `
INSERT INTO agent_turns (id, agent_id, event_id, event_kind, event_json, status, attempt, started_at)
VALUES (?, ?, ?, ?, ?, 'running', ?, ?)
ON CONFLICT(event_id) DO UPDATE SET
	attempt     = CASE WHEN agent_turns.status IN ('interrupted', 'failed', 'waiting') THEN agent_turns.attempt + 1 ELSE agent_turns.attempt END,
	started_at  = CASE WHEN agent_turns.status IN ('interrupted', 'failed', 'waiting') THEN excluded.started_at ELSE agent_turns.started_at END,
	finished_at = CASE WHEN agent_turns.status IN ('interrupted', 'failed', 'waiting') THEN NULL ELSE agent_turns.finished_at END,
	error       = CASE WHEN agent_turns.status IN ('interrupted', 'failed', 'waiting') THEN '' ELSE agent_turns.error END,
	status      = CASE WHEN agent_turns.status IN ('interrupted', 'failed', 'waiting') THEN 'running' ELSE agent_turns.status END`
	}
	return `
INSERT INTO agent_turns (id, agent_id, event_id, event_kind, event_json, status, attempt, started_at)
VALUES (?, ?, ?, ?, ?, 'running', ?, ?)
ON CONFLICT(event_id) DO UPDATE SET
	status      = 'running',
	attempt     = agent_turns.attempt + 1,
	started_at  = excluded.started_at,
	-- Cleared with the rest: a retry that kept the previous attempt's
	-- finish time left the row reading as both running and finished, with
	-- finished_at earlier than started_at. Anything deciding "did this
	-- complete" from that timestamp got the wrong answer.
	finished_at = NULL,
	error       = ''
WHERE agent_turns.status IN ('interrupted', 'failed', 'waiting')`
}

// FinishAgentTurn closes a turn. A turn whose request was handed to a task
// keeps saying so: the turn ending afterwards does not make it its own again.
func (s *Store) FinishAgentTurn(eventID, status, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	_, err := s.exec(`
UPDATE agent_turns SET status = ?, finished_at = ?, error = ? WHERE event_id = ? AND status != 'handed_off'`,
		status, now, errMsg, eventID)
	return err
}

// ReapStaleTurns marks turns left running past a cutoff as interrupted and
// returns them, newest first. This is what a restart calls: anything still
// "running" when the process is starting up cannot be running.
func (s *Store) ReapStaleTurns(olderThan time.Time, maxAttempts int) ([]AgentTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.query(`
SELECT id, agent_id, event_id, event_kind, event_json, attempt
FROM agent_turns
WHERE status = 'running' AND started_at < ?
ORDER BY started_at DESC`, olderThan)
	if err != nil {
		return nil, err
	}
	var out []AgentTurn
	for rows.Next() {
		var t AgentTurn
		if err := rows.Scan(&t.ID, &t.AgentID, &t.EventID, &t.EventKind, &t.EventJSON, &t.Attempt); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// A turn that has already burned its attempts is dead, not retryable —
	// otherwise a poisonous event resurrects itself on every boot forever.
	for i := range out {
		status, reason := TurnInterrupted, "the daemon stopped mid-turn; it will be retried"
		if out[i].Attempt >= maxAttempts {
			status = TurnDead
			reason = fmt.Sprintf("abandoned after %d attempts across restarts", out[i].Attempt)
		}
		// The reason is written, not just the status. A row reading "dead" with
		// an empty error tells whoever finds it months later only that
		// something was lost — which is how 97 of them sat unexplained.
		if _, err := s.exec(`UPDATE agent_turns SET status = ?, finished_at = ?, error = ? WHERE event_id = ?`,
			status, time.Now(), reason, out[i].EventID); err != nil {
			return nil, err
		}
		out[i].Status = status
	}
	return out, nil
}

// RecentTurns returns the most recent turns for an agent.
func (s *Store) RecentTurns(agentID string, limit int) ([]AgentTurn, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if limit <= 0 {
		limit = 50
	}
	rows, err := s.query(`
SELECT id, agent_id, event_id, event_kind, status, attempt, started_at, finished_at, error
FROM agent_turns WHERE agent_id = ? ORDER BY started_at DESC LIMIT ?`, agentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AgentTurn
	for rows.Next() {
		var t AgentTurn
		var fin sql.NullTime
		if err := rows.Scan(&t.ID, &t.AgentID, &t.EventID, &t.EventKind, &t.Status,
			&t.Attempt, &t.StartedAt, &fin, &t.Error); err != nil {
			return nil, err
		}
		if fin.Valid {
			t.FinishedAt = &fin.Time
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// PruneAgentTurns drops finished turns older than a cutoff, keeping dead ones
// so a permanent failure stays visible.
func (s *Store) PruneAgentTurns(before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	res, err := s.exec(`
DELETE FROM agent_turns WHERE started_at < ? AND status NOT IN ('running', 'dead')`, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ParkAgentTurn sets a turn aside until retryAt: status waiting, with why.
// A turn a task took over stays the task's.
func (s *Store) ParkAgentTurn(eventID string, retryAt time.Time, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`
UPDATE agent_turns SET status = 'waiting', retry_at = ?, finished_at = ?, error = ? WHERE event_id = ? AND status != 'handed_off'`,
		retryAt, time.Now(), reason, eventID)
	return err
}

// DueWaitingTurns returns parked turns whose retry time has come, oldest first.
func (s *Store) DueWaitingTurns(now time.Time, limit int) ([]AgentTurn, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.query(`
SELECT id, agent_id, event_id, event_kind, event_json, attempt, started_at
FROM agent_turns WHERE status = 'waiting' AND (retry_at IS NULL OR retry_at <= ?)
ORDER BY started_at ASC LIMIT ?`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentTurn
	for rows.Next() {
		var t AgentTurn
		if err := rows.Scan(&t.ID, &t.AgentID, &t.EventID, &t.EventKind, &t.EventJSON, &t.Attempt, &t.StartedAt); err != nil {
			return nil, err
		}
		t.Status = TurnWaiting
		out = append(out, t)
	}
	return out, rows.Err()
}

// CountWaitingTurns is how many turns are parked.
func (s *Store) CountWaitingTurns() (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var n int
	err := s.queryRow(`SELECT COUNT(*) FROM agent_turns WHERE status = 'waiting'`).Scan(&n)
	return n, err
}
