package store

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
)

// A run parked on something that has not happened yet. The row is what makes
// "wait until the ticket is prioritised" survive a restart: the run ends, and
// the event that matches revives it days later.

// Waiter is one run suspended on an external event.
type Waiter struct {
	ID, ExecutionID, Loop, Step, CaseID, EventKind, MatchJSON string
	ExpiresAt                                                 *time.Time
	CreatedAt                                                 time.Time
	ResolvedAt                                                *time.Time
	ResultJSON                                                string
	// Circle is whose the waiting run is, as the runtime writes it; empty with
	// KARMAX_PEOPLE off, and on waits from before.
	Circle string
}

const waiterColumns = `id, execution_id, loop, step, case_id, event_kind, match_json, expires_at, created_at, resolved_at, result_json, circle`

func scanWaiter(row rowScanner) (Waiter, error) {
	var w Waiter
	var expiresAt, resolvedAt sql.NullTime
	if err := row.Scan(&w.ID, &w.ExecutionID, &w.Loop, &w.Step, &w.CaseID, &w.EventKind, &w.MatchJSON,
		&expiresAt, &w.CreatedAt, &resolvedAt, &w.ResultJSON, &w.Circle); err != nil {
		return Waiter{}, err
	}
	if expiresAt.Valid {
		t := expiresAt.Time
		w.ExpiresAt = &t
	}
	if resolvedAt.Valid {
		t := resolvedAt.Time
		w.ResolvedAt = &t
	}
	return w, nil
}

// ArmWaiter records a run's suspension. It is idempotent on (execution_id,
// step) — the unique index a redelivered await hits — so a step re-entering
// Await after redelivery rejoins the waiter it already armed rather than
// duplicating or resetting it.
func (s *Store) ArmWaiter(w Waiter) error {
	if w.ID == "" {
		w.ID = uuid.New().String()
	}
	if w.MatchJSON == "" {
		w.MatchJSON = "{}"
	}
	if w.CreatedAt.IsZero() {
		w.CreatedAt = time.Now()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`
INSERT INTO waiters (id, execution_id, loop, step, case_id, event_kind, match_json, expires_at, created_at, resolved_at, result_json, circle)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, '', ?)
ON CONFLICT(execution_id, step) DO NOTHING`,
		w.ID, w.ExecutionID, w.Loop, w.Step, w.CaseID, w.EventKind, w.MatchJSON, w.ExpiresAt, w.CreatedAt, w.Circle)
	return err
}

