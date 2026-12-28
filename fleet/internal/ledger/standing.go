package ledger

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Standing is where an open task stands by its messages.
type Standing struct {
	// Last is the agent's last word under the task, nil for none.
	Last *Relay
	// Reminded and RemindedUp are when whoever gave the task, and then the
	// orchestrator, were reminded of Last; Escalated is when a question went to
	// the orchestrator, or again to a guest (escalate). Zero before.
	Reminded, RemindedUp, Escalated time.Time
	// After is what was sent to the agent after Last, under any task or none,
	// oldest first; with no Last, what was sent to it under the task. A peer's
	// question it has replied to is left out.
	After []Relay
	// Seen is the newest message there was to look at when this was read.
	Seen int64
}

// Standing reads where a task of agent stands.
func (db *DB) Standing(task, agent string) (Standing, error) {
	var s Standing
	// First, so that what is filed while the rest is read is newer than Seen.
	err := db.sql.QueryRow(`SELECT MAX(COALESCE((SELECT MAX(id) FROM relays WHERE task=?),0), COALESCE((SELECT MAX(id) FROM relays WHERE sender=?),0),
		COALESCE((SELECT MAX(id) FROM relays WHERE recipient=?),0))`, task, agent, agent).Scan(&s.Seen)
	if err != nil {
		return s, err
	}
	var l Relay
	var at int64
	var delivered, reminded, up, escalated sql.NullInt64
	err = db.sql.QueryRow(`SELECT id, COALESCE(recipient,''), at, COALESCE(text,''), COALESCE(delivered,0), COALESCE(kind,'report'),
		delivered_at, reminded, reminded_up, escalated FROM relays WHERE task=? AND sender=? ORDER BY id DESC LIMIT 1`, task, agent).
		Scan(&l.ID, &l.To, &at, &l.Text, &l.Delivered, &l.Kind, &delivered, &reminded, &up, &escalated)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return s, err
	default:
		l.From, l.Task, l.At, l.DeliveredAt = agent, task, time.Unix(at, 0), fromUnix(delivered)
		s.Last, s.Reminded, s.RemindedUp, s.Escalated = &l, fromUnix(reminded), fromUnix(up), fromUnix(escalated)
	}
	rows, err := db.sql.Query(`SELECT r.id, COALESCE(r.sender,''), r.at, COALESCE(r.delivered,0), COALESCE(r.kind,'report'), COALESCE(r.task,''), r.delivered_at
		FROM relays r WHERE r.recipient=? AND r.id>? AND (r.task=? OR ?>0)
		AND NOT (r.kind=? AND r.task IS NOT ? AND EXISTS (SELECT 1 FROM relays a WHERE a.sender=r.recipient AND a.recipient=r.sender AND a.id>r.id))
		ORDER BY r.id`, agent, l.ID, task, l.ID, KindQuestion, task)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		r := Relay{To: agent}
		var d sql.NullInt64
		if err := rows.Scan(&r.ID, &r.From, &at, &r.Delivered, &r.Kind, &r.Task, &d); err != nil {
			return s, err
		}
		r.At, r.DeliveredAt = time.Unix(at, 0), fromUnix(d)
		s.After = append(s.After, r)
	}
	return s, rows.Err()
}

// MarkReminded records that whoever gave the task was reminded of an agent's
// last word; up, that the orchestrator was.
func (db *DB) MarkReminded(id int64, up bool, at time.Time) error {
	q := `UPDATE relays SET reminded=? WHERE id=?`
	if up {
		q = `UPDATE relays SET reminded_up=? WHERE id=?`
	}
	_, err := db.sql.Exec(q, at.Unix(), id)
	return err
}

// The work that keeps a task open though its agent is done with it.
const (
	taskJobs      = `FROM jobs WHERE task=? AND state IN ('` + JobQueued + `','` + JobStarting + `','` + JobRunning + `')`
	taskMerges    = `FROM merges WHERE (task=? OR review_task=?) AND state IN ('` + MergeWaiting + `','` + MergeReady + `','` + MergeRunning + `')`
	taskApprovals = `FROM approvals WHERE task=? AND state='` + Pending + `'`
)

// TaskKeptOpen says what of a task still goes on, in words; "" for nothing.
func (db *DB) TaskKeptOpen(task string) (string, error) {
	for _, c := range []struct {
		q, words string
		args     []any
	}{
		{`SELECT id ` + taskJobs, "job %s of it is not done", []any{task}},
		{`SELECT id ` + taskMerges, "merge %s waits on it", []any{task, task}},
		{`SELECT id ` + taskApprovals, "its approval %s is not decided", []any{task}},
	} {
		var id string
		err := db.sql.QueryRow(c.q+` LIMIT 1`, c.args...).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		return fmt.Sprintf(c.words, id), nil
	}
	return "", nil
}

// CloseReported closes an agent's open task as done, by fleetd itself, and
// files line in its thread. It does nothing, and says so, when the task is
// closed already or another's, when a message of the task or the agent is
// newer than seen, or when some of its work goes on (TaskKeptOpen).
func (db *DB) CloseReported(task, agent string, seen int64, line Relay, at time.Time) (bool, error) {
	tx, err := db.sql.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE tasks SET closed=?, outcome='done', auto_closed=1 WHERE id=? AND agent=? AND closed IS NULL
		AND NOT EXISTS (SELECT 1 FROM relays WHERE id>? AND (task=? OR sender=? OR recipient=?))
		AND NOT EXISTS (SELECT 1 `+taskJobs+`) AND NOT EXISTS (SELECT 1 `+taskMerges+`) AND NOT EXISTS (SELECT 1 `+taskApprovals+`)`,
		at.Unix(), task, agent, seen, task, agent, agent, task, task, task, task)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if _, err := addRelay(tx, line); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM secret_grants_v2 WHERE task=?`, task); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// ReopenReported opens a task fleetd closed by itself again, as it was, on
// agent; false when it is not such a task any more.
func (db *DB) ReopenReported(task, agent string) (bool, error) {
	return db.changed(`UPDATE tasks SET agent=?, closed=NULL, outcome=NULL, auto_closed=NULL WHERE id=? AND closed IS NOT NULL AND auto_closed=1`, agent, task)
}

// RestoreTask puts back what giving a task anew (OpenTask) changed of it: its
// agent, when it was given and from where, and whether it is admin work. t
// closed is closed again.
func (db *DB) RestoreTask(t Task) error {
	var closed, outcome any
	if !t.Closed.IsZero() {
		closed, outcome = t.Closed.Unix(), t.Outcome
	}
	_, err := db.sql.Exec(`UPDATE tasks SET agent=?, assigned=?, given=?, admin_work=?, closed=?, outcome=?, auto_closed=? WHERE id=?`,
		t.Agent, t.Assigned.Unix(), nullStr(t.Given), t.AdminWork, closed, outcome, t.AutoClosed, t.ID)
	return err
}

// TaskArchive is the archive of the last session that worked on a task, "" if
// it has none.
func (db *DB) TaskArchive(task string) (string, error) {
	var id string
	err := db.sql.QueryRow(`SELECT archive_id FROM sessions WHERE task=? AND COALESCE(archive_id,'')<>'' ORDER BY ended DESC LIMIT 1`, task).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// WroteSince reports whether a name sent any message after the one with id.
func (db *DB) WroteSince(name string, id int64) (bool, error) {
	var wrote bool
	err := db.sql.QueryRow(`SELECT EXISTS (SELECT 1 FROM relays WHERE sender=? AND id>?)`, name, id).Scan(&wrote)
	return wrote, err
}
