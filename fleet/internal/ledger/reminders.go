package ledger

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// remindersSchema: a row is one message to one person about all of theirs that nobody answered yet. In their inbox it
// is a notification with the same key, of which each has one at most.
const remindersSchema = `
CREATE TABLE IF NOT EXISTS reminders (
  key TEXT PRIMARY KEY, login TEXT NOT NULL, email TEXT NOT NULL, requests TEXT NOT NULL, at INTEGER NOT NULL,
  chat TEXT NOT NULL, due INTEGER NOT NULL, tries INTEGER NOT NULL DEFAULT 0,
  stale INTEGER NOT NULL DEFAULT 0, over INTEGER NOT NULL DEFAULT 0, asks INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS reminders_open ON reminders(over, chat, due);
`

const reminderKeys, loudReminders = "remind:", "remind:!"

// Reminder is one message to one person about the requests that wait for them.
type Reminder struct {
	Key, Login, Email string
	Requests          []int64
	At                time.Time
	Chat              string // as a request's; only one that Asks is closed there
	Asks              bool   // it has choices in the chat
	Due               time.Time
	Tries             int
}

// ReminderKey is the key of a person's reminder; a loud one passes their quiet hours.
func ReminderKey(login string, loud bool, at time.Time) string {
	k := reminderKeys
	if loud {
		k = loudReminders
	}
	return fmt.Sprintf("%s%d:%s", k, at.Unix(), strings.ToLower(login))
}

// IsReminder says that a notification's key is a reminder's, and IsLoudReminder that no quiet hours hold it back.
func IsReminder(key string) bool     { return strings.HasPrefix(key, reminderKeys) }
func IsLoudReminder(key string) bool { return strings.HasPrefix(key, loudReminders) }

// Reminded is what a round of reminders writes on a request: when the next is, and how many it had on its last day.
type Reminded struct {
	ID        int64
	Was, Next time.Time
	Count     int
}

// SetRemind sets when an open request that asks nobody more is brought to mind next; zero is never.
func (db *DB) SetRemind(id int64, at time.Time) error {
	_, err := db.sql.Exec(`UPDATE requests SET reminds=CASE WHEN remind IS NULL THEN -1 ELSE reminds END, remind=? WHERE id=? AND state=?`, unixOr0(at), id, RequestOpen)
	return err
}

// RemindRequests are the open ones that ask nobody more and are to be brought to mind by then, or of which that is not known yet: -1, and NULL for one of before
// there were reminders.
func (db *DB) RemindRequests(by time.Time) ([]Request, error) {
	return db.requests(`state='open' AND next=0 AND (remind IS NULL OR remind=-1 OR remind>0 AND remind<=?)`, by.Unix())
}

// Remind files a round of reminders, all or nothing: false when one of the requests ended or was brought to mind
// meanwhile. A person's reminder takes the place of the one before in their inbox.
func (db *DB) Remind(rs []Reminded, ms []Reminder, notes map[string]Notification, now time.Time) (bool, error) {
	stale := false
	err := db.inTx(func(tx *sql.Tx) error {
		for _, r := range rs {
			res, err := tx.Exec(`UPDATE requests SET remind=?, reminds=?, reminded=? WHERE id=? AND state=? AND remind=?`,
				unixOr0(r.Next), r.Count, now.Unix(), r.ID, RequestOpen, r.Was.Unix())
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n == 0 {
				stale = true
				return errStaleRound
			}
		}
		for _, m := range ms {
			ids, err := json.Marshal(m.Requests)
			if err != nil {
				return err
			}
			for _, q := range []string{
				`DELETE FROM notifications WHERE login=? AND substr(key,1,7)='remind:'`,
				`UPDATE reminders SET chat='done' WHERE login=? AND chat='waits'`,
			} {
				if _, err := tx.Exec(q, m.Login); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`INSERT INTO reminders(key, login, email, requests, at, chat, due, asks) VALUES(?,?,?,?,?,?,?,?)`,
				m.Key, m.Login, m.Email, string(ids), m.At.Unix(), m.Chat, unixOr0(m.Due), m.Asks); err != nil {
				return err
			}
			n := notes[m.Key]
			if _, err := tx.Exec(`INSERT INTO notifications(login, kind, key, title, body, link, sender, at, push, due) VALUES(?,?,?,?,?,?,'',?,?,?)`,
				m.Login, n.Kind, m.Key, n.Title, n.Body, n.Link, now.Unix(), PushWaits, n.Due.Unix()); err != nil {
				return err
			}
		}
		return nil
	})
	if stale {
		return false, nil
	}
	if err == nil && len(ms) > 0 {
		db.notes.fire()
	}
	return err == nil, err
}

