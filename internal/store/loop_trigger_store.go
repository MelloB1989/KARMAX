package store

import (
	"database/sql"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Loop triggers: the event a loop was woken by, owned until its run ends.
//
// The loop subscriber used to start the run in a goroutine and return, so the
// bus moved past the event at once; a busy loop queued it in memory. A crash
// in the run — or while it waited, or in the second or two before a workflow
// handed its message to the full agent — lost the message for good, and a
// resumed run came back with no trigger at all. Now the event is a row before
// the subscriber returns, and stays open until its run is over.

// Loop trigger states.
const (
	LoopTriggerPending = "pending" // recorded, not started
	LoopTriggerQueued  = "queued"  // waiting for the loop to be free
	LoopTriggerRunning = "running" // a run is working on it
	LoopTriggerRetry   = "retry"   // its run failed; the loop's retry replays it
	LoopTriggerDone    = "done"    // its run ended, or nothing is left to do
)

// LoopTrigger is one event one loop was triggered by.
type LoopTrigger struct {
	Key, Loop, EventID, Conversation, Kind, Payload string
	Status                                          string
	// Owner is the request the run handed the message to (a workflow's ask):
	// while that request exists, it — not a replay — answers the message.
	Owner string
	// Acted: the run already sent, called or posted something. A replay
	// would re-compose and send again, so it is not replayed.
	Acted bool
	// Asked: Acted because a question that can act was put for the run, and
	// what it did is not known yet.
	Asked    bool
	Attempts int
	// Execution is what the finished steps of its runs are kept under.
	Execution            string
	CreatedAt, UpdatedAt time.Time
}

// LoopTriggerKey is a trigger's row key: one per loop per event. (Not a NUL
// separator: Postgres refuses NUL in text.)
func LoopTriggerKey(loop, eventID string) string { return loop + "|" + eventID }

const loopTriggerColumns = `trigger_key, loop_name, event_id, conversation, kind, payload, status, owner,
	acted, attempts, created_at, updated_at, execution`

func scanLoopTrigger(r rowScanner) (LoopTrigger, error) {
	var t LoopTrigger
	var acted int
	err := r.Scan(&t.Key, &t.Loop, &t.EventID, &t.Conversation, &t.Kind, &t.Payload, &t.Status, &t.Owner,
		&acted, &t.Attempts, &t.CreatedAt, &t.UpdatedAt, &t.Execution)
	t.Acted, t.Asked = acted != 0, acted == triggerAsked
	return t, err
}

// RecordLoopTrigger writes a trigger as pending. created is false when the
// event was already recorded for that loop — a redelivery.
func (s *Store) RecordLoopTrigger(t LoopTrigger) (created bool, err error) {
	if t.Key == "" {
		t.Key = LoopTriggerKey(t.Loop, t.EventID)
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`
INSERT OR IGNORE INTO loop_triggers (`+loopTriggerColumns+`)
VALUES (?, ?, ?, ?, ?, ?, 'pending', '', 0, 0, ?, ?, '')`,
		t.Key, t.Loop, t.EventID, t.Conversation, t.Kind, t.Payload, now, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SetLoopTriggerStatus moves a trigger along; attempt counts a run starting.
// A trigger never leaves done: a run that lost its loop to another process may
// end after that process answered the trigger, and must not open it again.
func (s *Store) SetLoopTriggerStatus(key, status string, attempt bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := `UPDATE loop_triggers SET status = ?, updated_at = ?`
	if attempt {
		q += `, attempts = attempts + 1`
	}
	_, err := s.exec(q+` WHERE trigger_key = ? AND status <> 'done'`, status, time.Now(), key)
	return err
}

// BeginLoopTrigger claims a trigger for its given attempt and marks it running.
// begun is false when the trigger is done, or when this attempt or a later one
// has already begun: the caller held an old copy and must not run it. It
// returns the execution the row's runs share, which is the given one when the
// row has none yet, and "" when there is no such row.
func (s *Store) BeginLoopTrigger(key string, attempt int, execution string) (shared string, begun bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	shared, begun, err = beginTriggerTx(tx, key, attempt, execution)
	if err != nil || !begun {
		return "", false, err
	}
	return shared, true, tx.Commit()
}

func beginTriggerTx(tx *Tx, key string, attempt int, execution string) (shared string, begun bool, err error) {
	t, err := scanLoopTrigger(tx.QueryRow(`SELECT `+loopTriggerColumns+` FROM loop_triggers WHERE trigger_key = ?`, key))
	if err == sql.ErrNoRows {
		return "", true, nil
	}
	if err != nil {
		return "", false, err
	}
	if t.Status == LoopTriggerDone || t.Attempts >= attempt {
		return "", false, nil
	}
	if t.Execution != "" {
		execution = t.Execution
	} else if execution == "" && t.Attempts > 0 {
		if execution, err = unnamedExecutionTx(tx, t); err != nil {
			return "", false, err
		}
	}
	if execution == "" {
		execution = uuid.New().String()
	}
	// Checked again as it is written: another process may have begun or closed
	// the trigger since the read above.
	res, err := tx.Exec(`UPDATE loop_triggers SET status = ?, attempts = attempts + 1, execution = ?, updated_at = ?
WHERE trigger_key = ? AND status <> 'done' AND attempts < ?`,
		LoopTriggerRunning, execution, time.Now(), key, attempt)
	if err != nil {
		return "", false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return "", false, err
	}
	return execution, true, nameExecutionTx(tx, t.Loop)
}

// unnamedExecutionTx is the execution of a trigger a release from before rows
// kept their own began: the loop's, when it is no other trigger's and no later
// message of the loop was begun by that release too, for the last to begin is
// the one the loop's names.
func unnamedExecutionTx(tx *Tx, t LoopTrigger) (string, error) {
	id, free, err := loopExecutionTx(tx, t.Loop)
	if err != nil || !free {
		return "", err
	}
	var later int
	err = tx.QueryRow(`SELECT COUNT(*) FROM loop_triggers
WHERE loop_name = ? AND trigger_key <> ? AND status <> 'done' AND attempts > 0 AND execution = '' AND created_at > ?`,
		t.Loop, t.Key, t.CreatedAt).Scan(&later)
	if err != nil || later > 0 {
		return "", err
	}
	return id, nil
}

// loopExecutionTx is the execution loop_state names, and whether it is no
// trigger's: a run no message triggered began it, or an older release did.
func loopExecutionTx(tx *Tx, loop string) (id string, free bool, err error) {
	var got sql.NullString
	if err := tx.QueryRow(`SELECT execution_id FROM loop_state WHERE loop = ?`, loop).Scan(&got); err != nil && err != sql.ErrNoRows {
		return "", false, err
	}
	if got.String == "" {
		return "", false, nil
	}
	var owned int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM loop_triggers WHERE loop_name = ? AND execution = ?`, loop, got.String).Scan(&owned); err != nil {
		return "", false, err
	}
	return got.String, owned == 0, nil
}

// nameExecutionTx keeps loop_state naming the execution of the loop's oldest
// message still under way. This release reads it from the message's own row;
// the one before knows only loop_state, and repeats finished steps without it.
// The execution of a run no message triggered stays: it has no other place.
func nameExecutionTx(tx *Tx, loop string) error {
	if _, free, err := loopExecutionTx(tx, loop); err != nil || free {
		return err
	}
	var id string
	err := tx.QueryRow(`SELECT execution FROM loop_triggers
WHERE loop_name = ? AND status <> 'done' AND attempts > 0 AND execution <> '' ORDER BY created_at, trigger_key LIMIT 1`, loop).Scan(&id)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	return setExecutionTx(tx, loop, id)
}

func setExecutionTx(tx *Tx, loop, id string) error {
	_, err := tx.Exec(`
INSERT INTO loop_state (loop, execution_id) VALUES (?, ?)
ON CONFLICT(loop) DO UPDATE SET execution_id = excluded.execution_id`, loop, id)
	return err
}

// QueueLoopTrigger marks a trigger as waiting for its loop to run the given
// attempt, unless that attempt has begun meanwhile: whoever queues it notes so
// afterwards, and by then the loop may have taken it, and be done with it or
// have failed. A row that said "queued" again would be run once more at the
// next start, or be missed by its own retry.
func (s *Store) QueueLoopTrigger(key string, attempt int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE loop_triggers SET status = ?, updated_at = ? WHERE trigger_key = ? AND status <> ? AND attempts < ?`,
		LoopTriggerQueued, time.Now(), key, LoopTriggerDone, attempt)
	return err
}

// MarkLoopTriggerActed records that the trigger's run has put something in
// front of another person.
func (s *Store) MarkLoopTriggerActed(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE loop_triggers SET acted = 1, updated_at = ? WHERE trigger_key = ?`, time.Now(), key)
	return err
}

// triggerAsked is the acted of a trigger whose run is waiting for an answer.
const triggerAsked = 2

// AskForLoopTrigger counts a trigger as acted while a question is put for its
// run. A run that already acted stays so.
func (s *Store) AskForLoopTrigger(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE loop_triggers SET acted = ?, updated_at = ? WHERE trigger_key = ? AND acted = 0`, triggerAsked, time.Now(), key)
	return err
}

// AnsweredLoopTrigger ends AskForLoopTrigger for a question that did nothing.
func (s *Store) AnsweredLoopTrigger(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE loop_triggers SET acted = 0, updated_at = ? WHERE trigger_key = ? AND acted = ?`, time.Now(), key, triggerAsked)
	return err
}

// SetLoopTriggerOwner records the request the trigger's message was handed to.
func (s *Store) SetLoopTriggerOwner(key, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE loop_triggers SET owner = ?, updated_at = ? WHERE trigger_key = ?`, owner, time.Now(), key)
	return err
}

