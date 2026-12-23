package ledger

import "time"

const questionAlertsSchema = `
CREATE TABLE IF NOT EXISTS question_alerts (
  session TEXT PRIMARY KEY, asked INTEGER NOT NULL);
`

// ClaimQuestion records that a desk session's question, asked at asked, is told to the operator; false when it was
// already.
func (db *DB) ClaimQuestion(session string, asked time.Time) (bool, error) {
	r, err := db.sql.Exec(`INSERT INTO question_alerts (session, asked) VALUES (?, ?)
		ON CONFLICT(session) DO UPDATE SET asked=excluded.asked WHERE asked<>excluded.asked`, session, asked.UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n > 0, err
}

// UnclaimQuestion takes a claim back: the operator could not be told.
func (db *DB) UnclaimQuestion(session string, asked time.Time) error {
	_, err := db.sql.Exec(`DELETE FROM question_alerts WHERE session=? AND asked=?`, session, asked.UnixMilli())
	return err
}
