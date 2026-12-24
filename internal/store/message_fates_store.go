package store

import (
	"database/sql"
	"errors"
	"fmt"
	"github.com/MelloB1989/karmax/internal/withheld"
	"strings"
	"time"
)

// MessageKey names one message as one account received it.
type MessageKey struct {
	Service string // the channel's type
	Account string // the KARMAX channel id it came in on
	Chat    string // the provider's conversation id
	ID      string // the provider's message id
}

// MessageFate is what became of a message after it was said: the one row a
// message's edits and deletions, and its own saving, read and write by
// compare-and-set on Rev. Held is the comms package's own record of
// revisions not decided yet; this package keeps it as it is given.
type MessageFate struct {
	Key     MessageKey
	RowID   string // the id its stored copy has, or will have, in channel_messages
	Rev     int64
	Deleted bool
	Hide    bool  // a deletion waits to be decided: readers show it deleted
	EditAt  int64 // when the edit its stored text is from was made; 0 for none
	Held    string
	FirstAt int64 // when the oldest revision in Held came
	NextAt  int64 // when Held is to be decided again
	Tries   int
}

// FateRead is a fate as read, with the stored message it governs.
type FateRead struct {
	Fate   MessageFate
	Exists bool                 // a fate row was there
	Orig   StoredChannelMessage // the stored message, by any of the ids asked for
	Found  bool
}

// FateWrite is what one transaction makes of a fate.
type FateWrite struct {
	Fate *MessageFate // written (Rev advanced); nil leaves the row as it is
	Drop bool         // the row is removed: nothing is left to decide or keep
	// Insert is the message itself, stored with its fate.
	Insert *StoredChannelMessage
	// Content, when set, becomes the stored text of the message read.
	Content *string
	Outbox  []RevisionOutboxRow
	// Clear removes what memory was still to be told of the message: a
	// deletion makes an edit not yet told moot, and its words must go.
	Clear bool
}

// RevisionOutboxRow is one revision memory is still to be told of.
type RevisionOutboxRow struct {
	ID        string
	Key       MessageKey
	Seq       int64
	Body      string
	Tries     int
	NextAt    int64
	CreatedAt int64
	GivenUp   bool
}

// ErrFateRace is a fate, or the message it governs, changed since it was
// read: read it again and decide again.
var ErrFateRace = errors.New("message fate changed since it was read")

const fateCols = `row_id, rev, deleted, hide, edit_at, held, first_at, next_at, tries`

func scanFate(row interface{ Scan(...any) error }, f *MessageFate) error {
	var deleted, hide int
	err := row.Scan(&f.RowID, &f.Rev, &deleted, &hide, &f.EditAt, &f.Held, &f.FirstAt, &f.NextAt, &f.Tries)
	f.Deleted, f.Hide = deleted != 0, hide != 0
	return err
}

func readFate(q workQuerier, k MessageKey) (MessageFate, bool, error) {
	f := MessageFate{Key: k}
	err := scanFate(q.QueryRow(`SELECT `+fateCols+` FROM message_fates WHERE service = ? AND account = ? AND chat = ? AND message_id = ?`,
		k.Service, k.Account, k.Chat, k.ID), &f)
	if errors.Is(err, sql.ErrNoRows) {
		return MessageFate{Key: k}, false, nil
	}
	return f, err == nil, err
}

// readStored is a chat's stored message as written, by the first of ids
// found: its words even when its fate hides them.
func readStored(q workQuerier, chat string, ids []string) (StoredChannelMessage, bool, error) {
	for _, id := range ids {
		var m StoredChannelMessage
		err := q.QueryRow(`SELECT id, channel_id, channel_type, sender_id, sender_name, direction, content, reply_to_id, metadata, created_at FROM channel_messages WHERE channel_id = ? AND id = ?`,
			chat, id).Scan(&m.ID, &m.ChannelID, &m.ChannelType, &m.SenderID, &m.SenderName, &m.Direction, &m.Content, &m.ReplyToID, &m.Metadata, &m.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return StoredChannelMessage{}, false, err
		}
		return m, true, nil
	}
	return StoredChannelMessage{}, false, nil
}

