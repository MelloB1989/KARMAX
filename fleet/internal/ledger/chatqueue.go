package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// queueSchema: messages of people to Claude Code sessions of the desk, from
// when fleetd took them until the session's transcript has them
// (internal/server/chatqueue.go). ord is the order in which they go in, one for
// everybody in a session. of tells a later session of the same name apart, as
// with files. sum is of the text as it was typed in; msg is the transcript's
// message that it became; whysince is since when it waits for why.
const queueSchema = `
CREATE TABLE IF NOT EXISTS chat_queue (
  id TEXT PRIMARY KEY, ord INTEGER NOT NULL, session TEXT NOT NULL, of TEXT NOT NULL, login TEXT NOT NULL, client TEXT NOT NULL,
  who TEXT NOT NULL, way TEXT NOT NULL, by TEXT NOT NULL, asked TEXT NOT NULL, text TEXT NOT NULL, files TEXT NOT NULL, stays INTEGER NOT NULL,
  at INTEGER NOT NULL, state TEXT NOT NULL, why TEXT NOT NULL DEFAULT '', went INTEGER NOT NULL DEFAULT 0, ended INTEGER NOT NULL DEFAULT 0,
  sum TEXT NOT NULL DEFAULT '', msg TEXT NOT NULL DEFAULT '', away INTEGER NOT NULL DEFAULT 0,
  addr TEXT NOT NULL DEFAULT '', seen INTEGER NOT NULL DEFAULT 0, told INTEGER NOT NULL DEFAULT 0, whysince INTEGER NOT NULL DEFAULT 0, claude TEXT NOT NULL DEFAULT '');
CREATE UNIQUE INDEX IF NOT EXISTS chat_queue_ord ON chat_queue(session, ord);
CREATE UNIQUE INDEX IF NOT EXISTS chat_queue_client ON chat_queue(session, of, login, client) WHERE client<>'';
CREATE INDEX IF NOT EXISTS chat_queue_state ON chat_queue(state, session);
CREATE INDEX IF NOT EXISTS chat_queue_sum ON chat_queue(session, sum);
`

// A queued message's State. Only waiting and going are not final.
const (
	QueueWaiting = "waiting"
	QueueGoing   = "going"   // it is being typed in: it cannot be taken back any more
	QueueSent    = "sent"    // Claude Code has it
	QueueBack    = "back"    // taken back
	QueueExpired = "expired" // it waited too long
	QueueRefused = "refused" // its writer may no longer write there, or the session is over
	QueueUnsure  = "unsure"  // it was being typed in, and nothing says whether it arrived
)

// What Enqueue refuses.
var (
	ErrQueueOther = errors.New("this id was used for another message: make a new one for each")
	ErrQueueMine  = errors.New("as many of one's own messages wait for this session as there may be")
	ErrQueueFull  = errors.New("as many messages wait for this session as there may be")
	ErrQueueAway  = errors.New("this message was taken back, and does not go: a new one has an id of its own")
	ErrNoQueued   = errors.New("no such message waits here")
)

// Queued is one message of the queue.
type Queued struct {
	ID          string
	Ord         int64
	Session, Of string
	Login       string // of the writer, in small letters
	Client      string // the client's own id of it, "" for none
	Who         tailnet.Who
	Way         string     // how it came (who.App)
	By          who.Person // the writer as they were when they wrote
	Asked       string     // a sum of what was asked, which an id is good for
	Text        string
	Files       []string // ids
	// Stays: the client knows that a message can wait; else it is taken out when the client is answered.
	Stays       bool
	At          time.Time
	State, Why  string
	Went, Ended time.Time
	Sum, Msg    string
	Claude      string    // the id of the Claude Code session that it went into, "" when that was not known
	Addr        string    // of the writer's device in the tailnet
	Away        bool      // its writer took it back, or put it away: it never goes under this id
	Seen        time.Time // when its writer was first shown that it did not go
}

// Over says that nothing more happens to it by itself.
func (q Queued) Over() bool { return q.State != QueueWaiting && q.State != QueueGoing }

const queueCols = `id, ord, session, of, login, client, who, way, by, asked, text, files, stays, at, state, why, went, ended, sum, msg, addr, seen, away, claude`

// queueUndone are the messages that did not go, and that their writer has not put away.
const queueUndone = `state IN ('expired', 'refused', 'unsure') AND away=0`

