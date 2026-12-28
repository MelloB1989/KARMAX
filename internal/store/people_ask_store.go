package store

import (
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"
)

// A people ask is one message to one person in their one-to-one chat, with the
// answer wanted from them when there is one (internal/opsask). It has a table
// of its own, so that nothing which lists or answers the operator's asks can
// see or decide one.

// PeopleAsk is one stored message to a person.
type PeopleAsk struct {
	ID, Code, Key, Email, Request string
	Text, ChoicesJSON             string
	WantsReply                    bool
	CallbackURL, CallbackToken    string
	// State is where the message itself stands.
	State, Error string
	Tries        int
	NextAt       time.Time
	// Where it was posted, and the chat user the person's address is there.
	Space, PersonUser, Thread, Message string
	// ReadTo is when the last message read for this ask was written.
	ReadTo time.Time
	// The person's answer, and whether the asker has it.
	AnswerState, Choice, Answer string
	AnswerTries                 int
	AnswerNextAt                time.Time
	// Note is the one line still owed to the person; NoteSeq counts them.
	Note      string
	NoteSeq   int
	CreatedAt time.Time
	// ClosedAt is when it was settled; CloseText the line that says so.
	ClosedAt  *time.Time
	CloseText string
	CloseTold bool
}

// People ask states, and those of its answer.
const (
	PeopleAskQueued = "queued"
	PeopleAskSent   = "sent"
	PeopleAskNoChat = "no_chat"

	PeopleAnswerPending = "pending"
	PeopleAnswerTaken   = "taken"
)

var (
	// ErrPeopleAskCode is a short code already taken by another people ask.
	ErrPeopleAskCode = errors.New("people ask code already in use")
	// ErrPeopleAskKey is a key that already has its message.
	ErrPeopleAskKey = errors.New("people ask key already in use")
)

var peopleAskDDL = []string{
	`CREATE TABLE IF NOT EXISTS people_asks (
		id             TEXT PRIMARY KEY,
		code           TEXT NOT NULL,
		ask_key        TEXT NOT NULL,
		email          TEXT NOT NULL,
		request        TEXT NOT NULL DEFAULT '',
		body           TEXT NOT NULL DEFAULT '',
		choices_json   TEXT NOT NULL DEFAULT '[]',
		wants_reply    INTEGER NOT NULL DEFAULT 0,
		callback_url   TEXT NOT NULL DEFAULT '',
		callback_token TEXT NOT NULL DEFAULT '',
		state          TEXT NOT NULL DEFAULT 'queued',
		last_error     TEXT NOT NULL DEFAULT '',
		tries          INTEGER NOT NULL DEFAULT 0,
		next_at        DATETIME NOT NULL,
		chat_space     TEXT NOT NULL DEFAULT '',
		person_user    TEXT NOT NULL DEFAULT '',
		thread         TEXT NOT NULL DEFAULT '',
		message        TEXT NOT NULL DEFAULT '',
		read_to        DATETIME NOT NULL,
		answer_state   TEXT NOT NULL DEFAULT '',
		choice         TEXT NOT NULL DEFAULT '',
		answer         TEXT NOT NULL DEFAULT '',
		answer_tries   INTEGER NOT NULL DEFAULT 0,
		answer_next_at DATETIME NOT NULL,
		note           TEXT NOT NULL DEFAULT '',
		note_seq       INTEGER NOT NULL DEFAULT 0,
		created_at     DATETIME NOT NULL,
		closed_at      DATETIME,
		close_text     TEXT NOT NULL DEFAULT '',
		close_told     INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_people_asks_key ON people_asks(ask_key)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_people_asks_code ON people_asks(code)`,
}

var peopleAskReady sync.Map // *Store -> struct{}

// EnsurePeopleAsks creates the people_asks table if it is not there yet.
func (s *Store) EnsurePeopleAsks() error {
	if _, ok := peopleAskReady.Load(s); ok {
		return nil
	}
	sch := buildSchema(peopleAskDDL)
	for _, stmt := range peopleAskDDL {
		out := s.d.DDL(stmt, sch)
		if strings.TrimSpace(out) == "" {
			continue
		}
		if _, err := s.db.Exec(out); err != nil && !s.d.Redundant(err) {
			return err
		}
	}
	peopleAskReady.Store(s, struct{}{})
	return nil
}