var errStaleRound = fmt.Errorf("a request of this round is another now")

// settleReminders ends the reminders that a request which just ended was the last open one of; the others are to be
// written anew.
func settleReminders(tx *sql.Tx, id int64, now time.Time) error {
	const of = `over=0 AND EXISTS (SELECT 1 FROM json_each(reminders.requests) WHERE value=?)`
	if _, err := tx.Exec(`UPDATE reminders SET stale=1 WHERE `+of, id); err != nil {
		return err
	}
	const none = ` AND NOT EXISTS (SELECT 1 FROM json_each(reminders.requests) j JOIN requests r ON r.id=j.value WHERE r.state='open')`
	if _, err := tx.Exec(`UPDATE notifications SET read=?, push=CASE push WHEN 'waits' THEN 'none' ELSE push END
		WHERE read IS NULL AND substr(key,1,7)='remind:' AND key IN (SELECT key FROM reminders WHERE `+of+none+`)`, now.Unix(), id); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE reminders SET over=1, stale=0, due=?, tries=0,
		chat=CASE WHEN asks AND (chat='sent' OR chat='waits' AND tries>0) THEN 'closing' WHEN chat='waits' THEN 'done' ELSE chat END WHERE `+of+none, now.Unix(), id)
	return err
}

// dropReminded takes a request out of a login's reminder, which is written anew, or goes when nothing open is left in it.
func dropReminded(tx *sql.Tx, id int64, login string) error {
	if _, err := tx.Exec(`UPDATE reminders SET stale=1, requests=(SELECT json_group_array(value) FROM json_each(reminders.requests) WHERE value<>?)
		WHERE login=? AND over=0 AND EXISTS (SELECT 1 FROM json_each(reminders.requests) WHERE value=?)`, id, login, id); err != nil {
		return err
	}
	const none = `login=? AND over=0 AND NOT EXISTS (SELECT 1 FROM json_each(reminders.requests) j JOIN requests r ON r.id=j.value WHERE r.state='open')`
	if _, err := tx.Exec(`DELETE FROM notifications WHERE read IS NULL AND key IN (SELECT key FROM reminders WHERE `+none+`)`, login); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE reminders SET over=1, stale=0, chat='done' WHERE `+none, login)
	return err
}

func (db *DB) reminders(where string, args ...any) ([]Reminder, error) {
	rows, err := db.sql.Query(`SELECT key, login, email, requests, at, chat, due, tries, asks FROM reminders WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reminder
	for rows.Next() {
		var m Reminder
		var ids string
		var at, due int64
		if err := rows.Scan(&m.Key, &m.Login, &m.Email, &ids, &at, &m.Chat, &due, &m.Tries, &m.Asks); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(ids), &m.Requests); err != nil {
			return nil, fmt.Errorf("reminder %s: %w", m.Key, err)
		}
		m.At, m.Due = time.Unix(at, 0), timeOr0(due)
		out = append(out, m)
	}
	return out, rows.Err()
}

// ReminderByKey is one reminder, nil for none.
func (db *DB) ReminderByKey(key string) (*Reminder, error) {
	l, err := db.reminders(`key=?`, key)
	if err != nil || len(l) == 0 {
		return nil, err
	}
	return &l[0], nil
}

// DueReminders are those that are to go to a chat by now, or to be closed there.
func (db *DB) DueReminders(now time.Time) ([]Reminder, error) {
	return db.reminders(`chat IN ('waits','closing') AND due<=? ORDER BY due, key`, now.Unix())
}

// StaleReminders are those of which a part was answered.
func (db *DB) StaleReminders() ([]Reminder, error) {
	return db.reminders(`stale=1 AND over=0 ORDER BY key`)
}

// RewordReminder writes a reminder's notification anew, unless it was read.
func (db *DB) RewordReminder(key, title, body string) error {
	err := db.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE notifications SET title=?, body=? WHERE key=? AND read IS NULL`, title, body, key); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE reminders SET stale=0 WHERE key=?`, key)
		return err
	})
	if err == nil {
		db.notes.fire()
	}
	return err
}

// SetReminder writes where a reminder stands in the chat, unless that moved since it was read.
func (db *DB) SetReminder(m Reminder, was string) (bool, error) {
	return db.changed(`UPDATE reminders SET chat=?, due=?, tries=? WHERE key=? AND chat=?`, m.Chat, unixOr0(m.Due), m.Tries, m.Key, was)
}
