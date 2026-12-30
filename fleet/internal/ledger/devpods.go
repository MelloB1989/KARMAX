package ledger

import (
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

// devpodsSchema: each request of a devpod for its person's access, and what became of it. Never a value.
const devpodsSchema = `
CREATE TABLE IF NOT EXISTS devpod_access (
  id INTEGER PRIMARY KEY AUTOINCREMENT, chat TEXT NOT NULL, at INTEGER NOT NULL, login TEXT NOT NULL, device TEXT NOT NULL,
  kind TEXT NOT NULL, name TEXT NOT NULL, how TEXT NOT NULL, until INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS devpod_access_chat ON devpod_access(chat, id);
`

// AddDevpodAccess files one entry of a chat's record.
func (db *DB) AddDevpodAccess(chat string, r devpods.Record) error {
	until := int64(0)
	if r.Until != nil {
		until = r.Until.UnixMilli()
	}
	_, err := db.sql.Exec(`INSERT INTO devpod_access(chat, at, login, device, kind, name, how, until) VALUES(?,?,?,?,?,?,?,?)`,
		chat, r.Time.UnixMilli(), r.Login, r.Device, r.Kind, r.Name, r.How, until)
	return err
}

// DevpodAccess is a chat's record, the newest first.
func (db *DB) DevpodAccess(chat string, limit int) ([]devpods.Record, error) {
	rows, err := db.sql.Query(`SELECT at, login, device, kind, name, how, until FROM devpod_access WHERE chat=? ORDER BY id DESC LIMIT ?`, chat, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []devpods.Record{}
	for rows.Next() {
		var r devpods.Record
		var at, until int64
		if err := rows.Scan(&at, &r.Login, &r.Device, &r.Kind, &r.Name, &r.How, &until); err != nil {
			return nil, err
		}
		r.Time = time.UnixMilli(at).UTC()
		if until > 0 {
			t := time.UnixMilli(until).UTC()
			r.Until = &t
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
