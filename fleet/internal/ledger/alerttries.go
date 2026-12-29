package ledger

import (
	"database/sql"
	"errors"
	"time"
)

// alert_tries is how often a notice to the operator did not go out, and when it is tried again (daemon's alertOut).
const alertTriesSchema = `
CREATE TABLE IF NOT EXISTS alert_tries (key TEXT PRIMARY KEY, tries INTEGER NOT NULL, again INTEGER NOT NULL);
`

// AlertTries is how often the notice of key did not go out, and from when on it is tried again.
func (db *DB) AlertTries(key string) (tries int, again time.Time, err error) {
	var at sql.NullInt64
	err = db.sql.QueryRow(`SELECT tries, again FROM alert_tries WHERE key=?`, key).Scan(&tries, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, time.Time{}, nil
	}
	return tries, fromUnix(at), err
}

// SetAlertTries records AlertTries; no tries forgets the notice.
func (db *DB) SetAlertTries(key string, tries int, again time.Time) error {
	if tries == 0 {
		_, err := db.sql.Exec(`DELETE FROM alert_tries WHERE key=?`, key)
		return err
	}
	_, err := db.sql.Exec(`INSERT OR REPLACE INTO alert_tries(key, tries, again) VALUES(?,?,?)`, key, tries, again.Unix())
	return err
}
