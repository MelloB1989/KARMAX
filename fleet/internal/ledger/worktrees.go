package ledger

import (
	"database/sql"
	"time"
)

// worktreesSchema: the worktrees each task made or reported, and what became
// of each once the task ended (daemon/worktrees.go). A row still open has no
// removed; state is rescue_pending while its work cannot be pushed.
const worktreesSchema = `
CREATE TABLE IF NOT EXISTS task_worktrees (
  task TEXT NOT NULL, agent TEXT NOT NULL, path TEXT NOT NULL, branch TEXT, created INTEGER,
  recorded INTEGER NOT NULL, n INTEGER NOT NULL, removed INTEGER, rescued_ref TEXT,
  state TEXT, pending_since INTEGER, why TEXT, told INTEGER, rescue_key TEXT,
  PRIMARY KEY (task, path));
CREATE INDEX IF NOT EXISTS task_worktrees_open ON task_worktrees(agent, removed);
`

// A row's state: open while its task is (parked, rotated: known, never
// removed); rescue_pending while its rescue cannot be pushed; left once its
// worktree is in use again, for the daily pass to find when stale;
// pending_review when a rescue left something out, for you to look at, until
// you release it; released once you did, its worktree left where it is.
const (
	WorktreeOpen          = "open"
	WorktreeRescuePending = "rescue_pending"
	WorktreeLeft          = "left"
	WorktreePendingReview = "pending_review"
	WorktreeReleased      = "released"
)

// TaskWorktree is one worktree of a task.
type TaskWorktree struct {
	Task    string    `json:"task"`
	Agent   string    `json:"agent"` // the worker: agent-03, agent-03:2
	Path    string    `json:"path"`
	Branch  string    `json:"branch,omitempty"`
	Created time.Time `json:"created,omitzero"`
	// Recorded is when the task's session was archived and the row made.
	Recorded time.Time `json:"recorded"`
	// N numbers the task's worktrees from 1: its rescue ref is
	// refs/fleet/rescue/<task>/<n>.
	N            int       `json:"n"`
	Removed      time.Time `json:"removed,omitzero"`
	RescuedRef   string    `json:"rescued_ref,omitempty"`
	State        string    `json:"state,omitempty"`
	PendingSince time.Time `json:"pending_since,omitzero"`
	Why          string    `json:"why,omitempty"`
	Told         bool      `json:"told,omitempty"`
	// RescueKey is what the worktree held at its last rescue (HEAD and
	// tree): unchanged, it is not pushed again.
	RescueKey string `json:"rescue_key,omitempty"`
}

