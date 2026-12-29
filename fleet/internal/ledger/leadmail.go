package ledger

import (
	"database/sql"
	"errors"
	"time"
)

// lead_mail is what a project's lead session is still to be told of, by fleetd itself: an agent's report, question or
// block. A table of its own, so that an older fleetd runs on the ledger and what it filed wakes nobody later.
const leadMailSchema = `
CREATE TABLE IF NOT EXISTS lead_mail (
  id INTEGER PRIMARY KEY AUTOINCREMENT, project TEXT NOT NULL, relay INTEGER, own INTEGER NOT NULL DEFAULT 0,
  task TEXT NOT NULL, agent TEXT NOT NULL, kind TEXT NOT NULL, line TEXT NOT NULL, at INTEGER NOT NULL,
  sending INTEGER, told INTEGER, alerted INTEGER);
CREATE INDEX IF NOT EXISTS lead_mail_untold ON lead_mail(project, id) WHERE told IS NULL;
CREATE INDEX IF NOT EXISTS lead_mail_relay ON lead_mail(relay);
`

// LeadMail is one such word. Relay is the message it is about, 0 for none; Own says that message is addressed to the
// lead, and so is delivered once its session has this.
type LeadMail struct {
	ID      int64
	Project string
	Relay   int64
	Own     bool
	Task    string
	Agent   string
	Kind    string
	Line    string
	At      time.Time
	Sending time.Time // when a send of it began that has not ended: one of a fleetd that stopped in it may have arrived
	Maybe   int       // sends of it that ran out of time, and may have arrived
	Again   time.Time // not to be tried before
	Alerted time.Time // when the operator was told that the lead does not have it
}