// GetLoopTrigger reads one trigger.
func (s *Store) GetLoopTrigger(key string) (LoopTrigger, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, err := scanLoopTrigger(s.queryRow(`SELECT `+loopTriggerColumns+` FROM loop_triggers WHERE trigger_key = ?`, key))
	if err == sql.ErrNoRows {
		return LoopTrigger{}, false, nil
	}
	if err != nil {
		return LoopTrigger{}, false, err
	}
	return t, true, nil
}

// OpenLoopTriggers are a loop's ("" for every loop) triggers not yet done,
// oldest first — limited to the given states when any are named.
func (s *Store) OpenLoopTriggers(loop string, statuses ...string) ([]LoopTrigger, error) {
	if len(statuses) == 0 {
		statuses = []string{LoopTriggerPending, LoopTriggerQueued, LoopTriggerRunning, LoopTriggerRetry}
	}
	q := `SELECT ` + loopTriggerColumns + ` FROM loop_triggers WHERE status IN (?` +
		strings.Repeat(", ?", len(statuses)-1) + `)`
	args := make([]any, 0, len(statuses)+1)
	for _, st := range statuses {
		args = append(args, st)
	}
	if loop != "" {
		q += ` AND loop_name = ?`
		args = append(args, loop)
	}
	q += ` ORDER BY created_at ASC`
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LoopTrigger
	for rows.Next() {
		t, err := scanLoopTrigger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SupersedeLoopTriggers closes a loop's waiting triggers in one conversation
// recorded at or before upTo: a pass over that conversation read its whole
// thread, so it answered them too. The old shared key names no conversation,
// so it closes nothing.
func (s *Store) SupersedeLoopTriggers(loop, conversation string, upTo time.Time) (int64, error) {
	if conversation == "" || SharedConversationKey(conversation) {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`
UPDATE loop_triggers SET status = 'done', updated_at = ?
WHERE loop_name = ? AND conversation = ? AND created_at <= ? AND status IN ('pending', 'queued', 'retry')`,
		time.Now(), loop, conversation, upTo)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// SharedConversationKey reports a key recorded when every event without a chat
// id shared one per trigger kind ("kind:event").
func SharedConversationKey(conversation string) bool {
	return strings.HasPrefix(conversation, "kind:")
}

// LoopTriggersSince are every loop's triggers recorded at or after since,
// oldest first, whatever their state.
func (s *Store) LoopTriggersSince(since time.Time) ([]LoopTrigger, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT `+loopTriggerColumns+` FROM loop_triggers WHERE created_at >= ? ORDER BY created_at ASC`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LoopTrigger
	for rows.Next() {
		t, err := scanLoopTrigger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// PruneLoopTriggers drops finished triggers older than a cutoff.
func (s *Store) PruneLoopTriggers(before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`DELETE FROM loop_triggers WHERE status = 'done' AND updated_at < ?`, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
