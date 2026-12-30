package ledger

import (
	"database/sql"
	"strings"
	"time"
)

// lead_nudges is how often fleetd told of a thing that waits for a project's idle lead (daemon/leadidle.go). A row stays
// when its thing is out of sight for a while.
const leadIdleSchema = `
CREATE TABLE IF NOT EXISTS lead_nudges (project TEXT NOT NULL, key TEXT NOT NULL, told INTEGER NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (project, key));
`

// LeadNudge is how many times fleetd told of one thing, and when last.
type LeadNudge struct {
	Told int
	At   time.Time
}

// LeadNudges reads what fleetd told of a project's things, by their keys.
func (db *DB) LeadNudges(project string) (map[string]LeadNudge, error) {
	rows, err := db.sql.Query(`SELECT key, told, at FROM lead_nudges WHERE project=?`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]LeadNudge{}
	for rows.Next() {
		var key string
		var n LeadNudge
		var at int64
		if err := rows.Scan(&key, &n.Told, &at); err != nil {
			return nil, err
		}
		n.At = time.Unix(at, 0)
		out[key] = n
	}
	return out, rows.Err()
}

// SetLeadNudges records what fleetd told of a project's things, all or none; one told of 0 times is forgotten.
func (db *DB) SetLeadNudges(project string, ns map[string]LeadNudge) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, n := range ns {
		if n.Told == 0 {
			_, err = tx.Exec(`DELETE FROM lead_nudges WHERE project=? AND key=?`, project, key)
		} else {
			_, err = tx.Exec(`INSERT OR REPLACE INTO lead_nudges(project, key, told, at) VALUES(?,?,?,?)`, project, key, n.Told, n.At.Unix())
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ForgetLeadNudges forgets the things of a project whose key begins with prefix.
func (db *DB) ForgetLeadNudges(project, prefix string) error {
	_, err := db.sql.Exec(`DELETE FROM lead_nudges WHERE project=? AND substr(key, 1, ?)=?`, project, len(prefix), prefix)
	return err
}

// WordsAbout is what was filed under a task, and what else its agent was sent since the first of that, oldest first and
// without the texts. What never got to its receiver is left out.
func (db *DB) WordsAbout(task, agent string) ([]Relay, error) {
	rows, err := db.sql.Query(`SELECT id, COALESCE(sender,''), COALESCE(recipient,''), at, COALESCE(kind,'report'), COALESCE(task,'') FROM relays
		WHERE (task=? OR recipient=? AND id>(SELECT MIN(id) FROM relays WHERE task=?))
		AND (sender=? OR COALESCE(delivered,0) OR error IN (?,?,?)) ORDER BY id`, task, agent, task, agent, Sending, Interrupted, Held)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Relay
	for rows.Next() {
		var r Relay
		var at int64
		if err := rows.Scan(&r.ID, &r.From, &r.To, &at, &r.Kind, &r.Task); err != nil {
			return nil, err
		}
		r.At = time.Unix(at, 0)
		out = append(out, r)
	}
	return out, rows.Err()
}

// LeadToldLately says that a lead's session was told of a message after since, or is still to be (lead_mail).
func (db *DB) LeadToldLately(project string, relay int64, since time.Time) (bool, error) {
	var is bool
	err := db.sql.QueryRow(`SELECT EXISTS (SELECT 1 FROM lead_mail WHERE project=? AND relay=? AND (told IS NULL OR told>?))`,
		project, relay, since.Unix()).Scan(&is)
	return is, err
}

// LeadBuilds says that a project's lead, by any of its names, waits for a build: a job of its own, or a merge's checks.
func (db *DB) LeadBuilds(project string, leads []string) (bool, error) {
	args := append([]any{project, MergeRunning, MergeWaiting, GatePending, JobQueued, JobStarting, JobRunning}, idsOf(leads, func(s string) string { return s })...)
	var is bool
	err := db.sql.QueryRow(`SELECT EXISTS (SELECT 1 FROM merges WHERE project=? AND (state=? OR state=? AND ci=? AND COALESCE(ci_job,'')<>''))
		OR EXISTS (SELECT 1 FROM jobs WHERE state IN (?,?,?) AND agent IN (`+placeholders(len(leads))+`))`, args...).Scan(&is)
	return is, err
}

// LeadAsk is what a lead asked a person and has no answer to; Task is the task it is about, "" when it names none, and
// Holds are the plan tasks that a request says wait for the answer.
type LeadAsk struct {
	Task  string
	Holds []string
	At    time.Time
}

// LeadAsks is what a project's lead, by any of its names, asked a person, or one of people, and has no answer to: a
// request, an approval or a question.
func (db *DB) LeadAsks(project string, leads, people []string, now time.Time) ([]LeadAsk, error) {
	in := "(" + placeholders(len(leads)) + ")"
	names := idsOf(leads, func(s string) string { return s })
	args := append([]any{project}, names...)
	args = append(append(args, Pending, now.Unix(), ApprovalMemory), names...)
	args = append(append(append(args, KindQuestion), names...), idsOf(people, func(s string) string { return s })...)
	args = append(append(args, names...), KindAnswer)
	rows, err := db.sql.Query(`SELECT '', holds, created FROM requests WHERE project=? AND state='open' AND asker IN `+in+`
		UNION ALL SELECT COALESCE(task,''), '', at FROM approvals WHERE state=? AND expires>? AND COALESCE(kind,'')<>? AND agent IN `+in+`
		UNION ALL SELECT COALESCE(q.task,''), '', q.at FROM relays q WHERE q.kind=? AND q.sender IN `+in+`
			AND (q.recipient LIKE '%@%' OR q.recipient IN (`+placeholders(len(people))+`))
			AND NOT EXISTS (SELECT 1 FROM relays a WHERE a.recipient IN `+in+` AND a.id>q.id
				AND (a.reply_to=q.id OR (q.thread IS NOT NULL AND a.thread=q.thread) OR (q.task IS NOT NULL AND a.task=q.task AND a.sender IS NOT (SELECT agent FROM tasks WHERE id=q.task))
					OR (q.thread IS NULL AND q.task IS NULL AND (a.kind=? OR a.sender=q.recipient))))`, args...) // answered as in openWork, but not by the word of the task's agent
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LeadAsk
	for rows.Next() {
		var q LeadAsk
		var holds string
		var at int64
		if err := rows.Scan(&q.Task, &holds, &at); err != nil {
			return nil, err
		}
		if holds != "" {
			q.Holds = strings.Split(holds, "\n")
		}
		q.At = time.Unix(at, 0)
		out = append(out, q)
	}
	return out, rows.Err()
}

// EscalatedAt is when the orchestrator was told that a question waits (MarkEscalated), zero when it was not.
func (db *DB) EscalatedAt(id int64) (time.Time, error) {
	var at sql.NullInt64
	err := db.sql.QueryRow(`SELECT escalated FROM relays WHERE id=?`, id).Scan(&at)
	return fromUnix(at), err
}
