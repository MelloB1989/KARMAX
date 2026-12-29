package ledger

import (
	"cmp"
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
	// orchestrator, were reminded of Last. Zero before.
	Reminded, RemindedUp time.Time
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
	var delivered, reminded, up sql.NullInt64
	err = db.sql.QueryRow(`SELECT id, COALESCE(recipient,''), at, COALESCE(text,''), COALESCE(delivered,0), COALESCE(kind,'report'),
		delivered_at, reminded, reminded_up FROM relays WHERE task=? AND sender=? ORDER BY id DESC LIMIT 1`, task, agent).
		Scan(&l.ID, &l.To, &at, &l.Text, &l.Delivered, &l.Kind, &delivered, &reminded, &up)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return s, err
	default:
		l.From, l.Task, l.At, l.DeliveredAt = agent, task, time.Unix(at, 0), fromUnix(delivered)
		s.Last, s.Reminded, s.RemindedUp = &l, fromUnix(reminded), fromUnix(up)
	}
	rows, err := db.sql.Query(`SELECT r.id, COALESCE(r.sender,''), r.at, COALESCE(r.delivered,0), COALESCE(r.kind,'report'), COALESCE(r.task,''), r.delivered_at
		FROM relays r WHERE r.recipient=? AND (r.task=? OR ?>0)
		AND (r.id>? OR COALESCE(r.delivered,0) AND r.delivered_at>=?)
		AND (COALESCE(r.delivered,0) OR r.error IN (?,?,?))
		AND NOT (r.kind=? AND r.task IS NOT ? AND EXISTS (SELECT 1 FROM relays a WHERE a.sender=r.recipient AND a.recipient=r.sender AND a.id>r.id))
		ORDER BY r.id`, agent, task, l.ID, l.ID, l.At.Unix(), Sending, Interrupted, Held, KindQuestion, task)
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

// The messages that keep a task open, whatever came first: one for its agent
// that is still to be delivered, and one whose sender waits for the agent's
// answer or work. A progress note or a question back is no answer, nor is a
// reply to an earlier message; a sender whose own task has closed waits no more.
const (
	taskPending = `FROM relays r WHERE r.recipient=? AND (r.error=? AND NOT COALESCE(r.delivered,0) OR (` + pendingWhere + `))`
	taskAwaited = `FROM relays r JOIN tasks t ON t.id=? WHERE r.recipient=? AND r.kind=? AND COALESCE(r.delivered,0) AND r.sender<>r.recipient
		AND (r.task=t.id OR r.to_task=t.id OR (r.task IS NULL AND r.to_task IS NULL AND r.at>=t.assigned))
		AND NOT EXISTS (SELECT 1 FROM tasks x WHERE x.id=r.from_task AND x.closed IS NOT NULL)
		AND NOT EXISTS (SELECT 1 FROM relays a WHERE a.sender=r.recipient AND a.id>r.id
			AND (a.recipient=r.sender OR (r.sender=t.assigner AND a.task=t.id))
			AND COALESCE(a.kind,'') NOT IN ('` + KindProgress + `','` + KindQuestion + `','` + KindBlocker + `') AND COALESCE(a.reply_to,r.id)>=r.id)`
)

// Kept is why a task stays open, in words. Bare is the same for who may not
// know whom its agent talks with.
type Kept struct{ Why, Bare string }

type keptBy struct {
	from, col, why, bare string
	args                 []any
}

// keepers is all that keeps an agent's reported task open on the ledger.
func keepers(task, agent string) []keptBy {
	return []keptBy{
		{taskPending, "COALESCE(r.sender,'')", "a message from %s has not reached it yet", "a message has not reached it yet", []any{agent, Sending, Interrupted, Held}},
		{taskAwaited, "r.sender", "%s asked it something", "somebody waits for its answer", []any{task, agent, KindQuestion}},
		{taskAwaited, "r.sender", "%s waits for its work", "somebody waits for its answer", []any{task, agent, KindBlocker}},
		{taskJobs, "id", "job %s of it is not done", "", []any{task}},
		{taskMerges, "id", "merge %s waits on it", "", []any{task, task}},
		{taskApprovals, "id", "its approval %s is not decided", "", []any{task}},
	}
}