func scanQueued(row interface{ Scan(...any) error }) (q Queued, err error) {
	var wh, by, files string
	var at, went, ended, seen int64
	if err = row.Scan(&q.ID, &q.Ord, &q.Session, &q.Of, &q.Login, &q.Client, &wh, &q.Way, &by, &q.Asked, &q.Text, &files, &q.Stays,
		&at, &q.State, &q.Why, &went, &ended, &q.Sum, &q.Msg, &q.Addr, &seen, &q.Away, &q.Claude); err != nil {
		return q, err
	}
	when := func(ms int64) time.Time {
		if ms == 0 {
			return time.Time{}
		}
		return time.UnixMilli(ms).UTC()
	}
	q.At, q.Went, q.Ended, q.Seen = when(at), when(went), when(ended), when(seen)
	return q, errors.Join(json.Unmarshal([]byte(wh), &q.Who), json.Unmarshal([]byte(by), &q.By), json.Unmarshal([]byte(files), &q.Files))
}

func (db *DB) queued(where string, args ...any) (out []Queued, err error) {
	rows, err := db.sql.Query(`SELECT `+queueCols+` FROM chat_queue WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		q, err := scanQueued(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// Enqueue puts a message behind all others of its session, and answers it as
// it stands. One whose client's id is there already is not put in twice: it is
// answered as it is, or, when it did not go (back, expired, refused), put in
// again at the end. unsure is never put in again: it may be there. mine and
// all are how many may wait, of one person and of everybody.
func (db *DB) Enqueue(q Queued, mine, all int) (Queued, error) {
	q.Login = strings.ToLower(q.Login)
	wh, err := json.Marshal(q.Who)
	if err != nil {
		return q, err
	}
	by, err := json.Marshal(q.By)
	if err != nil {
		return q, err
	}
	files, err := json.Marshal(q.Files)
	if err != nil {
		return q, err
	}
	tx, err := db.sql.Begin()
	if err != nil {
		return q, err
	}
	defer tx.Rollback()
	old, err := Queued{}, sql.ErrNoRows
	if q.Client != "" {
		old, err = scanQueued(tx.QueryRow(`SELECT `+queueCols+` FROM chat_queue WHERE session=? AND of=? AND login=? AND client=?`, q.Session, q.Of, q.Login, q.Client))
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return q, err
	case old.Asked != q.Asked:
		return old, ErrQueueOther
	case old.Away: // a client that repeats what it got no answer to must not send what its person took back
		return old, ErrQueueAway
	case !slices.Contains([]string{QueueBack, QueueExpired, QueueRefused}, old.State):
		if q.Stays && !old.Stays { // whoever asks now is told that it waits, so nobody takes it out for the one before
			if _, err := tx.Exec(`UPDATE chat_queue SET stays=1 WHERE id=?`, old.ID); err != nil {
				return old, err
			}
			old.Stays = true
			return old, tx.Commit()
		}
		return old, nil
	default:
		q.ID = old.ID
	}
	var own, n int
	if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(SUM(login=?), 0) FROM chat_queue WHERE session=? AND state IN (?, ?)`,
		q.Login, q.Session, QueueWaiting, QueueGoing).Scan(&n, &own); err != nil {
		return q, err
	}
	if own >= mine {
		return q, ErrQueueMine
	}
	if n >= all {
		return q, ErrQueueFull
	}
	if err := tx.QueryRow(`SELECT COALESCE(MAX(ord), 0) + 1 FROM chat_queue WHERE session=?`, q.Session).Scan(&q.Ord); err != nil {
		return q, err
	}
	q.State, q.Why, q.Went, q.Ended, q.Sum, q.Msg = QueueWaiting, "", time.Time{}, time.Time{}, "", ""
	if _, err := tx.Exec(`INSERT OR REPLACE INTO chat_queue(id, ord, session, of, login, client, who, way, by, asked, text, files, stays, at, state, addr)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, q.ID, q.Ord, q.Session, q.Of, q.Login, q.Client, string(wh), q.Way, string(by), q.Asked, q.Text, string(files),
		q.Stays, q.At.UnixMilli(), q.State, q.Addr); err != nil {
		return q, err
	}
	return q, tx.Commit()
}

// QueuedByID is one message.
func (db *DB) QueuedByID(id string) (Queued, error) {
	q, err := scanQueued(db.sql.QueryRow(`SELECT `+queueCols+` FROM chat_queue WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNoQueued
	}
	return q, err
}

// QueueOpen are a session's messages that are not over, in their order.
func (db *DB) QueueOpen(session string) ([]Queued, error) {
	return db.queued(`session=? AND state IN (?, ?) ORDER BY ord`, session, QueueWaiting, QueueGoing)
}

