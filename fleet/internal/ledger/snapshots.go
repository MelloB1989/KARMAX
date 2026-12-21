package ledger

import "time"

// snapshotsSchema: the work in progress of a task's worktree, taken every few minutes as a git ref.
const snapshotsSchema = `
CREATE TABLE IF NOT EXISTS snapshots (
  id INTEGER PRIMARY KEY AUTOINCREMENT, task TEXT NOT NULL, agent TEXT NOT NULL, repo TEXT NOT NULL,
  branch TEXT, base TEXT NOT NULL, head TEXT, ref TEXT NOT NULL, files INTEGER NOT NULL,
  added INTEGER NOT NULL, deleted INTEGER NOT NULL, at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS snapshots_task ON snapshots(task, at);
`

// Snapshot is one look at a task's worktree: Ref is a commit holding its uncommitted changes on top of Head.
type Snapshot struct {
	ID      int64     `json:"id"`
	Task    string    `json:"task"`
	Agent   string    `json:"agent"`
	Repo    string    `json:"repo"`
	Branch  string    `json:"branch,omitempty"`
	Base    string    `json:"base"`
	Head    string    `json:"head,omitempty"`
	Ref     string    `json:"ref"`
	Files   int       `json:"files"`
	Added   int       `json:"added"`
	Deleted int       `json:"deleted"`
	At      time.Time `json:"at"`
}

// AddSnapshot records a snapshot and returns its id.
func (db *DB) AddSnapshot(s Snapshot) (int64, error) {
	res, err := db.sql.Exec(`INSERT INTO snapshots(task, agent, repo, branch, base, head, ref, files, added, deleted, at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		s.Task, s.Agent, s.Repo, nullStr(s.Branch), s.Base, nullStr(s.Head), s.Ref, s.Files, s.Added, s.Deleted, s.At.Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Snapshots lists a task's snapshots, oldest first.
func (db *DB) Snapshots(task string) ([]Snapshot, error) {
	rows, err := db.sql.Query(`SELECT id, task, agent, repo, COALESCE(branch,''), base, COALESCE(head,''), ref, files, added, deleted, at
		FROM snapshots WHERE task=? ORDER BY at, id`, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Snapshot
	for rows.Next() {
		var s Snapshot
		var at int64
		if err := rows.Scan(&s.ID, &s.Task, &s.Agent, &s.Repo, &s.Branch, &s.Base, &s.Head, &s.Ref, &s.Files, &s.Added, &s.Deleted, &at); err != nil {
			return nil, err
		}
		s.At = time.Unix(at, 0).UTC()
		out = append(out, s)
	}
	return out, rows.Err()
}

// DropSnapshotsBefore forgets a task's snapshots taken before t and returns their refs, for the caller to delete.
func (db *DB) DropSnapshotsBefore(task string, t time.Time) ([]string, error) {
	rows, err := db.sql.Query(`SELECT ref FROM snapshots WHERE task=? AND at < ?`, task, t.Unix())
	if err != nil {
		return nil, err
	}
	var refs []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			rows.Close()
			return nil, err
		}
		refs = append(refs, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	_, err = db.sql.Exec(`DELETE FROM snapshots WHERE task=? AND at < ?`, task, t.Unix())
	return refs, err
}

// SnapshotTasks lists the tasks that have snapshots.
func (db *DB) SnapshotTasks() ([]string, error) {
	rows, err := db.sql.Query(`SELECT DISTINCT task FROM snapshots ORDER BY task`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TaskRepos lists the repos tasks have worked in: where their snapshot refs may be, rows or not.
func (db *DB) TaskRepos() ([]string, error) {
	rows, err := db.sql.Query(`SELECT DISTINCT repo FROM tasks WHERE repo IS NOT NULL AND repo != '' ORDER BY repo`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