// AddRelayMail records a message as AddRelay does and, with m, what its project's lead is told of it: both or neither.
func (db *DB) AddRelayMail(r Relay, m *LeadMail) (int64, error) {
	if m == nil {
		return db.addRelay(r)
	}
	tx, err := db.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := addRelay(tx, r)
	if err != nil {
		return 0, err
	}
	m.Relay = id
	if err := addLeadMail(tx, *m); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// AddLeadMail records what a lead is to be told that is no message.
func (db *DB) AddLeadMail(m LeadMail) error { return addLeadMail(db.sql, m) }

func addLeadMail(e execer, m LeadMail) error {
	_, err := e.Exec(`INSERT INTO lead_mail(project, relay, own, task, agent, kind, line, at) VALUES(?,?,?,?,?,?,?,?)`,
		m.Project, nullInt(m.Relay), m.Own, m.Task, m.Agent, KindOr(m.Kind), m.Line, m.At.Unix())
	return err
}

// UntoldLeads is what the leads are still to be told, oldest first.
func (db *DB) UntoldLeads() ([]LeadMail, error) {
	rows, err := db.sql.Query(`SELECT id, project, COALESCE(relay,0), own, task, agent, kind, line, at, sending, alerted, COALESCE(maybe,0), again
		FROM lead_mail WHERE told IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LeadMail
	for rows.Next() {
		var m LeadMail
		var at int64
		var sending, alerted, again sql.NullInt64
		if err := rows.Scan(&m.ID, &m.Project, &m.Relay, &m.Own, &m.Task, &m.Agent, &m.Kind, &m.Line, &at, &sending, &alerted, &m.Maybe, &again); err != nil {
			return nil, err
		}
		m.At, m.Sending, m.Alerted, m.Again = time.Unix(at, 0), fromUnix(sending), fromUnix(alerted), fromUnix(again)
		out = append(out, m)
	}
	return out, rows.Err()
}

// SendingLeadMail records that a word is on its way to its lead; false when the lead has it already, from a wait.
func (db *DB) SendingLeadMail(id int64, now time.Time) (bool, error) {
	return db.changed(`UPDATE lead_mail SET sending=? WHERE id=? AND told IS NULL`, now.Unix(), id)
}

// LeadMailUnsent records that a send of these did not get through.
func (db *DB) LeadMailUnsent(ids []int64) error {
	return db.leadMail(`UPDATE lead_mail SET sending=NULL WHERE told IS NULL AND id=?`, nil, ids)
}

// LeadMailMaybe records how often a word may have arrived, with no send of it on its way, and when it is tried again.
func (db *DB) LeadMailMaybe(id int64, times int, again time.Time) error {
	_, err := db.sql.Exec(`UPDATE lead_mail SET sending=NULL, maybe=?, again=? WHERE told IS NULL AND id=?`, times, again.Unix(), id)
	return err
}

// LeadMailAlerted records that the operator was told of these.
func (db *DB) LeadMailAlerted(ids []int64, now time.Time) error {
	return db.leadMail(`UPDATE lead_mail SET alerted=? WHERE id=?`, []any{now.Unix()}, ids)
}

// LeadMailDropped ends these without the lead having them.
func (db *DB) LeadMailDropped(ids []int64, now time.Time) error {
	return db.leadMail(`UPDATE lead_mail SET told=? WHERE told IS NULL AND id=?`, []any{now.Unix()}, ids)
}

func (db *DB) leadMail(q string, args []any, ids []int64) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.Exec(q, append(args[:len(args):len(args)], id)...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LeadHas records that a lead's session has these: the messages to it among them are delivered now.
func (db *DB) LeadHas(ids []int64, now time.Time) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if err := leadHas(tx, "id", id, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// leadHas is LeadHas for the word whose column (id or relay) is id.
func leadHas(tx *sql.Tx, column string, id int64, now time.Time) error {
	if _, err := tx.Exec(`UPDATE relays SET delivered=1, delivered_at=? WHERE NOT COALESCE(delivered,0)
		AND id IN (SELECT relay FROM lead_mail WHERE own AND `+column+`=?)`, now.Unix(), id); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE lead_mail SET told=? WHERE told IS NULL AND `+column+`=?`, now.Unix(), id)
	return err
}

// What became of a message a lead's wait would hand over (HandLead).
const (
	LeadHanded  = "handed"  // the wait has it, and nothing else tells the lead of it
	LeadSending = "sending" // it is on its way to the lead's session right now: look again
	LeadTold    = "told"    // the lead's session was told of it while the wait looked on
)

// HandLead begins to give a wait of a project's lead a message, so that the lead's session is not told of it too. It is
// the lead's only with LeadTook; LeadTookNot puts it back. With met, the wait found it on its way before: once told, it
// is not handed over as well. A progress note is not marked, as nothing would take the mark of a stopped fleetd away.
func (db *DB) HandLead(project string, relay int64, met bool, now time.Time) (string, error) {
	var sending, told bool
	err := db.sql.QueryRow(`SELECT sending IS NOT NULL AND told IS NULL, told IS NOT NULL AND (NOT own OR
		EXISTS (SELECT 1 FROM relays WHERE id=relay AND delivered)) FROM lead_mail WHERE relay=? AND project=?`, relay, project).Scan(&sending, &told)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return "", err
	case told && met:
		return LeadTold, nil
	case sending:
		return LeadSending, nil
	default:
		if _, err := db.sql.Exec(`UPDATE lead_mail SET sending=? WHERE relay=? AND told IS NULL AND kind<>'progress'`, now.Unix(), relay); err != nil {
			return "", err
		}
	}
	return LeadHanded, nil
}

// LeadTook records that a lead's wait has a message. With a reader, their cursor on the task moves past it.
func (db *DB) LeadTook(relay int64, task, reader string, now time.Time) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := leadHas(tx, "relay", relay, now); err != nil {
		return err
	}
	if reader != "" {
		if err := setCursor(tx, task, reader, relay); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LeadTookNot records that what a wait was given did not get to it.
func (db *DB) LeadTookNot(relay int64) error {
	_, err := db.sql.Exec(`UPDATE lead_mail SET sending=NULL WHERE relay=? AND told IS NULL`, relay)
	return err
}
