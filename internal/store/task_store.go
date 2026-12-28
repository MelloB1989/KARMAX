package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Work the operator handed over.
//
// An agent turn answers and ends; a task outlives it. This is the difference
// between "I'll look into it" and something that is still being worked on
// tomorrow morning after two restarts.

// Task states. Only Done and Failed are terminal; Blocked is waiting on a
// person and comes back the moment they answer.
const (
	TaskOpen    = "open"
	TaskWorking = "working"
	TaskBlocked = "blocked"
	TaskDone    = "done"
	TaskFailed  = "failed"
)

// Long-run states. A detached script owns these, not the due-tasks poller
// above: Running/Paused/Cancelled never appear in DueTasks, so a paced send
// and the polling queue share a table without sharing a scheduler. Status is
// the whole control channel — a script re-reads it before each unit of work,
// idling on Paused and stopping cleanly on Cancelled.
const (
	TaskRunning   = "running"
	TaskPaused    = "paused"
	TaskCancelled = "cancelled"
)

// TaskDelegated is a background Claude Code delegation in flight. Its process
// dies with the daemon, so the row is what a restart resumes it from: the
// session id (SessionKey) it runs under, its input (Progress, as JSON), and
// whose request it serves (RequestID, ChannelID, Target). Owned by the
// delegation, never by the due-tasks poller.
const TaskDelegated = "delegated"

// Task is one piece of work owned until it is finished.
type Task struct {
	ID, AgentID, Title, Goal, Status string
	SessionKey, Workdir              string
	ChannelID, Target                string
	Progress, Reported, LastError    string
	Attempts                         int
	NextActionAt                     *time.Time
	CreatedAt, UpdatedAt             time.Time
	// RequestID is the request this task continues — the turn journal's
	// event_id for it — when it was taken over from a turn; empty for a
	// task created on its own. Its result is owed to that request's origin
	// (ChannelID and Target, or the app when they are empty).
	RequestID string
	// Context is the conversation the work needs: what the turn that took
	// the request knew. Written into the task's brief once.
	Context string
	// Circle is whom the turn that made the task answered, as internal/circle
	// writes it; empty with KARMAX_PEOPLE off, and on tasks from before.
	Circle string
	// Source is where the words of the task are from, as memory.AddTold writes
	// it; empty on tasks from before, which may be from anywhere.
	Source string
}

const taskColumns = `id, agent_id, title, goal, status, session_key, workdir, channel_id, target,
	progress, reported, last_error, attempts, next_action_at, created_at, updated_at,
	request_id, context, circle, source`

func scanTask(row rowScanner) (Task, error) {
	var t Task
	var next sql.NullTime
	if err := row.Scan(&t.ID, &t.AgentID, &t.Title, &t.Goal, &t.Status, &t.SessionKey,
		&t.Workdir, &t.ChannelID, &t.Target, &t.Progress, &t.Reported, &t.LastError,
		&t.Attempts, &next, &t.CreatedAt, &t.UpdatedAt, &t.RequestID, &t.Context, &t.Circle, &t.Source); err != nil {
		return Task{}, err
	}
	if next.Valid {
		n := next.Time
		t.NextActionAt = &n
	}
	t.Source = openSource(t.Source, t.Progress)
	return t, nil
}

// sealSource is source as the column has it: after a hash of the progress it was
// written with. An older version writes progress and leaves source alone.
func sealSource(source, progress string) string {
	if source == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(progress))
	return hex.EncodeToString(sum[:8]) + " " + source
}

// openSource is the source that sealSource sealed, "" (from anywhere) when it
// was not written with this progress.
func openSource(sealed, progress string) string {
	_, source, _ := strings.Cut(sealed, " ")
	if sealSource(source, progress) != sealed {
		return ""
	}
	return source
}

