package ledger

import (
	"database/sql"
	"sync"
	"time"
)

// worktreesSchema: the worktrees each task made or reported, and what became
// of each once the task ended (daemon/worktrees.go). A row whose worktree is
// still there has no removed; state is rescue_pending while its work cannot
// be pushed.
const worktreesSchema = `
CREATE TABLE IF NOT EXISTS task_worktrees (
  task TEXT NOT NULL, agent TEXT NOT NULL, path TEXT NOT NULL, branch TEXT, created INTEGER,
  recorded INTEGER NOT NULL, n INTEGER NOT NULL, removed INTEGER, rescued_ref TEXT,
  state TEXT, pending_since INTEGER, why TEXT, told INTEGER,
  PRIMARY KEY (task, path));
CREATE INDEX IF NOT EXISTS task_worktrees_open ON task_worktrees(agent, removed);
`

// A row's state: rescue_pending while its rescue cannot be pushed; left once
// its worktree is in use again, for the daily pass to find when stale.
const (
	WorktreeRescuePending = "rescue_pending"
	WorktreeLeft          = "left"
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
}

// The schema is made the first time a DB uses it.
var worktreesReady sync.Map // *DB → error

func (db *DB) worktrees() error {
	if err, ok := worktreesReady.Load(db); ok {
		return errOrNil(err)
	}
	_, err := db.sql.Exec(worktreesSchema)
	if err == nil {
		worktreesReady.Store(db, nil)
	}
	return err
}

func errOrNil(v any) error {
	if v == nil {
		return nil
	}
	return v.(error)
}

// AddTaskWorktree records a worktree of a task, numbered after the task's
// others, and reports whether it is new. A row already there is left as it is.
func (db *DB) AddTaskWorktree(w TaskWorktree) (bool, error) {
	if err := db.worktrees(); err != nil {
		return false, err
	}
	res, err := db.sql.Exec(`INSERT OR IGNORE INTO task_worktrees(task, agent, path, branch, created, recorded, n)
		VALUES(?,?,?,?,?,?, (SELECT COUNT(*)+1 FROM task_worktrees WHERE task=?))`,
		w.Task, w.Agent, w.Path, nullStr(w.Branch), unix(w.Created), w.Recorded.Unix(), w.Task)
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
// ("" is every worker's), oldest first: not removed, not left.
func (db *DB) PendingWorktrees(agent string) ([]TaskWorktree, error) {
	return db.queryWorktrees(`WHERE removed IS NULL AND COALESCE(state,'')<>'left' AND (?='' OR agent=?) ORDER BY recorded, task, n`, agent, agent)
}

// WorktreeAt is the newest row for a worktree's path, if any.
func (db *DB) WorktreeAt(path string) (*TaskWorktree, error) {
	ws, err := db.queryWorktrees(`WHERE path=? ORDER BY recorded DESC LIMIT 1`, path)
	if err != nil || len(ws) == 0 {
		return nil, err
	}
	return &ws[0], nil
}

func (db *DB) queryWorktrees(where string, args ...any) ([]TaskWorktree, error) {
	if err := db.worktrees(); err != nil {
		return nil, err
	}
	rows, err := db.sql.Query(`SELECT task, agent, path, COALESCE(branch,''), created, recorded, n, removed,
		COALESCE(rescued_ref,''), COALESCE(state,''), pending_since, COALESCE(why,''), COALESCE(told,0)
		FROM task_worktrees `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskWorktree{}
	for rows.Next() {
		var w TaskWorktree
		var cr, rm, ps sql.NullInt64
		var rec int64
		if err := rows.Scan(&w.Task, &w.Agent, &w.Path, &w.Branch, &cr, &rec, &w.N, &rm, &w.RescuedRef, &w.State, &ps, &w.Why, &w.Told); err != nil {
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
	if err := db.worktrees(); err != nil {
		return err
	}
	_, err := db.sql.Exec(`UPDATE task_worktrees SET removed=?, rescued_ref=COALESCE(?, rescued_ref), state=NULL, why=?
		WHERE task=? AND path=?`, at.Unix(), nullStr(ref), nullStr(why), task, path)
	return err
}

// WorktreePending records that a worktree's rescue could not be pushed; it
// stays, and is tried again. The first failure's time is kept.
func (db *DB) WorktreePending(task, path, why string, at time.Time) error {
	if err := db.worktrees(); err != nil {
		return err
	}
	_, err := db.sql.Exec(`UPDATE task_worktrees SET state=?, pending_since=COALESCE(pending_since, ?), why=?
		WHERE task=? AND path=?`, WorktreeRescuePending, at.Unix(), nullStr(why), task, path)
	return err
}

// WorktreeLeave records that a worktree is in use again: no longer removed
// when its task ends.
func (db *DB) WorktreeLeave(task, path, why string) error {
	if err := db.worktrees(); err != nil {
		return err
	}
	_, err := db.sql.Exec(`UPDATE task_worktrees SET state=?, why=? WHERE task=? AND path=?`, WorktreeLeft, nullStr(why), task, path)
	return err
}

// WorktreeTold records that you were told a worktree's rescue keeps failing,
// and reports whether this is the first time.
func (db *DB) WorktreeTold(task, path string) (bool, error) {
	if err := db.worktrees(); err != nil {
		return false, err
	}
	res, err := db.sql.Exec(`UPDATE task_worktrees SET told=1 WHERE task=? AND path=? AND COALESCE(told,0)=0`, task, path)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
