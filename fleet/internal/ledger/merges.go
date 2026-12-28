package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// mergesSchema: the merge queue. fleetd holds each gate's state; the lead asks for the merge.
const mergesSchema = `
CREATE TABLE IF NOT EXISTS merges (
  id INTEGER PRIMARY KEY AUTOINCREMENT, project TEXT NOT NULL, item TEXT, task TEXT NOT NULL,
  repo TEXT NOT NULL, branch TEXT NOT NULL, base TEXT NOT NULL, state TEXT NOT NULL,
  review TEXT NOT NULL, review_task TEXT, review_note TEXT, ci TEXT NOT NULL, ci_job TEXT,
  risky TEXT, approval INTEGER, requested_by TEXT, at INTEGER NOT NULL, updated INTEGER NOT NULL,
  merged INTEGER, merge_commit TEXT, error TEXT, head TEXT, checked TEXT, nonce TEXT);
CREATE INDEX IF NOT EXISTS merges_project ON merges(project, state);
CREATE TABLE IF NOT EXISTS branch_authors (
  repo TEXT NOT NULL, branch TEXT NOT NULL, agent TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (repo, branch, agent));
`

// Merge states.
const (
	MergeWaiting   = "waiting" // a gate is not green yet
	MergeReady     = "ready"   // every gate green; the lead may merge
	MergeRunning   = "running" // rebase, final CI, fast-forward
	MergeMerged    = "merged"
	MergeFailed    = "failed"
	MergeCancelled = "cancelled"
)

// Gate states, for review and CI.
const (
	GatePending = "pending"
	GatePassed  = "passed"
	GateFailed  = "failed"
	GateSkipped = "skipped"
)

// ErrNoMerge is a merge the ledger does not have.
var ErrNoMerge = errors.New("no such merge")

// Merge is one branch in a project's merge queue.
type Merge struct {
	ID          int64     `json:"id"`
	Project     string    `json:"project"`
	Item        string    `json:"item,omitempty"` // the plan task
	Task        string    `json:"task"`
	Repo        string    `json:"repo"`
	Branch      string    `json:"branch"`
	Base        string    `json:"base"`
	State       string    `json:"state"`
	Review      string    `json:"review"`
	ReviewTask  string    `json:"review_task,omitempty"`
	ReviewNote  string    `json:"review_note,omitempty"`
	CI          string    `json:"ci"`
	CIJob       string    `json:"ci_job,omitempty"`
	Risky       []string  `json:"risky,omitempty"` // the risky paths it touches
	Approval    int64     `json:"approval,omitempty"`
	RequestedBy string    `json:"requested_by,omitempty"`
	At          time.Time `json:"at"`
	Updated     time.Time `json:"updated"`
	Merged      time.Time `json:"merged,omitzero"`
	MergeCommit string    `json:"merge_commit,omitempty"`
	Error       string    `json:"error,omitempty"`
	Note        string    `json:"note,omitempty"`    // what no rule of the fleet checked of it
	Head        string    `json:"head,omitempty"`    // the branch commit the gates are for
	Checked     string    `json:"checked,omitempty"` // the commit the CI jobs run on: Head, or the rebased one
	Nonce       string    `json:"-"`                 // the review's verdict carries it; only the reviewer's brief has it
	Learned     string    `json:"-"`                 // what the lead that merges it learned (daemon/projectnotes.go)
}

