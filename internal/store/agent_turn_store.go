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
	// Acted is what the turn began that a read does not (MarkTurnActed).
	Acted string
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
	attempt     = CASE WHEN agent_turns.status IN ('interrupted', 'failed') AND agent_turns.acted = '' THEN agent_turns.attempt + 1 ELSE agent_turns.attempt END,
	started_at  = CASE WHEN agent_turns.status IN ('interrupted', 'failed') AND agent_turns.acted = '' THEN excluded.started_at ELSE agent_turns.started_at END,
	finished_at = CASE WHEN agent_turns.status IN ('interrupted', 'failed') AND agent_turns.acted = '' THEN NULL ELSE agent_turns.finished_at END,
	error       = CASE WHEN agent_turns.status IN ('interrupted', 'failed') AND agent_turns.acted = '' THEN '' ELSE agent_turns.error END,
	status      = CASE WHEN agent_turns.status IN ('interrupted', 'failed') AND agent_turns.acted = '' THEN 'running' ELSE agent_turns.status END`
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
WHERE agent_turns.status IN ('interrupted', 'failed') AND agent_turns.acted = ''`
}

// FinishAgentTurn closes a turn. A turn whose request was handed to a task
// keeps saying so: the turn ending afterwards does not make it its own again.
func (s *Store) FinishAgentTurn(eventID, status, errMsg string) error {
	return s.laneTx(func(tx *Tx) error {
		_, err := tx.Exec(`
UPDATE agent_turns SET status = ?, finished_at = ?, error = ? WHERE event_id = ? AND status != 'handed_off'`,
			status, time.Now(), errMsg, eventID)
		if err == nil {
			_, err = tx.Exec(`DELETE FROM kv_memory WHERE grp = ? AND key = ?`, turnNotesGroup, eventID)
		}
		return err
	})
}

// RefuseAgentTurn closes a turn its agent did not take, as failed, and takes
// back the attempt opening it counted: it never began.
func (s *Store) RefuseAgentTurn(eventID, errMsg string) error {
	return s.laneTx(func(tx *Tx) error {
		res, err := tx.Exec(`
UPDATE agent_turns SET status = ?, finished_at = ?, error = ?, attempt = MAX(attempt - 1, 0)
WHERE event_id = ? AND status = 'running'`, TurnFailed, time.Now(), errMsg, eventID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err // one that stays open for the next start keeps its note
		}
		_, err = tx.Exec(`DELETE FROM kv_memory WHERE grp = ? AND key = ?`, turnNotesGroup, eventID)
		return err
	})
}

// HoldAgentTurn hands on a turn a restart found: it stays interrupted, so
// another kill finds it again, and it begins as of now, as a message arriving
// now would, which is what tells its answer from those of the turns before it
// (KarmaxRuntime.turnAlreadySpoke).
func (s *Store) HoldAgentTurn(eventID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.exec(`UPDATE agent_turns SET started_at = ? WHERE event_id = ? AND status = 'interrupted'`, time.Now(), eventID)
	return err
}

