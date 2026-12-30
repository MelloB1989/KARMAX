package ledger

import (
	"database/sql"
	"time"
)

// LoneQuestion is an open question of a fleet without an orchestrator, and what was done about it.
type LoneQuestion struct {
	Question
	Held    bool      // whoever was asked has not got it
	Old     bool      // an older fleetd took it for ended, and people were told of it then (passOvertaken)
	Pressed time.Time // when whoever is to decide it was last told that nobody else will
	Handed  time.Time // when the project's lead got it in the place of whoever gave the task
	Carried time.Time // when its agent was told to go on without an answer
}

// LoneQuestions are the questions that nobody has answered (answered) and whose task is open, those held for whoever was
// asked too, oldest first.
func (db *DB) LoneQuestions() ([]LoneQuestion, error) {
	qs, err := db.openQuestions(`AND (r.about IS NULL OR r.about = r.id) AND NOT ` + answered("r"))
	if err != nil {
		return nil, err
	}
	out := make([]LoneQuestion, len(qs))
	for i, q := range qs {
		var pressed, handed, carried sql.NullInt64
		out[i].Question = q
		if err := db.sql.QueryRow(`SELECT NOT COALESCE(delivered,0) AND COALESCE(error,'') IN (?, ?, ?), about IS NOT NULL, pressed, handed, carried FROM relays WHERE id=?`,
			Sending, Held, Interrupted, q.ID).Scan(&out[i].Held, &out[i].Old, &pressed, &handed, &carried); err != nil {
			return nil, err
		}
		out[i].Pressed, out[i].Handed, out[i].Carried = fromUnix(pressed), fromUnix(handed), fromUnix(carried)
	}
	return out, nil
}

// MarkPressed, MarkHanded and MarkCarried record what LoneQuestion says.
func (db *DB) MarkPressed(id int64, at time.Time) error { return db.markLone("pressed", id, at) }
func (db *DB) MarkHanded(id int64, at time.Time) error  { return db.markLone("handed", id, at) }
func (db *DB) MarkCarried(id int64, at time.Time) error { return db.markLone("carried", id, at) }

func (db *DB) markLone(column string, id int64, at time.Time) error {
	_, err := db.sql.Exec(`UPDATE relays SET `+column+`=? WHERE id=?`, at.Unix(), id)
	return err
}

// SawSession records that a session was there at a time: it waits, or read its inbox.
func (db *DB) SawSession(name string, at time.Time) error {
	_, err := db.sql.Exec(`INSERT INTO session_seen(name, at) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET at=MAX(at, excluded.at)`, name, at.Unix())
	return err
}

// SessionSeen is when a session was last there: SawSession, a task it gave, or a message of its after the one with this
// id. Zero when there is no sign of it.
func (db *DB) SessionSeen(name string, after int64) (time.Time, error) {
	var at int64
	err := db.sql.QueryRow(`SELECT MAX(COALESCE((SELECT at FROM session_seen WHERE name=?), 0),
		COALESCE((SELECT MAX(assigned) FROM tasks WHERE assigner=?), 0),
		COALESCE((SELECT MAX(at) FROM relays WHERE id>? AND sender=?), 0))`, name, name, after, name).Scan(&at)
	if err != nil || at == 0 {
		return time.Time{}, err
	}
	return time.Unix(at, 0), nil
}

// SessionEndedSince says that fleetd ended a session of an agent's after a time: whoever acted in it then is gone.
func (db *DB) SessionEndedSince(agent string, at time.Time) (bool, error) {
	var is bool
	err := db.sql.QueryRow(`SELECT EXISTS (SELECT 1 FROM sessions WHERE agent=? AND ended>?)`, agent, at.Unix()).Scan(&is)
	return is, err
}

// DropQuestionMail ends what a lead was still to be told of a question in copies of it (Relay.About), but for one that
// is on its way.
func (db *DB) DropQuestionMail(question int64, now time.Time) error {
	_, err := db.sql.Exec(`UPDATE lead_mail SET told=? WHERE told IS NULL AND sending IS NULL AND relay IN (SELECT id FROM relays WHERE about=? AND id<>?)`,
		now.Unix(), question, question)
	return err
}

// DropOverMail ends what leads were still to be told of questions that are answered or whose task is closed.
func (db *DB) DropOverMail(now time.Time) error {
	_, err := db.sql.Exec(`UPDATE lead_mail SET told=? WHERE told IS NULL AND sending IS NULL AND kind=? AND EXISTS (SELECT 1 FROM relays m
		JOIN relays q ON q.id=COALESCE(m.about, m.id) JOIN tasks t ON t.id=q.task
		WHERE m.id=lead_mail.relay AND q.kind=? AND q.sender=t.agent AND (t.closed IS NOT NULL OR `+answered("q")+`))`, now.Unix(), KindQuestion, KindQuestion)
	return err
}