const peopleAskColumns = `id, code, ask_key, email, request, body, choices_json, wants_reply, callback_url, callback_token,
	state, last_error, tries, next_at, chat_space, person_user, thread, message, read_to,
	answer_state, choice, answer, answer_tries, answer_next_at, note, note_seq, created_at, closed_at, close_text, close_told`

func scanPeopleAsk(row rowScanner) (PeopleAsk, error) {
	var a PeopleAsk
	var reply, told int
	var closed sql.NullTime
	if err := row.Scan(&a.ID, &a.Code, &a.Key, &a.Email, &a.Request, &a.Text, &a.ChoicesJSON, &reply, &a.CallbackURL, &a.CallbackToken,
		&a.State, &a.Error, &a.Tries, &a.NextAt, &a.Space, &a.PersonUser, &a.Thread, &a.Message, &a.ReadTo,
		&a.AnswerState, &a.Choice, &a.Answer, &a.AnswerTries, &a.AnswerNextAt, &a.Note, &a.NoteSeq, &a.CreatedAt, &closed,
		&a.CloseText, &told); err != nil {
		return PeopleAsk{}, err
	}
	a.WantsReply, a.CloseTold = reply != 0, told != 0
	if closed.Valid {
		t := closed.Time
		a.ClosedAt = &t
	}
	return a, nil
}