// TakeUpAgentTurn marks a held turn running as its turn comes, one attempt
// more, and keeps when it was handed on. It reports false, and changes nothing,
// when the turn is no longer interrupted: something else has it.
func (s *Store) TakeUpAgentTurn(eventID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	res, err := s.exec(`
UPDATE agent_turns SET status = 'running', attempt = attempt + 1, finished_at = NULL, error = ''
WHERE event_id = ? AND status = 'interrupted' AND acted = ''`, eventID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RetakeAgentTurn counts one more attempt at a turn that was cut off while the
// process went on. It reports false, and changes nothing, when the turn has had
// its attempts or is not open.
func (s *Store) RetakeAgentTurn(eventID string, maxAttempts int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	res, err := s.exec(`
UPDATE agent_turns SET attempt = attempt + 1 WHERE event_id = ? AND status = 'running' AND attempt < ?`,
		eventID, maxAttempts)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// markedFor is how long a turn that a start marked interrupted and died before
// handing on is still looked for by the next.
const markedFor = 24 * time.Hour

// ReapStaleTurns marks turns left running past a cutoff as interrupted and
// returns them, oldest first. This is what a restart calls: anything still
// "running" when the process is starting up cannot be running. What is open in
// a lane is left out: the lanes run it themselves, and may be doing so by now.
// Those an earlier start marked but did not live to hand on are among them.
func (s *Store) ReapStaleTurns(olderThan time.Time, maxAttempts int) ([]AgentTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.query(`
SELECT id, agent_id, event_id, event_kind, event_json, attempt, started_at, acted
FROM agent_turns
WHERE (status = 'running' AND started_at < ? OR status = 'interrupted' AND finished_at >= ?)
  AND event_id NOT IN (SELECT event_id FROM lane_events WHERE status IN ('open', 'parked'))
ORDER BY started_at`, olderThan, time.Now().Add(-markedFor))
	if err != nil {
		return nil, err
	}
	var out []AgentTurn
	for rows.Next() {
		var t AgentTurn
		if err := rows.Scan(&t.ID, &t.AgentID, &t.EventID, &t.EventKind, &t.EventJSON, &t.Attempt, &t.StartedAt, &t.Acted); err != nil {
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
		switch {
		case out[i].Acted != "":
			// Begun is never begun again (agent_turn_acted.go).
			status, reason = TurnDead, cutAfterActing(out[i].Acted, out[i].StartedAt)
		case out[i].Attempt >= maxAttempts:
			status = TurnDead
			reason = fmt.Sprintf("abandoned after %d attempts across restarts", out[i].Attempt)
		}
		// One marked before keeps its time, or it would be looked for for ever.
		// The reason is written, not just the status. A row reading "dead" with
		// an empty error tells whoever finds it months later only that
		// something was lost — which is how 97 of them sat unexplained.
		if _, err := s.exec(`UPDATE agent_turns SET status = ?, error = ?,
	finished_at = CASE WHEN status = 'interrupted' THEN finished_at ELSE ? END WHERE event_id = ?`,
			status, reason, time.Now(), out[i].EventID); err != nil {
			return nil, err
		}
		out[i].Status = status
	}
	return out, nil
}

// TurnsOpenWhen returns an agent's earlier turns of one kind that were not
// over when t was journalled: what t may have waited for.
func (s *Store) TurnsOpenWhen(t AgentTurn) ([]AgentTurn, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.query(`
SELECT event_id, event_json, finished_at FROM agent_turns
WHERE agent_id = ? AND event_kind = ? AND event_id <> ? AND started_at < ? AND finished_at >= ?`,
		t.AgentID, t.EventKind, t.EventID, t.StartedAt, t.StartedAt.Truncate(time.Second))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentTurn
	for rows.Next() {
		var o AgentTurn
		var fin sql.NullTime
		if err := rows.Scan(&o.EventID, &o.EventJSON, &fin); err != nil {
			return nil, err
		}
		o.FinishedAt = &fin.Time
		out = append(out, o)
	}
	return out, rows.Err()
}

// TurnsBeside returns the turns of every agent, other than t, that were not over
// at a time, whichever of them the process then really had at work. One that is
// not over has no FinishedAt.
func (s *Store) TurnsBeside(t AgentTurn, at time.Time) ([]AgentTurn, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.query(`
SELECT agent_id, event_id, event_kind, event_json, started_at, finished_at FROM agent_turns
WHERE event_id <> ? AND (finished_at IS NULL OR finished_at >= ?)`, t.EventID, at.Truncate(time.Second))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentTurn
	for rows.Next() {
		var o AgentTurn
		var fin sql.NullTime
		if err := rows.Scan(&o.AgentID, &o.EventID, &o.EventKind, &o.EventJSON, &o.StartedAt, &fin); err != nil {
			return out, err
		}
		if fin.Valid {
			o.FinishedAt = &fin.Time
		}
		out = append(out, o)
	}
	return out, rows.Err()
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