// AddMerge queues a branch and returns its id.
func (db *DB) AddMerge(m Merge) (int64, error) {
	if m.State == "" {
		m.State = MergeWaiting
	}
	if m.Review == "" {
		m.Review = GatePending
	}
	if m.CI == "" {
		m.CI = GatePending
	}
	res, err := db.sql.Exec(`INSERT INTO merges(project, item, task, repo, branch, base, state, review, ci, risky, requested_by, at, updated, head, checked)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.Project, nullStr(m.Item), m.Task, m.Repo, m.Branch, m.Base, m.State, m.Review, m.CI,
		riskyValue(m.Risky), nullStr(m.RequestedBy), m.At.Unix(), m.At.Unix(), nullStr(m.Head), nullStr(m.Checked))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// MergeUpdate changes a queued merge; a nil field is left as it is.
type MergeUpdate struct {
	State, Review, ReviewTask, ReviewNote, CI, CIJob, MergeCommit, Error, Task, Branch, Head, Checked, Nonce, Learned, Note *string
	Risky                                                                                                                   *[]string
	Approval                                                                                                                *int64
	Merged                                                                                                                  *time.Time
}

// UpdateMerge applies u to a merge.
func (db *DB) UpdateMerge(id int64, u MergeUpdate, now time.Time) error {
	_, err := db.updateMerge(id, "", u, now)
	return err
}

// UpdateMergeIf applies u only while the merge is in state was, and reports whether it did: one of two racing moves wins.
func (db *DB) UpdateMergeIf(id int64, was string, u MergeUpdate, now time.Time) (bool, error) {
	return db.updateMerge(id, was, u, now)
}

func (db *DB) updateMerge(id int64, was string, u MergeUpdate, now time.Time) (bool, error) {
	sets, args := []string{"updated=?"}, []any{now.Unix()}
	for _, f := range []struct {
		col string
		v   *string
	}{{"state", u.State}, {"review", u.Review}, {"review_task", u.ReviewTask}, {"review_note", u.ReviewNote},
		{"ci", u.CI}, {"ci_job", u.CIJob}, {"merge_commit", u.MergeCommit}, {"error", u.Error},
		{"task", u.Task}, {"branch", u.Branch}, {"head", u.Head}, {"checked", u.Checked}, {"nonce", u.Nonce}, {"learned", u.Learned}, {"note", u.Note}} {
		if f.v != nil {
			sets = append(sets, f.col+"=?")
			args = append(args, nullStr(*f.v))
		}
	}
	if u.Risky != nil {
		sets = append(sets, "risky=?")
		args = append(args, riskyValue(*u.Risky))
	}
	if u.Approval != nil {
		sets = append(sets, "approval=?")
		args = append(args, nullInt(*u.Approval))
	}
	if u.Merged != nil {
		sets = append(sets, "merged=?")
		args = append(args, unix(*u.Merged))
	}
	q, args := `UPDATE merges SET `+strings.Join(sets, ", ")+` WHERE id=?`, append(args, id)
	if was != "" {
		q, args = q+` AND state=?`, append(args, was)
	}
	res, err := db.sql.Exec(q, args...)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := db.GetMerge(id); err != nil {
			return false, err
		}
		return false, nil
	}
	return true, nil
}

const mergeCols = `id, project, COALESCE(item,''), task, repo, branch, base, state, review, COALESCE(review_task,''),
	COALESCE(review_note,''), ci, COALESCE(ci_job,''), COALESCE(risky,''), COALESCE(approval,0), COALESCE(requested_by,''),
	at, updated, merged, COALESCE(merge_commit,''), COALESCE(error,''), COALESCE(head,''), COALESCE(checked,''), COALESCE(nonce,''), COALESCE(learned,''), COALESCE(note,'')`

// riskyValue is a merge's risky paths as stored: a JSON array (a path may hold a newline), NULL for none.
func riskyValue(paths []string) any {
	if len(paths) == 0 {
		return nil
	}
	b, _ := json.Marshal(paths)
	return string(b)
}

// parseRisky reads riskyValue's array, or an older fleetd's newline-joined paths: a value not starting with '['.
func parseRisky(v string) []string {
	if v == "" {
		return nil
	}
	if strings.HasPrefix(v, "[") {
		var out []string
		if json.Unmarshal([]byte(v), &out) == nil {
			return out
		}
	}
	return strings.Split(v, "\n")
}

func scanMerge(row interface{ Scan(...any) error }) (Merge, error) {
	var m Merge
	var risky string
	var at, up int64
	var merged sql.NullInt64
	err := row.Scan(&m.ID, &m.Project, &m.Item, &m.Task, &m.Repo, &m.Branch, &m.Base, &m.State, &m.Review, &m.ReviewTask,
		&m.ReviewNote, &m.CI, &m.CIJob, &risky, &m.Approval, &m.RequestedBy, &at, &up, &merged, &m.MergeCommit, &m.Error,
		&m.Head, &m.Checked, &m.Nonce, &m.Learned, &m.Note)
	m.Risky = parseRisky(risky)
	m.At, m.Updated, m.Merged = time.Unix(at, 0).UTC(), time.Unix(up, 0).UTC(), fromUnix(merged)
	return m, err
}

// GetMerge reads one merge.
func (db *DB) GetMerge(id int64) (*Merge, error) {
	m, err := scanMerge(db.sql.QueryRow(`SELECT `+mergeCols+` FROM merges WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoMerge
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// Merges lists a project's merges in queue order; open keeps those not merged, failed or cancelled.
func (db *DB) Merges(project string, open bool) ([]Merge, error) {
	q := `SELECT ` + mergeCols + ` FROM merges WHERE (?='' OR project=?)`
	if open {
		q += ` AND state IN ('` + MergeWaiting + `','` + MergeReady + `','` + MergeRunning + `')`
	}
	rows, err := db.sql.Query(q+` ORDER BY id`, project, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Merge
	for rows.Next() {
		m, err := scanMerge(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AddBranchAuthor records that agent's sync or checkout brought commits to a branch of repo; repo "" is a checkout's,
// of any repo.
func (db *DB) AddBranchAuthor(repo, branch, agent string, at time.Time) error {
	_, err := db.sql.Exec(`INSERT INTO branch_authors (repo, branch, agent, at) VALUES (?,?,?,?)
		ON CONFLICT(repo, branch, agent) DO UPDATE SET at=excluded.at`, repo, branch, agent, at.Unix())
	return err
}

// BranchAuthors are the agents recorded on a branch of repo, or of any repo.
func (db *DB) BranchAuthors(repo, branch string) ([]string, error) {
	rows, err := db.sql.Query(`SELECT DISTINCT agent FROM branch_authors WHERE branch=? AND (repo=? OR repo='') ORDER BY agent`, branch, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
