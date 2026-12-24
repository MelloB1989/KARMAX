package ledger

import (
	"database/sql"
	"errors"
	"time"
)

// question_pushes is each desk session's newest question told to the operator: next is when a push that failed is due
// again, 0 for never.
const questionAlertsSchema = `
CREATE TABLE IF NOT EXISTS question_pushes (
  session TEXT PRIMARY KEY, asked INTEGER NOT NULL, tries INTEGER NOT NULL, next INTEGER NOT NULL);
`

// ClaimQuestion claims the telling of a desk session's question, asked at asked: the how manieth try this is, or 0
// when it is told already or not due yet. No later claim gets it unless RetryQuestion says when.
func (db *DB) ClaimQuestion(session string, asked, now time.Time) (try int, err error) {
	err = db.sql.QueryRow(`INSERT INTO question_pushes (session, asked, tries, next) VALUES (?, ?, 1, 0)
		ON CONFLICT(session) DO UPDATE SET asked=excluded.asked, next=0, tries=CASE WHEN asked=excluded.asked THEN tries+1 ELSE 1 END
		WHERE asked<>excluded.asked OR (next>0 AND next<=?) RETURNING tries`, session, asked.UnixMilli(), now.UnixMilli()).Scan(&try)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return try, err
}

// RetryQuestion has a question the operator could not be told of claimed again from next on.
func (db *DB) RetryQuestion(session string, asked, next time.Time) error {
	_, err := db.sql.Exec(`UPDATE question_pushes SET next=? WHERE session=? AND asked=?`, next.UnixMilli(), session, asked.UnixMilli())
	return err
}
