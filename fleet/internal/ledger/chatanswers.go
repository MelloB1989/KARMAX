package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// answersSchema: who answered a question of a session over the chat API. Its
// transcript has the answer, and no name. of is as in chat_queue.
const answersSchema = `
CREATE TABLE IF NOT EXISTS chat_answers (
  session TEXT NOT NULL, of TEXT NOT NULL, question TEXT NOT NULL, by TEXT NOT NULL, at INTEGER NOT NULL,
  PRIMARY KEY (session, of, question));
`

// Answered notes who answered a question; the first counts.
func (db *DB) Answered(session, of, question string, by who.Person, at time.Time) error {
	b, err := json.Marshal(by)
	if err != nil {
		return err
	}
	_, err = db.sql.Exec(`INSERT OR IGNORE INTO chat_answers(session, of, question, by, at) VALUES(?,?,?,?,?)`, session, of, question, string(b), at.UnixMilli())
	return err
}

// AnsweredBy is who answered a question, nil when nobody did over the chat API.
func (db *DB) AnsweredBy(session, of, question string) (*who.Person, error) {
	var b string
	switch err := db.sql.QueryRow(`SELECT by FROM chat_answers WHERE session=? AND of=? AND question=?`, session, of, question).Scan(&b); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	}
	var p who.Person
	return &p, json.Unmarshal([]byte(b), &p)
}

// DropAnswers forgets who answered before a time.
func (db *DB) DropAnswers(before time.Time) error {
	_, err := db.sql.Exec(`DELETE FROM chat_answers WHERE at<?`, before.UnixMilli())
	return err
}
