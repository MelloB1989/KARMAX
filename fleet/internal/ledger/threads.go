package ledger

import (
	"database/sql"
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

// PeerMessages lists messages between agents (both ends workers, not the assigner), oldest first.
func (db *DB) PeerMessages(q ThreadQuery) ([]Relay, error) {
	if q.Limit <= 0 {
		q.Limit = 500
	}
	rows, err := db.sql.Query(`SELECT id, COALESCE(sender,''), COALESCE(recipient,''), at, COALESCE(text,''), COALESCE(error,''),
		COALESCE(delivered,0), COALESCE(task,''), COALESCE(kind,'report'), COALESCE(project,''), COALESCE(to_task,''),
		COALESCE(reply_to,0), COALESCE(thread,0), read_at
		FROM relays WHERE (project IS NOT NULL OR to_task IS NOT NULL OR thread IS NOT NULL)
		AND (?='' OR project=?) AND (?='' OR task=? OR to_task=?) AND (?='' OR sender=? OR recipient=?)
		AND (?='' OR kind=?) AND (?=0 OR thread=? OR id=?) AND id > ?
		ORDER BY id LIMIT ?`,
		q.Project, q.Project, q.Task, q.Task, q.Task, q.Agent, q.Agent, q.Agent, q.Kind, q.Kind,
		q.Thread, q.Thread, q.Thread, q.After, q.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Relay
	for rows.Next() {
		var r Relay
		var at int64
		var read sql.NullInt64
		if err := rows.Scan(&r.ID, &r.From, &r.To, &at, &r.Text, &r.Error, &r.Delivered, &r.Task, &r.Kind,
			&r.Project, &r.ToTask, &r.ReplyTo, &r.Thread, &read); err != nil {
			return nil, err
		}
		r.At, r.ReadAt = time.Unix(at, 0).UTC(), fromUnix(read)
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkRead records when a message's receiver read it; the first read stands.
func (db *DB) MarkRead(id int64, at time.Time) error {
	_, err := db.sql.Exec(`UPDATE relays SET read_at=? WHERE id=? AND read_at IS NULL`, at.Unix(), id)
	return err
}