// AddTaskWorktree records a worktree of a task, numbered after the task's
// others, in w.State ("" or open), and reports whether it is new. A row
// already there is left as it is, but an open one its task has ended.
func (db *DB) AddTaskWorktree(w TaskWorktree) (bool, error) {
	res, err := db.sql.Exec(`INSERT INTO task_worktrees(task, agent, path, branch, created, recorded, n, state)
		VALUES(?,?,?,?,?,?, (SELECT COUNT(*)+1 FROM task_worktrees WHERE task=?), ?)
		ON CONFLICT(task, path) DO UPDATE SET state=NULL, recorded=excluded.recorded
		WHERE task_worktrees.state='open' AND task_worktrees.removed IS NULL AND excluded.state IS NULL`,
		w.Task, w.Agent, w.Path, nullStr(w.Branch), unix(w.Created), w.Recorded.Unix(), w.Task, nullStr(w.State))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// TaskWorktrees lists a task's worktrees, in the order they were recorded.
func (db *DB) TaskWorktrees(task string) ([]TaskWorktree, error) {
	return db.queryWorktrees(`WHERE task=? ORDER BY n`, task)
}

// PendingWorktrees lists the worktrees still to remove, of one worker's tasks
// ("" is every worker's), oldest first: not removed, not open, left or for
// review.
func (db *DB) PendingWorktrees(agent string) ([]TaskWorktree, error) {
	return db.queryWorktrees(`WHERE removed IS NULL AND COALESCE(state,'') NOT IN ('open','left','pending_review') AND (?='' OR agent=?)
		ORDER BY recorded, task, n`, agent, agent)
}

// HeldWorktrees lists the rows still open that nothing retries: open, left
// or for review.
func (db *DB) HeldWorktrees() ([]TaskWorktree, error) {
	return db.queryWorktrees(`WHERE removed IS NULL AND state IN ('open','left','pending_review') ORDER BY recorded, task, n`)
}

// OpenTaskWorktrees lists a task's rows still open, in the order recorded.
func (db *DB) OpenTaskWorktrees(task string) ([]TaskWorktree, error) {
	return db.queryWorktrees(`WHERE task=? AND removed IS NULL ORDER BY n`, task)
}

// TaskWorktreesEnded marks a task's open rows as its: to go, now it ended.
func (db *DB) TaskWorktreesEnded(task string) error {
	_, err := db.sql.Exec(`UPDATE task_worktrees SET state=NULL WHERE task=? AND state='open' AND removed IS NULL`, task)
	return err
}

// WorktreeReleased closes a row you released: its worktree, if any, stays
// where it is, and is no task's.
func (db *DB) WorktreeReleased(task, path, why string, at time.Time) error {
	_, err := db.sql.Exec(`UPDATE task_worktrees SET removed=?, state=?, why=? WHERE task=? AND path=? AND removed IS NULL`,
		at.Unix(), WorktreeReleased, nullStr(why), task, path)
	return err
}

// WorktreeAt is the newest row for a worktree's path still there, if any.
func (db *DB) WorktreeAt(path string) (*TaskWorktree, error) {
	ws, err := db.queryWorktrees(`WHERE path=? AND removed IS NULL ORDER BY recorded DESC LIMIT 1`, path)
	if err != nil || len(ws) == 0 {
		return nil, err
	}
	return &ws[0], nil
}

func (db *DB) queryWorktrees(where string, args ...any) ([]TaskWorktree, error) {
	rows, err := db.sql.Query(`SELECT task, agent, path, COALESCE(branch,''), created, recorded, n, removed,
		COALESCE(rescued_ref,''), COALESCE(state,''), pending_since, COALESCE(why,''), COALESCE(told,0),
		COALESCE(rescue_key,'') FROM task_worktrees `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskWorktree{}
	for rows.Next() {
		var w TaskWorktree
		var cr, rm, ps sql.NullInt64
		var rec int64
		if err := rows.Scan(&w.Task, &w.Agent, &w.Path, &w.Branch, &cr, &rec, &w.N, &rm, &w.RescuedRef, &w.State, &ps, &w.Why, &w.Told, &w.RescueKey); err != nil {
			return nil, err
		}
		w.Created, w.Removed, w.PendingSince = fromUnix(cr), fromUnix(rm), fromUnix(ps)
		w.Recorded = time.Unix(rec, 0).UTC()
		out = append(out, w)
	}
	return out, rows.Err()
}

// WorktreeRemoved records that a task's worktree is gone; ref is where its
// work was rescued to, if it had any found nowhere else.
func (db *DB) WorktreeRemoved(task, path, ref, why string, at time.Time) error {
	_, err := db.sql.Exec(`UPDATE task_worktrees SET removed=?, rescued_ref=COALESCE(?, rescued_ref), state=NULL, why=?
		WHERE task=? AND path=?`, at.Unix(), nullStr(ref), nullStr(why), task, path)
	return err
}

// WorktreeRescued records where a worktree's work was rescued to, and what it
// held then, before anything of it is removed.
func (db *DB) WorktreeRescued(task, path, ref, key string) error {
	_, err := db.sql.Exec(`UPDATE task_worktrees SET rescued_ref=?, rescue_key=COALESCE(?, rescue_key) WHERE task=? AND path=?`,
		ref, nullStr(key), task, path)
	return err
}

// WorktreePending records that a worktree's rescue could not be pushed; it
// stays, and is tried again. The first failure's time is kept.
func (db *DB) WorktreePending(task, path, why string, at time.Time) error {
	_, err := db.sql.Exec(`UPDATE task_worktrees SET state=?, pending_since=COALESCE(pending_since, ?), why=?
		WHERE task=? AND path=?`, WorktreeRescuePending, at.Unix(), nullStr(why), task, path)
	return err
}

// WorktreeLeave records that a worktree is in use again: no longer removed
// when its task ends.
func (db *DB) WorktreeLeave(task, path, why string) error {
	_, err := db.sql.Exec(`UPDATE task_worktrees SET state=?, why=? WHERE task=? AND path=?`, WorktreeLeft, nullStr(why), task, path)
	return err
}

// WorktreeReview records that a worktree's rescue left something out: it
// stays for you to look at, and is not tried again; ref is what was rescued
// ("" keeps the last), key what it held then.
func (db *DB) WorktreeReview(task, path, ref, why, key string) error {
	_, err := db.sql.Exec(`UPDATE task_worktrees SET state=?, rescued_ref=COALESCE(?, rescued_ref), why=?,
		rescue_key=COALESCE(?, rescue_key) WHERE task=? AND path=?`,
		WorktreePendingReview, nullStr(ref), nullStr(why), nullStr(key), task, path)
	return err
}

// WorktreeTold records that you were told a worktree's rescue keeps failing,
// and reports whether this is the first time.
func (db *DB) WorktreeTold(task, path string) (bool, error) {
	res, err := db.sql.Exec(`UPDATE task_worktrees SET told=1 WHERE task=? AND path=? AND COALESCE(told,0)=0`, task, path)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