// TaskKeptOpen says what of an agent's task still goes on; the zero Kept for
// nothing.
func (db *DB) TaskKeptOpen(task, agent string) (Kept, error) {
	for _, k := range keepers(task, agent) {
		var id string
		err := db.sql.QueryRow(`SELECT `+k.col+` `+k.from+` LIMIT 1`, k.args...).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return Kept{}, err
		}
		why := fmt.Sprintf(k.why, id)
		return Kept{Why: why, Bare: cmp.Or(k.bare, why)}, nil
	}
	return Kept{}, nil
}

// CloseReported closes an agent's open task as done, by fleetd itself, and
// files line in its thread. It does nothing, and says so, when the task is
// closed already or another's, when a message of the task or the agent is
// newer than seen, or when something keeps it open (TaskKeptOpen). The task's
// secret grants end with it: EndingGrants names them before, EndedGrants after.
func (db *DB) CloseReported(task, agent string, seen int64, line Relay, at time.Time) (bool, error) {
	tx, err := db.sql.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	q := `UPDATE tasks SET closed=?, outcome='done', auto_closed=1 WHERE id=? AND agent=? AND closed IS NULL
		AND NOT EXISTS (SELECT 1 FROM relays WHERE id>? AND (task=? OR sender=? OR recipient=?))`
	args := []any{at.Unix(), task, agent, seen, task, agent, agent}
	for _, k := range keepers(task, agent) {
		q += ` AND NOT EXISTS (SELECT 1 ` + k.from + `)`
		args = append(args, k.args...)
	}
	res, err := tx.Exec(q, args...)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if _, err := addRelay(tx, line); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE tasks SET ended_grants=(`+endingGrants+`) WHERE id=?`, task, at.Unix(), task); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM secret_grants_v2 WHERE task=?`, task); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

const endingGrants = `SELECT group_concat(secret, ', ') FROM (SELECT DISTINCT secret FROM secret_grants_v2
	WHERE task=? AND (expires IS NULL OR expires>?) ORDER BY secret)`

// EndingGrants names the secrets whose grants to a task end when it is closed
// now, "" for none.
func (db *DB) EndingGrants(task string, now time.Time) (string, error) {
	var names sql.NullString
	err := db.sql.QueryRow(endingGrants, task, now.Unix()).Scan(&names)
	return names.String, err
}

// EndedGrants names the secrets whose grants to a task ended as fleetd closed
// it by itself, "" for none.
func (db *DB) EndedGrants(task string) (names string, err error) {
	err = db.sql.QueryRow(`SELECT COALESCE(ended_grants,'') FROM tasks WHERE id=?`, task).Scan(&names)
	return names, err
}

// ReopenReported opens a task fleetd closed by itself again, as it was, on
// agent; false when it is not such a task any more.
func (db *DB) ReopenReported(task, agent string) (bool, error) {
	return db.changed(`UPDATE tasks SET agent=?, closed=NULL, outcome=NULL, auto_closed=NULL WHERE id=? AND closed IS NOT NULL AND auto_closed=1`, agent, task)
}

const standingSchema = `
CREATE TABLE IF NOT EXISTS reopenings (
  task TEXT PRIMARY KEY, worker TEXT NOT NULL, session TEXT NOT NULL, at INTEGER NOT NULL,
  agent TEXT, assigned INTEGER, given TEXT, admin_work INTEGER, closed INTEGER, outcome TEXT, auto_closed INTEGER);
CREATE TABLE IF NOT EXISTS said_once (name TEXT PRIMARY KEY, at INTEGER NOT NULL);
`