// CreateTask records work to be owned. Due immediately unless told otherwise,
// because the common case is the operator asking for something now.
func (s *Store) CreateTask(t Task) (Task, error) {
	t = prepareTask(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.exec(insertTaskSQL, taskArgs(t)...); err != nil {
		return Task{}, err
	}
	return t, nil
}

// TaskSessionKey is the session a task has to itself.
func TaskSessionKey(id string) string { return "task:" + id }

// prepareTask fills what a new task is given by default.
func prepareTask(t Task) Task {
	if t.ID == "" {
		t.ID = uuid.New().String()
	}
	if t.Status == "" {
		t.Status = TaskOpen
	}
	if strings.TrimSpace(t.Title) == "" {
		t.Title = firstLineOf(t.Goal, 120)
	}
	if t.SessionKey == "" {
		t.SessionKey = TaskSessionKey(t.ID)
	}
	now := time.Now()
	t.CreatedAt, t.UpdatedAt = now, now
	return t
}

const insertTaskSQL = `
INSERT INTO tasks (` + taskColumns + `)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

func taskArgs(t Task) []any {
	return []any{t.ID, t.AgentID, t.Title, t.Goal, t.Status, t.SessionKey, t.Workdir,
		t.ChannelID, t.Target, t.Progress, t.Reported, t.LastError,
		t.Attempts, t.NextActionAt, t.CreatedAt, t.UpdatedAt, t.RequestID, t.Context, t.Circle, sealSource(t.Source, t.Progress)}
}

// DueTasks returns work that should be picked up now, oldest first.
//
// Bounded by the caller: a hundred tasks coming due together must not become a
// hundred model calls in one tick.
func (s *Store) DueTasks(now time.Time, limit int) ([]Task, error) {
	if limit <= 0 {
		limit = 5
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.query(`
SELECT `+taskColumns+` FROM tasks
WHERE status IN ('open', 'working')
  AND (next_action_at IS NULL OR next_action_at <= ?)
ORDER BY created_at ASC LIMIT ?`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListTasks returns tasks, newest activity first. An empty status means all of
// them; "live" means everything not yet finished.
func (s *Store) ListTasks(status string, limit int) ([]Task, error) {
	if limit <= 0 {
		limit = 50
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	q := `SELECT ` + taskColumns + ` FROM tasks`
	var args []any
	switch {
	case status == "live":
		q += ` WHERE status IN ('open', 'working', 'blocked')`
	case status != "":
		q += ` WHERE status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY updated_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetTask reads one task.
func (s *Store) GetTask(id string) (Task, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, err := scanTask(s.queryRow(`SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return Task{}, false, nil
	}
	if err != nil {
		return Task{}, false, err
	}
	return t, true, nil
}

// TaskUpdate is one round's outcome.
type TaskUpdate struct {
	Status   string
	Progress string
	// Source is where the words of Progress are from, with the task's others
	// (memory.AddTold). A Progress without one makes the task's words be from
	// anywhere; empty without a Progress keeps what was there.
	Source       string
	LastError    string
	NextActionAt *time.Time
	// Reported is what the operator has now been told. Left empty it keeps
	// whatever was there, so a silent round does not erase the record of the
	// last thing they heard.
	Reported string
	// BumpAttempt counts a round that ran, which is what stops a task that
	// cannot make progress from running forever.
	BumpAttempt bool
	// KeepLastError leaves last_error untouched instead of the default
	// write-through (see UpdateTask). A full round-based update wants the
	// opposite — a round that ran and produced no error must clear the one
	// the round before it left — but a field-level write like
	// SetTaskProgress must not silently erase an error a previous round
	// recorded just because this call has nothing to say about it.
	KeepLastError bool
	// KeepNextActionAt leaves next_action_at untouched, for the same reason:
	// a progress ping or a status flip must not cancel a scheduled retry it
	// knows nothing about.
	KeepNextActionAt bool
}

// UpdateTask records a round's outcome.
func (s *Store) UpdateTask(id string, u TaskUpdate) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.withProgress(id, &u); err != nil {
		return err
	}
	q, args := updateTaskSQL(id, u)
	_, err := s.exec(q, args...)
	return err
}

// withProgress gives an update that names only a source the progress it is
// sealed with, which stays. s.mu is held.
func (s *Store) withProgress(id string, u *TaskUpdate) error {
	if u.Source == "" || u.Progress != "" {
		return nil
	}
	err := s.queryRow(`SELECT progress FROM tasks WHERE id = ?`, id).Scan(&u.Progress)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

// updateTaskSQL is UpdateTask's statement.
func updateTaskSQL(id string, u TaskUpdate) (string, []any) {
	sets := []string{"updated_at = ?"}
	args := []any{time.Now()}
	if u.Status != "" {
		sets = append(sets, "status = ?")
		args = append(args, u.Status)
	}
	if u.Progress != "" {
		sets = append(sets, "progress = ?")
		args = append(args, u.Progress)
		sets = append(sets, "source = ?")
		args = append(args, sealSource(u.Source, u.Progress))
	} else if u.Source != "" { // the task has no progress yet (withProgress)
		sets = append(sets, "source = ?")
		args = append(args, sealSource(u.Source, ""))
	}
	if u.Reported != "" {
		sets = append(sets, "reported = ?")
		args = append(args, u.Reported)
	}
	// Written even when empty: a round that succeeded must clear the error the
	// previous one left, or a finished task carries a stale failure forever.
	// A caller writing only one field (KeepLastError) opts out, because for
	// it "empty" means "I have nothing to say," not "there is no error."
	if !u.KeepLastError {
		sets = append(sets, "last_error = ?")
		args = append(args, u.LastError)
	}

	if !u.KeepNextActionAt {
		sets = append(sets, "next_action_at = ?")
		args = append(args, u.NextActionAt)
	}

	if u.BumpAttempt {
		sets = append(sets, "attempts = attempts + 1")
	}
	args = append(args, id)
	return `UPDATE tasks SET ` + strings.Join(sets, ", ") + ` WHERE id = ?`, args
}

// TaskProgress is a long run's ledger, JSON-encoded into the progress column.
// Attempted counts a send tried, Sent one that succeeded — a script writes
// Attempted before the request and Sent after it, so a crash between the two
// is visible on resume rather than silently retried or silently skipped.
type TaskProgress struct {
	Sent      int       `json:"sent"`
	Attempted int       `json:"attempted"`
	Total     int       `json:"total"`
	LastAt    time.Time `json:"last_at"`
}

// EncodeProgress renders progress the way the TEXT column holds it.
func EncodeProgress(p TaskProgress) string {
	b, _ := json.Marshal(p)
	return string(b)
}

// DecodeProgress reads a task's progress column back into TaskProgress. A
// task that has not reported yet has an empty column, which decodes to the
// zero value rather than an error.
func DecodeProgress(raw string) (TaskProgress, error) {
	var p TaskProgress
	if strings.TrimSpace(raw) == "" {
		return p, nil
	}
	err := json.Unmarshal([]byte(raw), &p)
	return p, err
}

// SetTaskProgress records one round's progress. Built on UpdateTask, so it
// touches only the progress column (plus updated_at) — status, last_error
// and next_action_at are whatever the task already had.
func (s *Store) SetTaskProgress(id string, p TaskProgress) error {
	t, _, err := s.GetTask(id)
	if err != nil {
		return err
	}
	return s.UpdateTask(id, TaskUpdate{
		Source:   t.Source, // counts and a time are nobody's words
		Progress: EncodeProgress(p), KeepLastError: true, KeepNextActionAt: true,
	})
}

// SetTaskStatus flips the control channel — status alone. Also built on
// UpdateTask, which leaves progress untouched when TaskUpdate.Progress is
// empty: this is what makes cancelling safe. A cancelled run's ledger must
// survive it, or a later resume has no record of who was already messaged
// and risks sending twice.
func (s *Store) SetTaskStatus(id, status string) error {
	return s.UpdateTask(id, TaskUpdate{Status: status, KeepLastError: true, KeepNextActionAt: true})
}

// ReleaseStuckTasks brings back tasks left mid-round when the daemon died.
//
// A task marked working with its next action already long past is not being
// worked on — the process that was working on it is gone. Without this it sits
// there looking busy and is never picked up again.
func (s *Store) ReleaseStuckTasks(stuckSince time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`
UPDATE tasks SET next_action_at = NULL, updated_at = ?
WHERE status = 'working' AND updated_at < ?`, time.Now(), stuckSince)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// SetTaskCircle says whose a task is that does not say so yet; found is false
// when there is no such task.
func (s *Store) SetTaskCircle(id, circle string) (found bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`UPDATE tasks SET circle = ? WHERE id = ? AND circle = ''`, circle, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PruneTasks drops finished tasks older than a cutoff. Failed ones survive, so
// something that never got done stays visible rather than ageing quietly out.
func (s *Store) PruneTasks(before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`DELETE FROM tasks WHERE updated_at < ? AND status = 'done'`, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func firstLineOf(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}
