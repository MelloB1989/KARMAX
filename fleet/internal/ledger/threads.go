package ledger

import (
	"database/sql"
	"errors"
	"time"
)

// Kinds of a message between two agents, besides question, answer and progress.
const (
	KindBlocker = "blocker" // the sender cannot go on until the receiver's work lands
	KindHandoff = "handoff" // the sender parked and leaves this for whoever resumes
	KindFYI     = "fyi"
)

// ValidPeerKind reports whether an agent may send a message of that kind to another agent.
func ValidPeerKind(k string) bool {
	switch k {
	case "", KindQuestion, KindAnswer, KindProgress, KindBlocker, KindHandoff, KindFYI:
		return true
	}
	return false
}

func nullInt(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

// ThreadQuery picks messages between agents; an empty field matches all.
type ThreadQuery struct {
	Project string
	Task    string // sent from or to this task
	Agent   string // sent by or to this agent
	Kind    string
	Thread  int64
	After   int64 // ids above this
	Limit   int   // <= 0 is 500
}

// HeldForTask is the error of a message to a plan task nobody is on: it waits there, not in any agent's queue.
const HeldForTask = "held for task"

// HoldForTask parks a message just begun (BeginRelay) for a plan task nobody is on.
func (db *DB) HoldForTask(id int64) error {
	_, err := db.sql.Exec(`UPDATE relays SET delivered=0, error=? WHERE id=?`, HeldForTask, id)
	return err
}

// KindOr is a message's kind, report when it has none.
func KindOr(k string) string {
	if k == "" {
		return KindReport
	}
	return k
}

// PlanTaskAddr is the recipient of a message held for whoever takes a plan task.
func PlanTaskAddr(project, id string) string { return "plan:" + project + "/" + id }

// PeerMessages lists messages between agents (both ends workers, not the assigner), oldest first.
func (db *DB) PeerMessages(q ThreadQuery) ([]Relay, error) {
	if q.Limit <= 0 {
		q.Limit = 500
	}
	rows, err := db.sql.Query(`SELECT id, COALESCE(sender,''), COALESCE(recipient,''), at, COALESCE(text,''), COALESCE(error,''),
		COALESCE(delivered,0), COALESCE(from_task, task, ''), COALESCE(kind,'report'), COALESCE(project,''), COALESCE(to_task,''),
		COALESCE(reply_to,0), COALESCE(thread,0), read_at, delivered_at
		FROM relays WHERE (project IS NOT NULL OR to_task IS NOT NULL OR thread IS NOT NULL)
		AND (?='' OR project=?) AND (?='' OR task=? OR from_task=? OR to_task=?) AND (?='' OR sender=? OR recipient=?)
		AND (?='' OR kind=?) AND (?=0 OR thread=? OR id=?) AND id > ?
		ORDER BY id LIMIT ?`,
		q.Project, q.Project, q.Task, q.Task, q.Task, q.Task, q.Agent, q.Agent, q.Agent, q.Kind, q.Kind,
		q.Thread, q.Thread, q.Thread, q.After, q.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Relay
	for rows.Next() {
		var r Relay
		var at int64
		var read, deliv sql.NullInt64
		if err := rows.Scan(&r.ID, &r.From, &r.To, &at, &r.Text, &r.Error, &r.Delivered, &r.Task, &r.Kind,
			&r.Project, &r.ToTask, &r.ReplyTo, &r.Thread, &read, &deliv); err != nil {
			return nil, err
		}
		r.At, r.ReadAt, r.DeliveredAt = time.Unix(at, 0).UTC(), fromUnix(read), fromUnix(deliv)
		r.FromTask = r.Task
		r.Held = !r.Delivered && (r.Error == Held || r.Error == HeldForTask || r.Error == Interrupted)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ThreadOf is the thread a message belongs to (its own id for a root) and its project; 0 for no such message.
func (db *DB) ThreadOf(id int64) (thread int64, project string, err error) {
	err = db.sql.QueryRow(`SELECT COALESCE(thread, id), COALESCE(project,'') FROM relays WHERE id=?`, id).Scan(&thread, &project)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	return thread, project, err
}

// StartThread makes a message the root of its own thread.
func (db *DB) StartThread(id int64) error {
	_, err := db.sql.Exec(`UPDATE relays SET thread=id WHERE id=? AND thread IS NULL`, id)
	return err
}

// SetRelayText replaces a message's text, before it is sent.
func (db *DB) SetRelayText(id int64, text string) error {
	_, err := db.sql.Exec(`UPDATE relays SET text=?, size=? WHERE id=?`, text, len(text), id)
	return err
}

// AddressHeld gives the messages held for a plan task to the agent now on it, as held messages it is sent next.
func (db *DB) AddressHeld(project, planTask, agent, task string) (int, error) {
	res, err := db.sql.Exec(`UPDATE relays SET recipient=?, to_task=?, error=? WHERE recipient=? AND error=? AND NOT COALESCE(delivered,0)`,
		agent, nullStr(task), Held, PlanTaskAddr(project, planTask), HeldForTask)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ReadByTurns marks read every delivered message between agents whose receiver began a turn after it arrived.
func (db *DB) ReadByTurns() (int, error) {
	res, err := db.sql.Exec(`UPDATE relays SET read_at=(SELECT MIN(e.at) FROM events e WHERE e.agent=relays.recipient
		AND e.kind='UserPromptSubmit' AND e.at >= COALESCE(relays.delivered_at, relays.at))
		WHERE read_at IS NULL AND thread IS NOT NULL AND COALESCE(delivered,0)
		AND EXISTS (SELECT 1 FROM events e WHERE e.agent=relays.recipient AND e.kind='UserPromptSubmit'
		AND e.at >= COALESCE(relays.delivered_at, relays.at))`)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// PeerCounts is how many messages between agents each task sent or received, in one project.
func (db *DB) PeerCounts(project string) (map[string]int, error) {
	rows, err := db.sql.Query(`SELECT t, COUNT(*) FROM (
		SELECT COALESCE(from_task, task) AS t FROM relays WHERE project=? AND thread IS NOT NULL
		UNION ALL SELECT to_task FROM relays WHERE project=? AND thread IS NOT NULL) WHERE t IS NOT NULL GROUP BY t`, project, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var t string
		var n int
		if err := rows.Scan(&t, &n); err != nil {
			return nil, err
		}
		out[t] = n
	}
	return out, rows.Err()
}

// MarkRead records when a message's receiver read it; the first read stands.
func (db *DB) MarkRead(id int64, at time.Time) error {
	_, err := db.sql.Exec(`UPDATE relays SET read_at=? WHERE id=? AND read_at IS NULL`, at.Unix(), id)
	return err
}