// PendingWaiters returns unresolved, unexpired waiters for one event kind —
// the candidates an incoming event of that kind is matched against.
func (s *Store) PendingWaiters(eventKind string) ([]Waiter, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.query(`
SELECT `+waiterColumns+`
FROM waiters
WHERE event_kind = ? AND resolved_at IS NULL AND (expires_at IS NULL OR expires_at > ?)
ORDER BY created_at ASC`, eventKind, time.Now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Waiter
	for rows.Next() {
		w, err := scanWaiter(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// ResolveWaiter is a compare-and-set: it only ever resolves a waiter once, so
// two events matching the same waiter concurrently cannot both resume the run.
// The single UPDATE...WHERE is what makes that atomic — read-then-write would
// let both callers see "unresolved".
func (s *Store) ResolveWaiter(id, eventID, resultJSON string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	won, err := resolveWaiterTx(tx, id, eventID, resultJSON, time.Now())
	if err != nil || !won {
		return false, err
	}
	return true, tx.Commit()
}

// ResumeEventID names the run a resolved waiter wakes, as an event id: that
// run is owned by a loop trigger like any message's.
func ResumeEventID(waiterID string) string { return resumePrefix + waiterID }

// WaiterOfResume is the waiter whose run a ResumeEventID names.
func (s *Store) WaiterOfResume(eventID string) (Waiter, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	w, err := scanWaiter(s.queryRow(`SELECT `+waiterColumns+` FROM waiters WHERE id = ?`, strings.TrimPrefix(eventID, resumePrefix)))
	if err == sql.ErrNoRows {
		return Waiter{}, false, nil
	}
	return w, err == nil, err
}

// IsResumeEventID reports an id made by ResumeEventID.
func IsResumeEventID(id string) bool { return strings.HasPrefix(id, resumePrefix) }

const resumePrefix = "resume:"

// resolveWaiterTx resolves a waiter and records the run it wakes, together: a
// resolved waiter wakes nobody again, so without its trigger a restart before
// that run ended would lose the run.
func resolveWaiterTx(tx *Tx, id, eventID, resultJSON string, now time.Time) (bool, error) {
	res, err := tx.Exec(`
UPDATE waiters SET resolved_at = ?, result_json = ?, event_id = ? WHERE id = ? AND resolved_at IS NULL`,
		now, resultJSON, eventID, id)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	w, err := scanWaiter(tx.QueryRow(`SELECT `+waiterColumns+` FROM waiters WHERE id = ?`, id))
	if err != nil {
		return false, err
	}
	payload := map[string]any{}
	if err := json.Unmarshal([]byte(resultJSON), &payload); err != nil || payload == nil {
		payload = map[string]any{}
	}
	event := ResumeEventID(id)
	payload["event_id"], payload["event_kind"], payload["resumed"] = event, w.EventKind, true
	raw, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	// The run that parked may not have closed its own trigger yet. The woken
	// run carries on its execution, so a restart must not replay both.
	if _, err := tx.Exec(`UPDATE loop_triggers SET status = 'done', updated_at = ? WHERE loop_name = ? AND execution = ?`,
		now, w.Loop, w.ExecutionID); err != nil {
		return false, err
	}
	// One attempt is spent: the run that parked.
	_, err = tx.Exec(`
INSERT OR IGNORE INTO loop_triggers (`+loopTriggerColumns+`)
VALUES (?, ?, ?, ?, 'event', ?, 'pending', '', 0, 1, ?, ?, ?)`,
		LoopTriggerKey(w.Loop, event), w.Loop, event, "event:"+event, string(raw), now, now, w.ExecutionID)
	if err != nil {
		return false, err
	}
	return true, nameExecutionTx(tx, w.Loop)
}

// WaiterResult returns a step's result once its waiter has resolved. The bool
// is false both when the waiter does not exist yet and when it is still
// pending — Await treats both the same way: keep waiting.
func (s *Store) WaiterResult(executionID, step string) (string, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var resultJSON string
	var resolvedAt sql.NullTime
	err := s.queryRow(`
SELECT result_json, resolved_at FROM waiters WHERE execution_id = ? AND step = ?`,
		executionID, step).Scan(&resultJSON, &resolvedAt)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !resolvedAt.Valid {
		return "", false, nil
	}
	return resultJSON, true, nil
}

// ExpireWaiters resolves waiters past their deadline with a timeout result and
// returns exactly the ones it just expired. The UPDATE is guarded by
// resolved_at IS NULL, the same compare-and-set as ResolveWaiter, so a waiter
// already expired or resolved by another caller is not counted twice.
func (s *Store) ExpireWaiters(now time.Time) ([]Waiter, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`
SELECT `+waiterColumns+`
FROM waiters WHERE resolved_at IS NULL AND expires_at IS NOT NULL AND expires_at <= ?`, now)
	if err != nil {
		return nil, err
	}
	var out []Waiter
	for rows.Next() {
		w, err := scanWaiter(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}

	const timeoutResult = `{"timeout":true}`
	for i := range out {
		if _, err := resolveWaiterTx(tx, out[i].ID, "", timeoutResult, now); err != nil {
			return nil, err
		}
		t := now
		out[i].ResolvedAt = &t
		out[i].ResultJSON = timeoutResult
	}
	return out, tx.Commit()
}

// WaiterHeld is the circle of a wait that ended before anybody said whose the
// run is: it has its result and goes on once the operator says so.
const WaiterHeld = "held"

// UnclaimedWaiters are the waits of runs that do not say whose they are.
func (s *Store) UnclaimedWaiters() ([]Waiter, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT ` + waiterColumns + ` FROM waiters
WHERE circle = 'held' OR (circle = '' AND resolved_at IS NULL) ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Waiter
	for rows.Next() {
		w, err := scanWaiter(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// SetWaiterCircle changes whose a waiting run is, if it still says was.
func (s *Store) SetWaiterCircle(id, was, circle string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`UPDATE waiters SET circle = ? WHERE id = ? AND circle = ?`, circle, id, was)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
