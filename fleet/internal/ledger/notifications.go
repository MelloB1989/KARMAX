package ledger

import (
	"database/sql"
	"errors"
	"time"
)

// notificationsSchema: what people are told (internal/notify): who they are, their devices, and an inbox each.
const notificationsSchema = `
CREATE TABLE IF NOT EXISTS notify_people (
  login TEXT PRIMARY KEY, name TEXT NOT NULL, stable_id TEXT NOT NULL, shared INTEGER NOT NULL, seen INTEGER NOT NULL, settings TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS notify_devices (
  id TEXT PRIMARY KEY, login TEXT NOT NULL, token TEXT NOT NULL UNIQUE, platform TEXT NOT NULL, version TEXT NOT NULL,
  added INTEGER NOT NULL, seen INTEGER NOT NULL, stable_id TEXT NOT NULL, shared INTEGER NOT NULL, mark TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS notifications (
  id INTEGER PRIMARY KEY AUTOINCREMENT, login TEXT NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL, title TEXT NOT NULL,
  body TEXT NOT NULL, link TEXT NOT NULL, sender TEXT NOT NULL, at INTEGER NOT NULL, read INTEGER,
  push TEXT NOT NULL, due INTEGER NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS notifications_key ON notifications(login, key) WHERE key <> '';
CREATE INDEX IF NOT EXISTS notifications_login ON notifications(login, id);
CREATE INDEX IF NOT EXISTS notifications_due ON notifications(push, due);
CREATE TABLE IF NOT EXISTS notify_pushes (login TEXT NOT NULL, at INTEGER NOT NULL, class TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS notify_receipts (
  ticket TEXT PRIMARY KEY, token TEXT NOT NULL, at INTEGER NOT NULL);
`

// Where a notification stands with its receiver's devices.
const (
	PushWaits = "waits" // goes out when it is due
	PushSent  = "sent"  // the push service took it
	PushNone  = "none"  // the inbox alone has it
)

// NotifyPerson is somebody who signed in, as Tailscale said the last time.
type NotifyPerson struct {
	Login, Name, StableID string
	Shared                bool
	Settings              string // JSON, "" for the defaults
}

// NotifyDevice is a device that takes a login's notifications.
type NotifyDevice struct {
	ID, Login, Token, Platform, Version string
	StableID                            string // the tailnet device that registered it
	Shared                              bool   // that device is of another tailnet
	Mark                                string // the phone's for this fleetd, which its pushes carry; "" for none
	Added, Seen                         time.Time
}

// Notification is one, in the inbox of one login.
type Notification struct {
	ID                                          int64
	Login, Kind, Key, Title, Body, Link, Sender string
	At, Read                                    time.Time
	Push                                        string
	Due                                         time.Time
}

// SawPerson files who signed in. The device is theirs from now on: it takes nobody else's notifications.
func (db *DB) SawPerson(p NotifyPerson, now time.Time) error {
	if _, err := db.sql.Exec(`DELETE FROM notify_devices WHERE stable_id=? AND stable_id<>'' AND login<>lower(?)`, p.StableID, p.Login); err != nil {
		return err
	}
	_, err := db.sql.Exec(`INSERT INTO notify_people(login, name, stable_id, shared, seen) VALUES(lower(?),?,?,?,?)
		ON CONFLICT(login) DO UPDATE SET name=excluded.name, stable_id=excluded.stable_id, shared=excluded.shared, seen=excluded.seen`,
		p.Login, p.Name, p.StableID, p.Shared, now.Unix())
	return err
}

