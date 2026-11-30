package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// StoredDeviceAction is an action the phone app performs on-device (e.g. create
// a Calendar event or a Reminder via EventKit), enqueued by KARMAX.
type StoredDeviceAction struct {
	ID        string
	AgentID   string
	Kind      string // calendar_event | reminder
	Payload   string // JSON spec
	Status    string // pending | done | failed
	Result    string
	CreatedAt time.Time
	DoneAt    *time.Time
}

func (s *Store) CreateDeviceAction(a StoredDeviceAction) error {
	if a.Status == "" {
		a.Status = "pending"
	}
	_, err := s.exec(
		`INSERT INTO device_actions (id, agent_id, kind, payload, status) VALUES (?, ?, ?, ?, ?)`,
		a.ID, a.AgentID, a.Kind, a.Payload, a.Status,
	)
	return err
}

func (s *Store) ListDeviceActions(status string, limit int) ([]StoredDeviceAction, error) {
	if limit <= 0 {
		limit = 50
	}
	const cols = `id, agent_id, kind, payload, status, COALESCE(result,''), created_at, done_at`
	var (
		rows *sql.Rows
		err  error
	)
	if status != "" {
		rows, err = s.query(`SELECT `+cols+` FROM device_actions WHERE status = ? ORDER BY created_at DESC LIMIT ?`, status, limit)
	} else {
		rows, err = s.query(`SELECT `+cols+` FROM device_actions ORDER BY created_at DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []StoredDeviceAction
	for rows.Next() {
		var a StoredDeviceAction
		var done sql.NullTime
		if err := rows.Scan(&a.ID, &a.AgentID, &a.Kind, &a.Payload, &a.Status, &a.Result, &a.CreatedAt, &done); err != nil {
			return nil, err
		}
		if done.Valid {
			t := done.Time
			a.DoneAt = &t
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ErrDeviceActionNotPending is a completion for an action that is not
// waiting to be done — already done, failed or expired, or unknown.
var ErrDeviceActionNotPending = errors.New("device action is not pending")

// CompleteDeviceAction records a phone's result for a pending action. The
// only moves are pending -> done and pending -> failed: nothing sets an
// action back to pending, or rewrites one already settled.
func (s *Store) CompleteDeviceAction(id, status, result string) error {
	if status != "done" && status != "failed" {
		return fmt.Errorf("status must be done or failed, not %q", status)
	}
	if len(result) > 4000 {
		result = result[:4000]
	}
	res, err := s.exec(
		`UPDATE device_actions SET status = ?, result = ?, done_at = ? WHERE id = ? AND status = 'pending'`,
		status, result, time.Now(), id,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrDeviceActionNotPending
	}
	return nil
}

// ExpireDeviceActions marks pending actions queued before olderThan as
// expired instead of letting them run. An action is a request made in a
// moment — "add this to my calendar" — and a phone that was away for weeks
// must not carry out a backlog of them all at once when it reconnects.
func (s *Store) ExpireDeviceActions(olderThan time.Time) (int64, error) {
	res, err := s.exec(
		`UPDATE device_actions SET status = 'expired', result = 'expired: not picked up in time', done_at = ?
		 WHERE status = 'pending' AND created_at < ?`,
		time.Now(), olderThan,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PendingDeviceActions returns up to limit pending actions, oldest first, so
// a phone works through its queue in the order KARMAX made the requests.
func (s *Store) PendingDeviceActions(limit int) ([]StoredDeviceAction, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.query(
		`SELECT id, agent_id, kind, payload, status, COALESCE(result,''), created_at, done_at
		 FROM device_actions WHERE status = 'pending' ORDER BY created_at ASC, id ASC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredDeviceAction
	for rows.Next() {
		var a StoredDeviceAction
		var done sql.NullTime
		if err := rows.Scan(&a.ID, &a.AgentID, &a.Kind, &a.Payload, &a.Status, &a.Result, &a.CreatedAt, &done); err != nil {
			return nil, err
		}
		if done.Valid {
			t := done.Time
			a.DoneAt = &t
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
