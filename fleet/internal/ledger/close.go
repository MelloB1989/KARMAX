package ledger

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// leadArchiveSchema: one row per closed project's lead, its conversation kept in fleetd's state dir.
const leadArchiveSchema = `
CREATE TABLE IF NOT EXISTS lead_archives (
  id INTEGER PRIMARY KEY AUTOINCREMENT, project TEXT NOT NULL, lead TEXT NOT NULL, session TEXT, user TEXT,
  dir TEXT NOT NULL, kept TEXT NOT NULL, last_line TEXT, error TEXT,
  closed INTEGER NOT NULL, ended INTEGER, reopened INTEGER);
CREATE INDEX IF NOT EXISTS lead_archives_project ON lead_archives(project, id);
`

// ScheduleClose sets an active project's close_at when none is set; true when it set it.
func (db *DB) ScheduleClose(project string, at time.Time) (bool, error) {
	return db.changed(`UPDATE projects SET close_at=? WHERE id=? AND state=? AND close_at IS NULL`, at.Unix(), project, ProjectActive)
}

// CancelClose clears a project's close_at; true when one was set.
func (db *DB) CancelClose(project string) (bool, error) {
	return db.changed(`UPDATE projects SET close_at=NULL WHERE id=? AND close_at IS NOT NULL`, project)
}

// CloseProject moves an active project to closed; true on the first call.
func (db *DB) CloseProject(project string, at time.Time) (bool, error) {
	return db.changed(`UPDATE projects SET state=?, closed_at=?, close_at=NULL, updated=? WHERE id=? AND state=?`,
		ProjectClosed, at.Unix(), at.Unix(), project, ProjectActive)
}

// ReopenProject moves a closed project back to active, clearing both stamps; true on the first call.
func (db *DB) ReopenProject(project string, at time.Time) (bool, error) {
	return db.changed(`UPDATE projects SET state=?, closed_at=NULL, close_at=NULL, updated=? WHERE id=? AND state=?`,
		ProjectActive, at.Unix(), project, ProjectClosed)
}

func (db *DB) changed(q string, args ...any) (bool, error) {
	res, err := db.sql.Exec(q, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// OpenWork is what a project still has open; a done project has none.
type OpenWork struct{ Tasks, Merges, Approvals, Jobs, Questions int }

// None is no open work at all.
func (w OpenWork) None() bool { return w == OpenWork{} }

// String says what is open, as "2 tasks, 1 merge open"; "" when nothing is.
func (w OpenWork) String() string {
	var parts []string
	for _, c := range []struct {
		n    int
		what string
	}{{w.Tasks, "task"}, {w.Merges, "merge"}, {w.Approvals, "approval"}, {w.Jobs, "job"}, {w.Questions, "question"}} {
		switch {
		case c.n == 1:
			parts = append(parts, fmt.Sprintf("1 %s", c.what))
		case c.n > 1:
			parts = append(parts, fmt.Sprintf("%d %ss", c.n, c.what))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ", ") + " open"
}

// ProjectOpenWork counts a project's open tasks (its own and its lead's), merges, pending approvals,
// queued or running jobs, and its lead's questions no later message to the lead has answered.
func (db *DB) ProjectOpenWork(project, lead string) (OpenWork, error) {
	var w OpenWork
	for _, c := range []struct {
		n    *int
		q    string
		args []any
	}{
		{&w.Tasks, `SELECT count(*) FROM tasks WHERE closed IS NULL AND (project=? OR (assigner=? AND assigner<>''))`, []any{project, lead}},
		{&w.Merges, `SELECT count(*) FROM merges WHERE project=? AND state IN (?,?,?)`, []any{project, MergeWaiting, MergeReady, MergeRunning}},
		{&w.Approvals, `SELECT count(*) FROM approvals WHERE project=? AND state=?`, []any{project, Pending}},
		{&w.Jobs, `SELECT count(*) FROM jobs WHERE project=? AND state IN (?,?,?)`, []any{project, JobQueued, JobStarting, JobRunning}},
		{&w.Questions, `SELECT count(*) FROM relays q WHERE q.sender=? AND q.sender<>'' AND q.kind=?
			AND NOT EXISTS (SELECT 1 FROM relays a WHERE a.recipient=q.sender AND a.id>q.id)`, []any{lead, KindQuestion}},
	} {
		if err := db.sql.QueryRow(c.q, c.args...).Scan(c.n); err != nil {
			return OpenWork{}, err
		}
	}
	return w, nil
}

// LeadArchive is a closed project's lead: where it ran and where its conversation is kept.
type LeadArchive struct {
	ID       int64     `json:"id"`
	Project  string    `json:"project"`
	Lead     string    `json:"lead"`
	Session  string    `json:"session,omitempty"` // its Claude Code session id
	User     string    `json:"user,omitempty"`    // the OS user it ran as, if not fleetd's
	Dir      string    `json:"dir"`               // where it ran
	Kept     string    `json:"kept"`              // the directory holding transcript.jsonl and screen.txt
	LastLine string    `json:"last_line,omitempty"`
	Error    string    `json:"error,omitempty"` // what could not be kept
	Closed   time.Time `json:"closed"`
	Ended    time.Time `json:"ended,omitzero"`
	Reopened time.Time `json:"reopened,omitzero"`
}

// AddLeadArchive records a closed project's lead.
func (db *DB) AddLeadArchive(a LeadArchive) (int64, error) {
	res, err := db.sql.Exec(`INSERT INTO lead_archives(project, lead, session, user, dir, kept, last_line, error, closed, ended, reopened)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		a.Project, a.Lead, nullStr(a.Session), nullStr(a.User), a.Dir, a.Kept, nullStr(a.LastLine), nullStr(a.Error),
		a.Closed.Unix(), unix(a.Ended), unix(a.Reopened))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// LeadArchiveOf is a project's newest lead archive; nil, nil when it has none.
func (db *DB) LeadArchiveOf(project string) (*LeadArchive, error) {
	var a LeadArchive
	var closed int64
	var ended, reopened sql.NullInt64
	err := db.sql.QueryRow(`SELECT id, project, lead, COALESCE(session,''), COALESCE(user,''), dir, kept,
		COALESCE(last_line,''), COALESCE(error,''), closed, ended, reopened
		FROM lead_archives WHERE project=? ORDER BY id DESC LIMIT 1`, project).
		Scan(&a.ID, &a.Project, &a.Lead, &a.Session, &a.User, &a.Dir, &a.Kept, &a.LastLine, &a.Error, &closed, &ended, &reopened)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.Closed, a.Ended, a.Reopened = time.Unix(closed, 0).UTC(), fromUnix(ended), fromUnix(reopened)
	return &a, nil
}

// SetLeadArchiveEnded stamps when the lead's desk session was ended.
func (db *DB) SetLeadArchiveEnded(id int64, at time.Time) error {
	_, err := db.sql.Exec(`UPDATE lead_archives SET ended=? WHERE id=?`, at.Unix(), id)
	return err
}

// SetLeadArchiveReopened stamps when the project was reopened from it.
func (db *DB) SetLeadArchiveReopened(id int64, at time.Time) error {
	_, err := db.sql.Exec(`UPDATE lead_archives SET reopened=? WHERE id=?`, at.Unix(), id)
	return err
}