// NotifyPeople are all who ever signed in.
func (db *DB) NotifyPeople() ([]NotifyPerson, error) {
	rows, err := db.sql.Query(`SELECT login, name, stable_id, shared, settings FROM notify_people ORDER BY login`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NotifyPerson
	for rows.Next() {
		var p NotifyPerson
		if err := rows.Scan(&p.Login, &p.Name, &p.StableID, &p.Shared, &p.Settings); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// NotifySettings are a login's, "" when it has none.
func (db *DB) NotifySettings(login string) (s string, err error) {
	err = db.sql.QueryRow(`SELECT settings FROM notify_people WHERE login=lower(?)`, login).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return s, err
}

// SetNotifySettings keeps the settings of a login that signed in.
func (db *DB) SetNotifySettings(login, settings string) error {
	_, err := db.sql.Exec(`UPDATE notify_people SET settings=? WHERE login=lower(?)`, settings, login)
	return err
}

// PutNotifyDevice registers d.Token for d.Login, whoever had it before, and says which id it has. A login keeps the
// most devices it saw last.
func (db *DB) PutNotifyDevice(d NotifyDevice, most int, now time.Time) (id string, err error) {
	tx, err := db.sql.Begin()
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	// A phone that changed hands is a new device: the old owner's id must not end it.
	if _, err := tx.Exec(`DELETE FROM notify_devices WHERE token=? AND login<>lower(?)`, d.Token, d.Login); err != nil {
		return "", err
	}
	if err := tx.QueryRow(`INSERT INTO notify_devices(id, login, token, platform, version, added, seen, stable_id, shared, mark) VALUES(?,lower(?),?,?,?,?,?,?,?,?)
		ON CONFLICT(token) DO UPDATE SET platform=excluded.platform, version=excluded.version, seen=excluded.seen, stable_id=excluded.stable_id, shared=excluded.shared, mark=excluded.mark RETURNING id`,
		d.ID, d.Login, d.Token, d.Platform, d.Version, now.Unix(), now.Unix(), d.StableID, d.Shared, d.Mark).Scan(&id); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM notify_devices WHERE login=lower(?) AND id<>? AND id NOT IN (
		SELECT id FROM notify_devices WHERE login=lower(?) AND id<>? ORDER BY seen DESC, rowid DESC LIMIT ?)`, d.Login, id, d.Login, id, most-1); err != nil {
		return "", err
	}
	return id, tx.Commit()
}

// NotifyDevices are a login's, or everybody's with "".
func (db *DB) NotifyDevices(login string) ([]NotifyDevice, error) {
	rows, err := db.sql.Query(`SELECT id, login, token, platform, version, added, seen, stable_id, shared, mark FROM notify_devices WHERE ?='' OR login=lower(?) ORDER BY added, rowid`, login, login)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NotifyDevice
	for rows.Next() {
		var d NotifyDevice
		var added, seen int64
		if err := rows.Scan(&d.ID, &d.Login, &d.Token, &d.Platform, &d.Version, &added, &seen, &d.StableID, &d.Shared, &d.Mark); err != nil {
			return nil, err
		}
		d.Added, d.Seen = time.Unix(added, 0), time.Unix(seen, 0)
		out = append(out, d)
	}
	return out, rows.Err()
}

// DropNotifyDevice removes a login's device; one that is another's, or not there, is false.
func (db *DB) DropNotifyDevice(login, id string) (bool, error) {
	res, err := db.sql.Exec(`DELETE FROM notify_devices WHERE login=lower(?) AND id=?`, login, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DropNotifyToken removes the device of a token, whoever's it is: the push service knows it no more, or the phone that has it says so.
func (db *DB) DropNotifyToken(token string) error {
	_, err := db.sql.Exec(`DELETE FROM notify_devices WHERE token=?`, token)
	return err
}

// AddNotification files n in its login's inbox; one whose key is there already is not filed again: id 0.
func (db *DB) AddNotification(n Notification) (int64, error) {
	res, err := db.sql.Exec(`INSERT INTO notifications(login, kind, key, title, body, link, sender, at, push, due) VALUES(lower(?),?,?,?,?,?,?,?,?,?)
		ON CONFLICT(login, key) WHERE key <> '' DO NOTHING`, n.Login, n.Kind, n.Key, n.Title, n.Body, n.Link, n.Sender, n.At.Unix(), n.Push, n.Due.Unix())
	if err != nil {
		return 0, err
	}
	if c, err := res.RowsAffected(); err != nil || c == 0 {
		return 0, err
	}
	db.notes.fire()
	return res.LastInsertId()
}

const noteCols = `id, login, kind, key, title, body, link, sender, at, read, push, due`

func (db *DB) notifications(where string, args ...any) ([]Notification, error) {
	rows, err := db.sql.Query(`SELECT `+noteCols+` FROM notifications WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Notification{}
	for rows.Next() {
		var n Notification
		var at, due int64
		var read sql.NullInt64
		if err := rows.Scan(&n.ID, &n.Login, &n.Kind, &n.Key, &n.Title, &n.Body, &n.Link, &n.Sender, &at, &read, &n.Push, &due); err != nil {
			return nil, err
		}
		n.At, n.Due = time.Unix(at, 0), time.Unix(due, 0)
		if read.Valid {
			n.Read = time.Unix(read.Int64, 0)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Notifications is a login's inbox, the newest first; before is the id to go on from, 0 for the start.
func (db *DB) Notifications(login string, before int64, limit int) ([]Notification, error) {
	return db.notifications(`login=lower(?) AND (?=0 OR id<?) ORDER BY id DESC LIMIT ?`, login, before, before, limit)
}

// UnreadNotifications are a login's, the newest first.
func (db *DB) UnreadNotifications(login string) ([]Notification, error) {
	return db.notifications(`login=lower(?) AND read IS NULL ORDER BY id DESC`, login)
}

// ReadNotifications marks these of a login's as read. What was read is not pushed.
func (db *DB) ReadNotifications(login string, ids []int64, now time.Time) error {
	const set = `UPDATE notifications SET read=?, push=CASE push WHEN 'waits' THEN 'none' ELSE push END WHERE login=lower(?) AND read IS NULL AND `
	defer db.notes.fire()
	for _, id := range ids {
		if _, err := db.sql.Exec(set+`id=?`, now.Unix(), login, id); err != nil {
			return err
		}
	}
	return nil
}

// SettleNotifications marks everybody's of a key as read: what it told of is over.
func (db *DB) SettleNotifications(key string, now time.Time) error {
	res, err := db.sql.Exec(`UPDATE notifications SET read=?, push=CASE push WHEN 'waits' THEN 'none' ELSE push END WHERE key=? AND key<>'' AND read IS NULL`, now.Unix(), key)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		db.notes.fire()
	}
	return nil
}

// WaitingKeys are the keys with this beginning that somebody has not read yet.
func (db *DB) WaitingKeys(prefix string) ([]string, error) {
	rows, err := db.sql.Query(`SELECT DISTINCT key FROM notifications WHERE read IS NULL AND substr(key, 1, ?)=?`, len(prefix), prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// DueNotifications are the ones to push by now, oldest first; of one login, or of all with "".
func (db *DB) DueNotifications(login string, now time.Time) ([]Notification, error) {
	return db.notifications(`push='waits' AND due<=? AND (?='' OR login=lower(?)) ORDER BY id`, now.Unix(), login, login)
}

// PushNotification sets where one stands, and when it is due.
func (db *DB) PushNotification(id int64, push string, due time.Time) error {
	_, err := db.sql.Exec(`UPDATE notifications SET push=?, due=? WHERE id=? AND push='waits'`, push, due.Unix(), id)
	return err
}

// SentSince counts what a sender sent since then, by receiver.
func (db *DB) SentSince(sender string, since time.Time) (map[string]int, error) {
	rows, err := db.sql.Query(`SELECT login, COUNT(*) FROM notifications WHERE sender=? AND at>=? GROUP BY login`, sender, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var login string
		var n int
		if err := rows.Scan(&login, &n); err != nil {
			return nil, err
		}
		out[login] = n
	}
	return out, rows.Err()
}

// Pushed files a push of a class to a login's devices, and Pushes are when the ones since then were.
func (db *DB) Pushed(login, class string, now time.Time) error {
	_, err := db.sql.Exec(`INSERT INTO notify_pushes(login, class, at) VALUES(lower(?),?,?)`, login, class, now.Unix())
	return err
}

// Pushes are when a login was pushed one of a class since then, oldest first.
func (db *DB) Pushes(login, class string, since time.Time) ([]time.Time, error) {
	rows, err := db.sql.Query(`SELECT at FROM notify_pushes WHERE login=lower(?) AND class=? AND at>? ORDER BY at`, login, class, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var at int64
		if err := rows.Scan(&at); err != nil {
			return nil, err
		}
		out = append(out, time.Unix(at, 0))
	}
	return out, rows.Err()
}

// AddReceipt files a push service's ticket, to be asked about later.
func (db *DB) AddReceipt(ticket, token string, now time.Time) error {
	_, err := db.sql.Exec(`INSERT OR IGNORE INTO notify_receipts(ticket, token, at) VALUES(?,?,?)`, ticket, token, now.Unix())
	return err
}

// Receipts are the tickets from before then, by ticket, with their tokens.
func (db *DB) Receipts(before time.Time, limit int) (map[string]string, error) {
	rows, err := db.sql.Query(`SELECT ticket, token FROM notify_receipts WHERE at<=? ORDER BY at LIMIT ?`, before.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var ticket, token string
		if err := rows.Scan(&ticket, &token); err != nil {
			return nil, err
		}
		out[ticket] = token
	}
	return out, rows.Err()
}

// DropReceipt forgets a ticket.
func (db *DB) DropReceipt(ticket string) error {
	_, err := db.sql.Exec(`DELETE FROM notify_receipts WHERE ticket=?`, ticket)
	return err
}

// requestsFor is how long a request that is over is kept: its key is not told again for that long.
const requestsFor = 90 * 24 * time.Hour

// TrimNotifications deletes what is over: notifications from before old, devices not seen since unseen, tickets and
// counts of pushes of more than a day.
func (db *DB) TrimNotifications(old, unseen, now time.Time) error {
	day := now.Add(-24 * time.Hour).Unix()
	for q, at := range map[string]int64{
		`DELETE FROM notifications WHERE at<?`:                                               old.Unix(),
		`DELETE FROM notify_devices WHERE seen<?`:                                            unseen.Unix(),
		`DELETE FROM notify_receipts WHERE at<?`:                                             day,
		`DELETE FROM notify_pushes WHERE at<?`:                                               day,
		`DELETE FROM requests WHERE state<>'open' AND tell=0 AND max(created, closed)<?`:     now.Add(-requestsFor).Unix(),
		`DELETE FROM request_people WHERE at<? AND request NOT IN (SELECT id FROM requests)`: now.Unix(),
		`DELETE FROM reminders WHERE at<? AND chat NOT IN ('waits','closing')`:               old.Unix(),
	} {
		if _, err := db.sql.Exec(q, at); err != nil {
			return err
		}
	}
	return nil
}

// NotificationsChanged is closed at the next change of any inbox.
func (db *DB) NotificationsChanged() <-chan struct{} { return db.notes.next() }