// ReadFate reads a message's fate and its stored copy, by any of ids.
func (s *Store) ReadFate(k MessageKey, ids []string) (FateRead, error) {
	var r FateRead
	err := s.WorkRead(func(t *WorkTx) error {
		var err error
		if r.Fate, r.Exists, err = readFate(t.q, k); err != nil {
			return err
		}
		r.Orig, r.Found, err = readStored(t.q, k.Chat, ids)
		return err
	})
	return r, err
}

// WriteFate makes w of the fate read, in one transaction, only while
// neither the fate nor the message it governs changed since: ErrFateRace
// otherwise, and nothing is written. Storing a message that is stored
// already fails as SaveChannelMessage does, and nothing is written either.
func (s *Store) WriteFate(read FateRead, ids []string, w FateWrite) error {
	k := read.Fate.Key
	return s.inTx(func(q workQuerier) error {
		now, exists, err := readFate(q, k)
		if err != nil {
			return err
		}
		if exists != read.Exists || (exists && now.Rev != read.Fate.Rev) {
			return ErrFateRace
		}
		orig, found, err := readStored(q, k.Chat, ids)
		if err != nil {
			return err
		}
		if found != read.Found || (found && (orig.ID != read.Orig.ID || orig.Content != read.Orig.Content)) {
			return ErrFateRace
		}
		if m := w.Insert; m != nil {
			if _, err := q.Exec(`INSERT INTO channel_messages (id, channel_id, channel_type, sender_id, sender_name, direction, content, reply_to_id, metadata) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				m.ID, m.ChannelID, m.ChannelType, m.SenderID, m.SenderName, m.Direction, withheld.Stored(m.Content, m.Direction == "outbound"), m.ReplyToID, m.Metadata); err != nil {
				return fmt.Errorf("save channel message: %w", err)
			}
		}
		if w.Content != nil && found {
			if _, err := q.Exec(`UPDATE channel_messages SET content = ? WHERE channel_id = ? AND id = ?`, withheld.Stored(*w.Content, orig.Direction == "outbound"), k.Chat, orig.ID); err != nil {
				return err
			}
		}
		if w.Clear {
			if _, err := q.Exec(`DELETE FROM revision_outbox WHERE service = ? AND account = ? AND chat = ? AND message_id = ?`,
				k.Service, k.Account, k.Chat, k.ID); err != nil {
				return err
			}
		}
		switch {
		case w.Drop:
			if _, err := q.Exec(`DELETE FROM message_fates WHERE service = ? AND account = ? AND chat = ? AND message_id = ?`,
				k.Service, k.Account, k.Chat, k.ID); err != nil {
				return err
			}
		case w.Fate != nil:
			f := *w.Fate
			at := time.Now().UnixNano()
			if exists {
				if _, err := q.Exec(`UPDATE message_fates SET row_id = ?, rev = rev + 1, deleted = ?, hide = ?, edit_at = ?, held = ?, first_at = ?, next_at = ?, tries = ?, updated_at = ?
					WHERE service = ? AND account = ? AND chat = ? AND message_id = ? AND rev = ?`,
					f.RowID, boolInt(f.Deleted), boolInt(f.Hide), f.EditAt, f.Held, f.FirstAt, f.NextAt, f.Tries, at,
					k.Service, k.Account, k.Chat, k.ID, now.Rev); err != nil {
					return err
				}
			} else if _, err := q.Exec(`INSERT INTO message_fates (service, account, chat, message_id, row_id, rev, deleted, hide, edit_at, held, first_at, next_at, tries, updated_at)
				VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?)`,
				k.Service, k.Account, k.Chat, k.ID, f.RowID, boolInt(f.Deleted), boolInt(f.Hide), f.EditAt, f.Held, f.FirstAt, f.NextAt, f.Tries, at); err != nil {
				if isUnique(err) {
					return ErrFateRace
				}
				return err
			}
		}
		for _, o := range w.Outbox {
			if _, err := q.Exec(`INSERT INTO revision_outbox (id, service, account, chat, message_id, seq, body, tries, next_at, created_at, given_up) VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0, ?, 0)`,
				o.ID, k.Service, k.Account, k.Chat, k.ID, o.Seq, o.Body, o.CreatedAt); err != nil {
				return err
			}
		}
		return nil
	})
}

func isUnique(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") || strings.Contains(msg, "duplicate")
}

// DueFates are the fates with revisions to decide again by now, oldest
// first, at most limit.
func (s *Store) DueFates(now int64, limit int) ([]MessageFate, error) {
	var out []MessageFate
	err := s.WorkRead(func(t *WorkTx) error {
		rows, err := t.q.Query(`SELECT service, account, chat, message_id, `+fateCols+` FROM message_fates
			WHERE held <> '' AND next_at <= ? ORDER BY next_at LIMIT ?`, now, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var f MessageFate
			var deleted, hide int
			if err := rows.Scan(&f.Key.Service, &f.Key.Account, &f.Key.Chat, &f.Key.ID, &f.RowID, &f.Rev, &deleted, &hide,
				&f.EditAt, &f.Held, &f.FirstAt, &f.NextAt, &f.Tries); err != nil {
				return err
			}
			f.Deleted, f.Hide = deleted != 0, hide != 0
			out = append(out, f)
		}
		return rows.Err()
	})
	return out, err
}

// DueRevisionOutbox is what memory is to be told by now, in the order it was
// written, at most limit rows.
func (s *Store) DueRevisionOutbox(now int64, limit int) ([]RevisionOutboxRow, error) {
	var out []RevisionOutboxRow
	err := s.WorkRead(func(t *WorkTx) error {
		rows, err := t.q.Query(`SELECT id, service, account, chat, message_id, seq, body, tries, next_at, created_at, given_up
			FROM revision_outbox ORDER BY seq LIMIT ?`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o RevisionOutboxRow
			var given int
			if err := rows.Scan(&o.ID, &o.Key.Service, &o.Key.Account, &o.Key.Chat, &o.Key.ID, &o.Seq, &o.Body, &o.Tries,
				&o.NextAt, &o.CreatedAt, &given); err != nil {
				return err
			}
			o.GivenUp = given != 0
			out = append(out, o)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	// The caller sees every row, due or not, so it can keep a message's
	// revisions in order: one not due holds back the later ones.
	_ = now
	return out, nil
}

// ClaimRevisionOutbox takes a row for the caller until next, only while its
// due time is still the one read: two runs never both take it.
func (s *Store) ClaimRevisionOutbox(id string, was, next int64) (bool, error) {
	var won bool
	err := s.inTx(func(q workQuerier) error {
		res, err := q.Exec(`UPDATE revision_outbox SET next_at = ? WHERE id = ? AND next_at = ?`, next, id, was)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		won = n == 1
		return err
	})
	return won, err
}

// SettleRevisionOutbox removes a row memory took.
func (s *Store) SettleRevisionOutbox(id string) error {
	return s.inTx(func(q workQuerier) error {
		_, err := q.Exec(`DELETE FROM revision_outbox WHERE id = ?`, id)
		return err
	})
}

// RetryRevisionOutbox records a failed try of a row: tried again at next, or
// given up.
func (s *Store) RetryRevisionOutbox(id string, tries int, next int64, givenUp bool) error {
	return s.inTx(func(q workQuerier) error {
		_, err := q.Exec(`UPDATE revision_outbox SET tries = ?, next_at = ?, given_up = ? WHERE id = ?`, tries, next, boolInt(givenUp), id)
		return err
	})
}

// fateHidden is the SQL that is true of a stored message cm whose fate says
// it is deleted, or that a deletion of it waits to be decided.
const fateHidden = `EXISTS (SELECT 1 FROM message_fates f WHERE f.chat = cm.channel_id AND f.row_id = cm.id AND (f.deleted = 1 OR f.hide = 1))`

// shownContent is a stored message's text as every reader sees it.
const shownContent = `CASE WHEN ` + fateHidden + ` THEN '(deleted)' ELSE cm.content END`