// QueueSessions are the sessions that messages wait for.
func (db *DB) QueueSessions() (out []string, err error) {
	rows, err := db.sql.Query(`SELECT DISTINCT session FROM chat_queue WHERE state IN (?, ?)`, QueueWaiting, QueueGoing)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// QueueShown are what login is to see of a session's queue, in its order: what
// is not over, what went since sent and is in no transcript yet, and of their
// own what did not go, for as long as they have not seen it, or saw it since ended.
func (db *DB) QueueShown(session, of, login string, sent, ended time.Time) ([]Queued, error) {
	return db.queued(`session=? AND of=? AND (state IN (?, ?) OR state=? AND msg='' AND went>=? OR `+queueUndone+` AND login=lower(?) AND (seen=0 OR seen>=?)) ORDER BY ord`,
		session, of, QueueWaiting, QueueGoing, QueueSent, sent.UnixMilli(), login, ended.UnixMilli())
}

// QueueHad are the messages of all sessions that went between two times, were sent, and are in no transcript yet.
func (db *DB) QueueHad(since, until time.Time) ([]Queued, error) {
	return db.queued(`state=? AND msg='' AND went>=? AND went<=? ORDER BY session, ord`, QueueSent, since.UnixMilli(), until.UnixMilli())
}

// QueueUndone are login's messages to any session that did not go, and that they have not seen, or saw since ended.
func (db *DB) QueueUndone(login string, ended time.Time) ([]Queued, error) {
	return db.queued(queueUndone+` AND login=lower(?) AND (seen=0 OR seen>=?) ORDER BY ended, session, ord`, login, ended.UnixMilli())
}

// QueueSeen notes that a message that did not go was shown to its writer.
func (db *DB) QueueSeen(id string, at time.Time) error {
	_, err := db.sql.Exec(`UPDATE chat_queue SET seen=? WHERE id=? AND seen=0 AND `+queueUndone, at.UnixMilli(), id)
	return err
}

// QueueUntold are the messages that did not go, and those of QueueHung that did,
// whose writers nobody told yet: neither a notification, nor the request
// itself, which is held for held at most.
func (db *DB) QueueUntold(held time.Duration) ([]Queued, error) {
	return db.queued(`(`+queueUndone+` AND (told=0 AND (stays=1 OR ended-at>=?) OR told=?) OR state=? AND told=?) ORDER BY ended, session, ord`,
		held.Milliseconds(), queueHung, QueueSent, queueHung)
}

// queueHung is told of a message whose client hung up while it stood in the
// input box, and nobody knows it by an id: its writer hears how it ended,
// also that it went in after all.
const queueHung = -1

// QueueHung notes that; not when the message is over.
func (db *DB) QueueHung(id string) (bool, error) {
	return moved(db.sql.Exec(`UPDATE chat_queue SET told=? WHERE id=? AND stays=0 AND state=?`, queueHung, id, QueueGoing))
}

// QueueStuck are the messages that were left standing in the input box of a
// session, or of all with "", since then, the last first: until one that went
// after it is in, or its own transcript has it.
func (db *DB) QueueStuck(session string, since time.Time) ([]Queued, error) {
	return db.queued(`state=? AND why='stands' AND ended>=? AND (?='' OR session=?)
		AND NOT EXISTS(SELECT 1 FROM chat_queue y WHERE y.session=chat_queue.session AND y.state=? AND y.went>chat_queue.ended) ORDER BY ended DESC, ord DESC`,
		QueueUnsure, since.UnixMilli(), session, session, QueueSent)
}

// QueueOut has a message that stood in the input box, and was taken out of it,
// be over. Its writer is told anew.
func (db *DB) QueueOut(id, state, why string, at time.Time) (bool, error) {
	return moved(db.sql.Exec(`UPDATE chat_queue SET state=?, why=?, ended=?, seen=0, told=CASE told WHEN ? THEN told ELSE 0 END, away=? WHERE id=? AND msg='' AND state IN (?, ?)`,
		state, why, at.UnixMilli(), queueHung, state == QueueBack, id, QueueGoing, QueueUnsure))
}

// QueueTold notes that the writer of a message that did not go was told.
func (db *DB) QueueTold(id string) error {
	_, err := db.sql.Exec(`UPDATE chat_queue SET told=1 WHERE id=?`, id)
	return err
}

// QueueIsUndone says that a message did not go and is not put away.
func (db *DB) QueueIsUndone(id string) (is bool, err error) {
	err = db.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM chat_queue WHERE id=? AND `+queueUndone+`)`, id).Scan(&is)
	return is, err
}

// QueueGiveUp takes out a message that waits, whose request ends, unless another request was told that it stays.
func (db *DB) QueueGiveUp(id, why string, at time.Time) (bool, error) {
	return moved(db.sql.Exec(`UPDATE chat_queue SET state=?, why=?, ended=? WHERE id=? AND stays=0 AND state=?`, QueueBack, why, at.UnixMilli(), id, QueueWaiting))
}

// QueueMove takes a message from one of the states from to state, false when it is in none of them.
func (db *DB) QueueMove(id, state, why string, at time.Time, from ...string) (bool, error) {
	in, args := strings.TrimSuffix(strings.Repeat("?,", len(from)), ","), []any{state, why, state, QueueWaiting, state, QueueGoing, at.UnixMilli(), id}
	for _, f := range from {
		args = append(args, f)
	}
	return moved(db.sql.Exec(`UPDATE chat_queue SET state=?, why=?, ended=CASE WHEN ?=? OR ?=? THEN 0 ELSE ? END WHERE id=? AND state IN (`+in+`)`, args...))
}

// QueueInto notes the Claude Code session that a message is about to go into.
func (db *DB) QueueInto(id, claude string) error {
	_, err := db.sql.Exec(`UPDATE chat_queue SET claude=? WHERE id=? AND state=?`, claude, id, QueueWaiting)
	return err
}

// QueueGo has a message be going, with the sum of what is typed in, and says
// whether it still may. One that was going keeps the time it first went.
func (db *DB) QueueGo(id, sum string, at time.Time) (bool, error) {
	return moved(db.sql.Exec(`UPDATE chat_queue SET went=CASE WHEN state=? THEN went ELSE ? END, why=CASE WHEN state=? THEN why ELSE '' END, sum=?, state=? WHERE id=? AND state IN (?, ?)`,
		QueueGoing, at.UnixMilli(), QueueGoing, sum, QueueGoing, id, QueueWaiting, QueueGoing))
}

// QueueWhy says why a message still waits, and whether that is new.
func (db *DB) QueueWhy(id, why string, at time.Time) (bool, error) {
	return moved(db.sql.Exec(`UPDATE chat_queue SET why=?, whysince=? WHERE id=? AND why<>? AND state IN (?, ?)`, why, at.UnixMilli(), id, why, QueueWaiting, QueueGoing))
}

// QueueBoxed are the messages that have waited since before for words of
// somebody's in the input box of their session to be sent or taken out.
func (db *DB) QueueBoxed(before time.Time) ([]Queued, error) {
	return db.queued(`state=? AND why='box' AND whysince>0 AND whysince<=? ORDER BY session, ord`, QueueWaiting, before.UnixMilli())
}

// QueueEnd ends the messages that wait for a session: of all of them, or of all but one of.
func (db *DB) QueueEnd(session, but, state, why string, at time.Time) (int64, error) {
	return many(db.sql.Exec(`UPDATE chat_queue SET state=?, why=?, ended=? WHERE session=? AND of<>? AND state=?`, state, why, at.UnixMilli(), session, but, QueueWaiting))
}

// QueueTakeBack has a message that waits be taken back by its writer.
func (db *DB) QueueTakeBack(id string, at time.Time) (bool, error) {
	return moved(db.sql.Exec(`UPDATE chat_queue SET state=?, why='', ended=?, away=1 WHERE id=? AND state=?`, QueueBack, at.UnixMilli(), id, QueueWaiting))
}

// QueueForget forgets the words of a session that is gone, in its queue and in
// the answers to its questions. What did not go is kept for its writer, who
// is to see it, until they put it away or DropQueued does it.
func (db *DB) QueueForget(session string) error {
	_, err := db.sql.Exec(`UPDATE chat_queue SET text='' WHERE session=? AND text<>'' AND state NOT IN (?, ?) AND NOT (`+queueUndone+`)`, session, QueueWaiting, QueueGoing)
	_, aerr := db.sql.Exec(`DELETE FROM chat_answers WHERE session=?`, session)
	return errors.Join(err, aerr)
}

// QueueKept are the sessions of which QueueForget would forget something.
func (db *DB) QueueKept() (all []string, err error) {
	rows, err := db.sql.Query(`SELECT session FROM chat_queue WHERE text<>'' AND state NOT IN (?, ?) AND NOT (`+queueUndone+`) UNION SELECT session FROM chat_answers`, QueueWaiting, QueueGoing)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		all = append(all, s)
	}
	return all, rows.Err()
}

// QueueExpire ends what waits in session since before.
func (db *DB) QueueExpire(session string, before, at time.Time) (int64, error) {
	return many(db.sql.Exec(`UPDATE chat_queue SET state=?, ended=? WHERE session=? AND at<? AND state=?`, QueueExpired, at.UnixMilli(), session, before.UnixMilli(), QueueWaiting))
}

// QueueLeft takes out, at fleetd's start, what clients that know of no queue
// left waiting: they were told nothing, and are not there to be told.
func (db *DB) QueueLeft(at time.Time) (int64, error) {
	return many(db.sql.Exec(`UPDATE chat_queue SET state=?, why='restart', ended=? WHERE stays=0 AND state=?`, QueueBack, at.UnixMilli(), QueueWaiting))
}

// QueueAway puts away a message of login's that did not go: it is not shown again.
func (db *DB) QueueAway(id, login string) (bool, error) {
	return moved(db.sql.Exec(`UPDATE chat_queue SET away=1 WHERE id=? AND login=lower(?) AND state IN (?, ?, ?, ?)`, id, login, QueueBack, QueueExpired, QueueRefused, QueueUnsure))
}

// QueueClaim is the id here of a transcript's message whose text has sum, ""
// when it did not come through the queue. It is the
// first that went by at and is no other message's: that is the order in which
// they come into the transcript; one that is unsure only when
// there is no other, since its writer may have written it anew. That one is
// sent, now that it is found; one that is going is only marked, and whoever
// types it in says the rest. All who read the message at once get the same.
func (db *DB) QueueClaim(session, msg, sum string, at time.Time) (string, error) {
	tx, err := db.sql.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	// Most messages of a transcript are none of the queue's, and are read again and again: looked up before anything is written.
	q, err := scanQueued(tx.QueryRow(`SELECT `+queueCols+` FROM chat_queue WHERE session=? AND sum=? AND msg=?`, session, sum, msg))
	if !errors.Is(err, sql.ErrNoRows) {
		return q.ID, err
	}
	q, err = scanQueued(tx.QueryRow(`SELECT `+queueCols+` FROM chat_queue WHERE session=? AND sum=? AND msg='' AND state IN (?, ?, ?) AND went<=? ORDER BY state=?, ord LIMIT 1`,
		session, sum, QueueGoing, QueueSent, QueueUnsure, at.UnixMilli(), QueueUnsure))
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if q.State == QueueUnsure {
		q.State, q.Why = QueueSent, ""
	}
	if _, err := tx.Exec(`UPDATE chat_queue SET msg=?, text='', state=?, why=? WHERE id=?`, msg, q.State, q.Why, q.ID); err != nil {
		return "", err
	}
	return q.ID, tx.Commit()
}

// QueueTwin says that another message of the same words went into session since then.
func (db *DB) QueueTwin(q Queued, since time.Time) (is bool, err error) {
	err = db.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM chat_queue WHERE session=? AND sum=? AND id<>? AND state IN (?, ?) AND went>=?)`,
		q.Session, q.Sum, q.ID, QueueSent, QueueUnsure, since.UnixMilli()).Scan(&is)
	return is, err
}

// DropQueued forgets the words of what was over before words, and all of it
// but the last kept, except what its writer has yet to see: their ids are what a transcript's messages are called by.
func (db *DB) DropQueued(words time.Time, kept int) error {
	_, err := db.sql.Exec(`UPDATE chat_queue SET text='' WHERE text<>'' AND state NOT IN (?, ?) AND max(ended, went)<? AND NOT (`+queueUndone+` AND (seen=0 OR seen>=?))`,
		QueueWaiting, QueueGoing, words.UnixMilli(), words.UnixMilli())
	if err != nil {
		return err
	}
	_, err = db.sql.Exec(`DELETE FROM chat_queue WHERE state NOT IN (?, ?) AND NOT (`+queueUndone+` AND seen=0) AND rowid NOT IN (SELECT rowid FROM chat_queue ORDER BY at DESC LIMIT ?)`, QueueWaiting, QueueGoing, kept)
	return err
}

func moved(res sql.Result, err error) (bool, error) {
	n, err := many(res, err)
	return n > 0, err
}

func many(res sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, fmt.Errorf("the queue of messages: %w", err)
	}
	return res.RowsAffected()
}
