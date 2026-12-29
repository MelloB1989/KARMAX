package ledger

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// lead_idle is how often fleetd told an idle lead of what waits for it, and of what (daemon/leadidle.go).
const leadIdleSchema = `
CREATE TABLE IF NOT EXISTS lead_idle (project TEXT PRIMARY KEY, keys TEXT NOT NULL, rounds INTEGER NOT NULL, at INTEGER NOT NULL);
`

// LeadIdle is what an idle lead was told: Keys name the things, Rounds counts the times, At is the last one.
type LeadIdle struct {
	Keys   []string
	Rounds int
	At     time.Time
}

// LeadIdle reads what a project's idle lead was told; zero when nothing.
func (db *DB) LeadIdle(project string) (LeadIdle, error) {
	var l LeadIdle
	var keys string
	var at int64
	err := db.sql.QueryRow(`SELECT keys, rounds, at FROM lead_idle WHERE project=?`, project).Scan(&keys, &l.Rounds, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return l, nil
	}
	l.Keys, l.At = strings.Fields(keys), time.Unix(at, 0)
	return l, err
}

// SetLeadIdle records what a project's idle lead was told; no rounds forgets it.
func (db *DB) SetLeadIdle(project string, l LeadIdle) error {
	if l.Rounds == 0 {
		_, err := db.sql.Exec(`DELETE FROM lead_idle WHERE project=?`, project)
		return err
	}
	_, err := db.sql.Exec(`INSERT OR REPLACE INTO lead_idle(project, keys, rounds, at) VALUES(?,?,?,?)`,
		project, strings.Join(l.Keys, " "), l.Rounds, l.At.Unix())
	return err
}

// LeadToldLately says that a lead's session was told of a message after since, or is still to be (lead_mail).
func (db *DB) LeadToldLately(project string, relay int64, since time.Time) (bool, error) {
	var is bool
	err := db.sql.QueryRow(`SELECT EXISTS (SELECT 1 FROM lead_mail WHERE project=? AND relay=? AND (told IS NULL OR told>?))`,
		project, relay, since.Unix()).Scan(&is)
	return is, err
}

// LeadAwaits says what a project's lead, by any of its names, waits for: "a build" (a job of its own, or a merge's
// checks) or "a person" (a request or an approval it asked for, or its unanswered question to a person or to one of
// people); "" for nothing.
func (db *DB) LeadAwaits(project string, leads, people []string, now time.Time) (string, error) {
	in := "(" + placeholders(len(leads)) + ")"
	names := idsOf(leads, func(s string) string { return s })
	args := func(l ...any) []any { return l }
	asked := append(append(args(KindQuestion), names...), idsOf(people, func(s string) string { return s })...)
	asked = append(append(asked, names...), KindAnswer)
	for _, c := range []struct {
		what, q string
		args    []any
	}{
		{"a build", `SELECT 1 FROM jobs WHERE state IN (?,?,?) AND agent IN ` + in, append(args(JobQueued, JobStarting, JobRunning), names...)},
		{"a build", `SELECT 1 FROM merges WHERE project=? AND (state=? OR state=? AND ci=? AND COALESCE(ci_job,'')<>'')`,
			args(project, MergeRunning, MergeWaiting, GatePending)},
		{"a person", `SELECT 1 FROM requests WHERE project=? AND state='open' AND asker IN ` + in, append(args(project), names...)},
		{"a person", `SELECT 1 FROM approvals WHERE state=? AND expires>? AND COALESCE(kind,'')<>? AND agent IN ` + in, append(args(Pending, now.Unix(), ApprovalMemory), names...)},
		// Answered as in openWork.
		{"a person", `SELECT 1 FROM relays q WHERE q.kind=? AND q.sender IN ` + in + `
			AND (q.recipient LIKE '%@%' OR q.recipient IN (` + placeholders(len(people)) + `))
			AND NOT EXISTS (SELECT 1 FROM relays a WHERE a.recipient IN ` + in + ` AND a.id>q.id
				AND (a.reply_to=q.id OR (q.thread IS NOT NULL AND a.thread=q.thread) OR (q.task IS NOT NULL AND a.task=q.task)
					OR (q.thread IS NULL AND q.task IS NULL AND (a.kind=? OR a.sender=q.recipient))))`, asked},
	} {
		var is bool
		if err := db.sql.QueryRow(`SELECT EXISTS (`+c.q+`)`, c.args...).Scan(&is); err != nil {
			return "", err
		}
		if is {
			return c.what, nil
		}
	}
	return "", nil
}

// EscalatedAt is when the orchestrator was told that a question waits (MarkEscalated), zero when it was not.
func (db *DB) EscalatedAt(id int64) (time.Time, error) {
	var at sql.NullInt64
	err := db.sql.QueryRow(`SELECT escalated FROM relays WHERE id=?`, id).Scan(&at)
	return fromUnix(at), err
}
