package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// answersSchema: who answered a question of a session over the chat API. Its
// transcript has the answer, and no name; words are its beginning. of is as in chat_queue.
const answersSchema = `
CREATE TABLE IF NOT EXISTS chat_answers (
  session TEXT NOT NULL, of TEXT NOT NULL, question TEXT NOT NULL, by TEXT NOT NULL, at INTEGER NOT NULL, words TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (session, of, question));
CREATE TABLE IF NOT EXISTS chat_stops (
  session TEXT NOT NULL, of TEXT NOT NULL, by TEXT NOT NULL, at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS chat_stops_at ON chat_stops(session, of, at);
`

// Answered notes who answered a question, and with what words; the first counts.
func (db *DB) Answered(session, of, question string, by who.Person, words string, at time.Time) error {
	b, err := json.Marshal(by)
	if err != nil {
		return err
	}
	_, err = db.sql.Exec(`INSERT OR IGNORE INTO chat_answers(session, of, question, by, words, at) VALUES(?,?,?,?,?,?)`, session, of, question, string(b), words, at.UnixMilli())
	return err
}

// AnsweredBy is who answered a question and with what words, nil when nobody did over the chat API.
func (db *DB) AnsweredBy(session, of, question string) (_ *who.Person, words string, err error) {
	var b string
	switch err := db.sql.QueryRow(`SELECT by, words FROM chat_answers WHERE session=? AND of=? AND question=?`, session, of, question).Scan(&b, &words); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, "", nil
	case err != nil:
		return nil, "", err
	}
	var p who.Person
	return &p, words, json.Unmarshal([]byte(b), &p)
}

// Stopped notes who is about to stop what a session writes. undo takes it back, for a stop that did not happen.
func (db *DB) Stopped(session, of string, by who.Person, at time.Time) (undo func() error, err error) {
	b, err := json.Marshal(by)
	if err != nil {
		return nil, err
	}
	res, err := db.sql.Exec(`INSERT INTO chat_stops(session, of, by, at) VALUES(?,?,?,?)`, session, of, string(b), at.UnixMilli())
	if err != nil {
		return nil, err
	}
	n, err := res.LastInsertId()
	return func() error {
		_, err := db.sql.Exec(`DELETE FROM chat_stops WHERE rowid=?`, n)
		return err
	}, err
}

// stopTakes is how long after its note a stop may show in the transcript.
const stopTakes = 10 * time.Second

// StoppedBy is who stopped a session as its transcript says that it was stopped at a time, nil when nobody did over the chat API.
func (db *DB) StoppedBy(session, of string, at time.Time) (*who.Person, error) {
	var b string
	switch err := db.sql.QueryRow(`SELECT by FROM chat_stops WHERE session=? AND of=? AND at<=? AND at>=? ORDER BY at DESC LIMIT 1`,
		session, of, at.UnixMilli(), at.Add(-stopTakes).UnixMilli()).Scan(&b); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	}
	var p who.Person
	return &p, json.Unmarshal([]byte(b), &p)
}

// DropAnswers forgets who answered before a time. Who stopped an answer stays as long as a transcript may.
func (db *DB) DropAnswers(before time.Time) error {
	_, err := db.sql.Exec(`DELETE FROM chat_answers WHERE at<?`, before.UnixMilli())
	return err
}