// CreatePeopleAsk stores a new message. A key that has one is ErrPeopleAskKey,
// a taken code ErrPeopleAskCode.
func (s *Store) CreatePeopleAsk(a PeopleAsk) error {
	if err := s.EnsurePeopleAsks(); err != nil {
		return err
	}
	reply := 0
	if a.WantsReply {
		reply = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := func() error {
		var n int
		if err := s.queryRow(`SELECT COUNT(*) FROM people_asks WHERE ask_key = ?`, a.Key).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrPeopleAskKey
		}
		if err := s.queryRow(`SELECT COUNT(*) FROM people_asks WHERE code = ?`, a.Code).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrPeopleAskCode
		}
		return nil
	}
	if err := taken(); err != nil {
		return err
	}
	at := a.CreatedAt.UTC()
	_, err := s.exec(`INSERT INTO people_asks (id, code, ask_key, email, request, body, choices_json, wants_reply,
	callback_url, callback_token, state, next_at, read_to, answer_next_at, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Code, a.Key, a.Email, a.Request, a.Text, a.ChoicesJSON, reply,
		a.CallbackURL, a.CallbackToken, PeopleAskQueued, at, a.ReadTo.UTC(), at, at)
	if err != nil {
		// Another process may have taken the key or the code in between.
		if t := taken(); t != nil {
			return t
		}
	}
	return err
}

// PeopleAskByKey reads one ask by its key; sql.ErrNoRows when there is none.
func (s *Store) PeopleAskByKey(key string) (PeopleAsk, error) {
	if err := s.EnsurePeopleAsks(); err != nil {
		return PeopleAsk{}, err
	}
	return scanPeopleAsk(s.queryRow(`SELECT `+peopleAskColumns+` FROM people_asks WHERE ask_key = ?`, key))
}

// LivePeopleAsks lists, oldest first, every ask with something left to do or
// to read: not closed, closed since closedSince, or with a line, an answer or
// a closing still owed.
func (s *Store) LivePeopleAsks(closedSince time.Time) ([]PeopleAsk, error) {
	if err := s.EnsurePeopleAsks(); err != nil {
		return nil, err
	}
	rows, err := s.query(`SELECT `+peopleAskColumns+` FROM people_asks
WHERE (closed_at IS NULL AND (state = 'queued' OR (state = 'sent' AND (wants_reply = 1 OR choices_json <> '[]'))))
	OR closed_at > ? OR answer_state = 'pending' OR note <> ''
	OR (closed_at IS NOT NULL AND close_told = 0 AND message <> '')
ORDER BY created_at, id`, closedSince.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PeopleAsk
	for rows.Next() {
		a, err := scanPeopleAsk(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) peopleAskSet(query string, args ...any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// TryPeopleAsk claims the next attempt to post a queued, open ask, before it
// is made: a try that dies leaves its count behind, so the next one looks
// first whether the message is already there.
func (s *Store) TryPeopleAsk(id string, tries int, next time.Time) (bool, error) {
	return s.peopleAskSet(`UPDATE people_asks SET tries = tries + 1, next_at = ?
WHERE id = ? AND tries = ? AND state = 'queued' AND closed_at IS NULL`, next.UTC(), id, tries)
}

// PeopleAskPosted records where the message went.
func (s *Store) PeopleAskPosted(id, space, user, thread, message string) error {
	_, err := s.peopleAskSet(`UPDATE people_asks SET state = 'sent', last_error = '', chat_space = ?, person_user = ?, thread = ?, message = ?
WHERE id = ?`, space, user, thread, message, id)
	return err
}

// PeopleAskNotPosted records a failed attempt: state is queued or no_chat.
func (s *Store) PeopleAskNotPosted(id, state, reason string) error {
	_, err := s.peopleAskSet(`UPDATE people_asks SET state = ?, last_error = ? WHERE id = ? AND state = 'queued'`, state, reason, id)
	return err
}

// RequeuePeopleAsk tries a person who had no chat afresh.
func (s *Store) RequeuePeopleAsk(id string, now time.Time) error {
	_, err := s.peopleAskSet(`UPDATE people_asks SET state = 'queued', last_error = '', next_at = ?
WHERE id = ? AND state = 'no_chat' AND closed_at IS NULL`, now.UTC(), id)
	return err
}

// ReadPeopleAsk moves an ask's reading on to at, with nothing in it for the ask.
func (s *Store) ReadPeopleAsk(id string, at time.Time) error {
	_, err := s.peopleAskSet(`UPDATE people_asks SET read_to = ? WHERE id = ?`, at.UTC(), id)
	return err
}

// AnswerPeopleAsk records the person's answer, written at at, and moves the
// reading on in the same write. The first answer wins; false is one too late.
func (s *Store) AnswerPeopleAsk(id, choice, answer string, at, now time.Time) (bool, error) {
	return s.peopleAskSet(`UPDATE people_asks SET answer_state = 'pending', choice = ?, answer = ?, answer_tries = 0, answer_next_at = ?, read_to = ?
WHERE id = ? AND answer_state = '' AND closed_at IS NULL`, choice, answer, now.UTC(), at.UTC(), id)
}

// NotePeopleAsk owes the person a line about the message they wrote at at.
func (s *Store) NotePeopleAsk(id, note string, at time.Time) error {
	_, err := s.peopleAskSet(`UPDATE people_asks SET note = ?, note_seq = note_seq + 1, read_to = ? WHERE id = ?`, note, at.UTC(), id)
	return err
}

// PeopleAskNoteTold clears a line once the person has it, unless a newer one
// took its place.
func (s *Store) PeopleAskNoteTold(id string, seq int) error {
	_, err := s.peopleAskSet(`UPDATE people_asks SET note = '' WHERE id = ? AND note_seq = ?`, id, seq)
	return err
}

// RetryPeopleAnswer puts the hand-over of an answer off until next.
func (s *Store) RetryPeopleAnswer(id string, next time.Time) error {
	_, err := s.peopleAskSet(`UPDATE people_asks SET answer_tries = answer_tries + 1, answer_next_at = ? WHERE id = ? AND answer_state = 'pending'`, next.UTC(), id)
	return err
}

// SettlePeopleAnswer ends the hand-over of an answer: state is taken, or ""
// for one the asker refused, so that the person may answer again. note is the
// line the person is owed.
func (s *Store) SettlePeopleAnswer(id, state, note string) error {
	_, err := s.peopleAskSet(`UPDATE people_asks SET answer_state = ?, note = ?, note_seq = note_seq + 1 WHERE id = ? AND answer_state = 'pending'`, state, note, id)
	return err
}

// ClosePeopleAsk settles an ask once, with the line that tells the person; a
// second close changes nothing.
func (s *Store) ClosePeopleAsk(key, text string, at time.Time) (bool, error) {
	if err := s.EnsurePeopleAsks(); err != nil {
		return false, err
	}
	return s.peopleAskSet(`UPDATE people_asks SET closed_at = ?, close_text = ? WHERE ask_key = ? AND closed_at IS NULL`, at.UTC(), text, key)
}

// PeopleAskCloseTold records that the person has the closing line.
func (s *Store) PeopleAskCloseTold(id string) error {
	_, err := s.peopleAskSet(`UPDATE people_asks SET close_told = 1 WHERE id = ?`, id)
	return err
}