// Reopening is a task closed by itself on its way back to work: Session, the
// one that worked on it, goes on on Worker, for the follow-up of Sender ("" in
// a row of an older fleetd). Seen is the newest message before it.
type Reopening struct {
	Task, Worker, Session, Sender string
	Seen                          int64
}

// BeginReopening records a reopening, and the task as it is, before anything
// is changed for it. EndReopening ends it.
func (db *DB) BeginReopening(r Reopening, at time.Time) error {
	_, err := db.sql.Exec(`INSERT OR REPLACE INTO reopenings(task, worker, session, sender, seen, at, agent, assigned, given, admin_work, closed, outcome, auto_closed)
		SELECT id, ?, ?, ?, (SELECT COALESCE(MAX(id),0) FROM relays), ?, agent, assigned, given, admin_work, closed, outcome, auto_closed FROM tasks WHERE id=?`,
		r.Worker, r.Session, nullStr(r.Sender), at.Unix(), r.Task)
	return err
}

// Reopenings is the ones begun and not ended.
func (db *DB) Reopenings() ([]Reopening, error) {
	rows, err := db.sql.Query(`SELECT task, worker, session, COALESCE(sender,''),
		COALESCE(seen, (SELECT MAX(id) FROM relays WHERE relays.at<=reopenings.at), 0) FROM reopenings ORDER BY at, task`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reopening
	for rows.Next() {
		var r Reopening
		if err := rows.Scan(&r.Task, &r.Worker, &r.Session, &r.Sender, &r.Seen); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// WentOn says that a reopening is over though its row is still there: a
// message on the task that is newer reached its worker, or, when its session
// is back, is on the ledger for it and so will.
func (db *DB) WentOn(r Reopening, back bool) (bool, error) {
	var on bool
	err := db.sql.QueryRow(`SELECT EXISTS (SELECT 1 FROM relays WHERE task=? AND recipient=? AND id>? AND (COALESCE(delivered,0) OR ?))`,
		r.Task, r.Worker, r.Seen, back).Scan(&on)
	return on, err
}

// EndReopening ends a reopening. Undone, the task is closed again as it was,
// unless somebody closed it meanwhile. lines are filed in the same step.
func (db *DB) EndReopening(task string, undo bool, lines ...Relay) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if undo {
		if _, err := tx.Exec(`UPDATE tasks SET (agent, assigned, given, admin_work, closed, outcome, auto_closed) =
			(SELECT agent, assigned, given, admin_work, closed, outcome, auto_closed FROM reopenings WHERE task=tasks.id)
			WHERE id=? AND closed IS NULL AND EXISTS (SELECT 1 FROM reopenings WHERE task=tasks.id)`, task); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM reopenings WHERE task=?`, task); err != nil {
		return err
	}
	for _, r := range lines {
		if _, err := addRelay(tx, r); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// WrittenTo reports whether a message to a name got through that was written,
// or arrived, at or after a time.
func (db *DB) WrittenTo(name string, since time.Time) (bool, error) {
	var is bool
	err := db.sql.QueryRow(`SELECT EXISTS (SELECT 1 FROM relays WHERE recipient=? AND COALESCE(delivered,0) AND (at>=? OR delivered_at>=?))`,
		name, since.Unix(), since.Unix()).Scan(&is)
	return is, err
}

// SaidOnce reports whether MarkSaid recorded name.
func (db *DB) SaidOnce(name string) (bool, error) {
	var is bool
	err := db.sql.QueryRow(`SELECT EXISTS (SELECT 1 FROM said_once WHERE name=?)`, name).Scan(&is)
	return is, err
}

// MarkSaid records that something said only once in a ledger's life was said.
func (db *DB) MarkSaid(name string, at time.Time) error {
	_, err := db.sql.Exec(`INSERT OR IGNORE INTO said_once(name, at) VALUES(?,?)`, name, at.Unix())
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
