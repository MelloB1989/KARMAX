package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// chatsSchema: chats of groups' members with fleet agents (internal/agentchat).
// A chat's state is JSON; its messages are rows, whose ids are their order.
const chatsSchema = `
CREATE TABLE IF NOT EXISTS agent_chats (
  n INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, owner TEXT NOT NULL, state TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS agent_chat_messages (
  id INTEGER PRIMARY KEY AUTOINCREMENT, chat TEXT NOT NULL, role TEXT NOT NULL, text TEXT NOT NULL, at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS agent_chat_asks (
  login TEXT NOT NULL, scope TEXT NOT NULL, id TEXT NOT NULL, sum TEXT NOT NULL, chat TEXT NOT NULL, message INTEGER NOT NULL,
  PRIMARY KEY (login, scope, id));
CREATE TABLE IF NOT EXISTS agent_chat_calls (
  chat TEXT NOT NULL, id TEXT NOT NULL, message INTEGER NOT NULL, call TEXT NOT NULL,
  PRIMARY KEY (chat, id));
CREATE TABLE IF NOT EXISTS agent_chat_reads (
  chat TEXT NOT NULL, login TEXT NOT NULL, upto INTEGER NOT NULL,
  PRIMARY KEY (chat, login));
CREATE INDEX IF NOT EXISTS agent_chat_messages_chat ON agent_chat_messages(chat, id);
`

// ErrNoChat is a chat the ledger has never heard of.
var ErrNoChat = errors.New("no such chat")

// readUpto never goes back.
const readUpto = `INSERT INTO agent_chat_reads(chat, login, upto) VALUES(?,lower(?),?)
  ON CONFLICT(chat, login) DO UPDATE SET upto=max(upto, excluded.upto)`

// ChatRead notes that a login has read a chat up to a message.
func (db *DB) ChatRead(chat, login string, upto int64) error {
	_, err := db.sql.Exec(readUpto, chat, login, upto)
	return err
}

// ChatUnread is how many answers each chat has after what a login has read of
// it: of those chats alone where that is known.
func (db *DB) ChatUnread(login string) (map[string]int, error) {
	rows, err := db.sql.Query(`SELECT r.chat, COUNT(m.id) FROM agent_chat_reads r
  LEFT JOIN agent_chat_messages m ON m.chat=r.chat AND m.id>r.upto AND m.role='assistant'
  WHERE r.login=lower(?) GROUP BY r.chat`, login)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var chat string
		var n int
		if err := rows.Scan(&chat, &n); err != nil {
			return nil, err
		}
		out[chat] = n
	}
	return out, rows.Err()
}

// ErrNoCall is a call of a tool that is not kept.
var ErrNoCall = errors.New("no such call, or it is not kept any more")

// ChatMessage is one message of a chat.
type ChatMessage struct {
	ID   int64
	Role string
	Text string
	At   time.Time
	// Files are those that came with it.
	Files []fleetapi.ChatFile
	By    *who.Person // who wrote it: nil for an agent's, and for one filed before that was kept
	More  ChatMore
}

// ChatMore is what only some messages have. It is kept as JSON.
type ChatMore struct {
	Stopped *ChatStopped `json:"stopped,omitempty"`
	// Calls are filed with what went in and out, and read without.
	Calls []fleetapi.ToolCallWhole `json:"-"`
	Did   []fleetapi.ToolCall      `json:"calls,omitempty"`
	// Asks is the question that the message has, Said its words without it.
	Asks *fleetapi.ChatQuestion `json:"asks,omitempty"`
	Said string                 `json:"said,omitempty"`
	Over *ChatOver              `json:"over,omitempty"` // of Asks
	// Answers is the question that this message answers. Ends has it filed with the one that asks.
	Answers string    `json:"answers,omitempty"`
	Ends    *ChatOver `json:"-"`
}

// ChatOver is what became of a question that a message asks.
type ChatOver struct {
	ID       string      `json:"id"`
	Message  int64       `json:"message"` // that asks it
	Answered bool        `json:"answered,omitempty"`
	By       *who.Person `json:"by,omitempty"`
	Answer   string      `json:"answer,omitempty"`
}

// ChatStopped is who stopped an answer, and when.
type ChatStopped struct {
	By who.Person `json:"by"`
	At time.Time  `json:"at"`
}

// row is m as its column has it, nil for nothing.
func (m ChatMore) row() (any, error) {
	for _, c := range m.Calls {
		m.Did = append(m.Did, c.ToolCall)
	}
	b, err := json.Marshal(m)
	if err != nil || string(b) == "{}" {
		return nil, err
	}
	return string(b), nil
}

func (m *ChatMore) read(s sql.NullString) error {
	if s.String == "" {
		return nil
	}
	return json.Unmarshal([]byte(s.String), m)
}

// ChatRow is a chat as it is kept: N is its number, never used again.
type ChatRow struct {
	N     int64
	State json.RawMessage
}

// ChatAsk is a client's own id of a request, which is done once for a login:
// one that makes a chat among all of these, one that writes within its chat.
type ChatAsk struct {
	Login, ID string
	Scope     string // the chat it writes to, "" to make one
	Sum       string // of what was asked
	Chat      string // what came of it: the chat
	Message   int64  // and the message in it, 0 for none
}

// ChatAsked is a request of that id as it was filed, nil for none.
func (db *DB) ChatAsked(login, scope, id string) (*ChatAsk, error) {
	a := ChatAsk{Login: login, Scope: scope, ID: id}
	err := db.sql.QueryRow(`SELECT sum, chat, message FROM agent_chat_asks WHERE login=lower(?) AND scope=? AND id=?`, login, scope, id).Scan(&a.Sum, &a.Chat, &a.Message)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &a, err
}

// NoteAsk files what came of a request that has no chat of this ledger's.
func (db *DB) NoteAsk(a ChatAsk) error {
	_, err := db.sql.Exec(`INSERT OR IGNORE INTO agent_chat_asks(login, scope, id, sum, chat, message) VALUES(lower(?),?,?,?,?,?)`, a.Login, a.Scope, a.ID, a.Sum, a.Chat, a.Message)
	return err
}

// AddChat files a new chat, with its first message and its request's id if
// there are any, and answers its number.
func (db *DB) AddChat(id, owner string, state func(msg int64) any, add *ChatMessage, ask *ChatAsk) (n int64, err error) {
	return db.fileChat(id, &owner, state, add, ask)
}

// SaveChat keeps a chat's state together with the message that came with it,
// if any, whose id the state is made with.
func (db *DB) SaveChat(id string, state func(msg int64) any, add *ChatMessage, ask *ChatAsk) error {
	_, err := db.fileChat(id, nil, state, add, ask)
	return err
}

func (db *DB) fileChat(id string, owner *string, state func(msg int64) any, add *ChatMessage, ask *ChatAsk) (n int64, err error) {
	tx, err := db.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var msg int64
	if add != nil {
		var files any
		if len(add.Files) > 0 {
			b, err := json.Marshal(add.Files)
			if err != nil {
				return 0, err
			}
			files = string(b)
		}
		more, err := add.More.row()
		if err != nil {
			return 0, err
		}
		var by []byte
		if add.By != nil {
			if by, err = json.Marshal(add.By); err != nil {
				return 0, err
			}
		}
		res, err := tx.Exec(`INSERT INTO agent_chat_messages(chat, role, text, at, files, writer, more) VALUES(?,?,?,?,?,?,?)`, id, add.Role, add.Text, add.At.UnixMilli(), files, string(by), more)
		if err != nil {
			return 0, err
		}
		if msg, err = res.LastInsertId(); err != nil {
			return 0, err
		}
		if err := fileCalls(tx, id, msg, add.More.Calls); err != nil {
			return 0, err
		}
		if o := add.More.Ends; o != nil {
			b, err := json.Marshal(o)
			if err != nil {
				return 0, err
			}
			if _, err := tx.Exec(`UPDATE agent_chat_messages SET more=json_set(more, '$.over', json(?)) WHERE chat=? AND id=? AND more<>''`, string(b), id, o.Message); err != nil {
				return 0, err
			}
		}
		if add.Role == fleetapi.TurnUser && add.By != nil && add.By.Login != "" { // who writes has read what is there
			if _, err := tx.Exec(readUpto, id, add.By.Login, msg); err != nil {
				return 0, err
			}
		}
	}
	b, err := json.Marshal(state(msg))
	if err != nil {
		return 0, err
	}
	if owner != nil {
		res, err := tx.Exec(`INSERT INTO agent_chats(id, owner, state) VALUES(?,?,?)`, id, *owner, string(b))
		if err != nil {
			return 0, err
		}
		if n, err = res.LastInsertId(); err != nil {
			return 0, err
		}
	} else {
		res, err := tx.Exec(`UPDATE agent_chats SET state=? WHERE id=?`, string(b), id)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return 0, ErrNoChat
		}
	}
	if ask != nil {
		if _, err := tx.Exec(`INSERT INTO agent_chat_asks(login, scope, id, sum, chat, message) VALUES(lower(?),?,?,?,?,?)`, ask.Login, ask.Scope, ask.ID, ask.Sum, id, msg); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}

// Chats are all chats, oldest first.
func (db *DB) Chats() ([]ChatRow, error) {
	rows, err := db.sql.Query(`SELECT n, state FROM agent_chats ORDER BY n`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRow
	for rows.Next() {
		var r ChatRow
		var s string
		if err := rows.Scan(&r.N, &s); err != nil {
			return nil, err
		}
		r.State = json.RawMessage(s)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ClearChat keeps a chat's state and removes its messages.
func (db *DB) ClearChat(id string, state any) error {
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE agent_chats SET state=? WHERE id=?`, string(b), id); err != nil {
		return err
	}
	for _, t := range []string{"agent_chat_messages", "agent_chat_calls", "agent_chat_reads"} {
		if _, err := tx.Exec(`DELETE FROM `+t+` WHERE chat=?`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DropChat removes a chat that ClearChat cleared.
func (db *DB) DropChat(id string) error {
	_, err := db.sql.Exec(`DELETE FROM agent_chats WHERE id=?`, id)
	return err
}

// callsBytes is how much of one answer's calls is kept: what is beyond has its line in the message, and no more.
const callsBytes = 1 << 20

func fileCalls(tx *sql.Tx, chat string, message int64, calls []fleetapi.ToolCallWhole) error {
	size := 0
	for _, c := range calls {
		b, err := json.Marshal(c)
		if err != nil {
			return err
		}
		if size += len(b); size > callsBytes {
			return nil
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO agent_chat_calls(chat, id, message, call) VALUES(?,?,?,?)`, chat, c.ID, message, string(b)); err != nil {
			return err
		}
	}
	return nil
}

// ChatCall is one call of a tool in a chat, nil when it is not kept.
func (db *DB) ChatCall(chat, id string) (*fleetapi.ToolCallWhole, error) {
	var s string
	if err := db.sql.QueryRow(`SELECT call FROM agent_chat_calls WHERE chat=? AND id=?`, chat, id).Scan(&s); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	c := &fleetapi.ToolCallWhole{}
	return c, json.Unmarshal([]byte(s), c)
}

// ChatMessages are a chat's messages after one, oldest first, at most limit.
func (db *DB) ChatMessages(chat string, after int64, limit int) ([]ChatMessage, error) {
	return chatRows(db.sql.Query(`SELECT id, role, text, at, files, writer, more FROM agent_chat_messages WHERE chat=? AND id>? ORDER BY id LIMIT ?`, chat, after, limit))
}

// ChatMessagesUpTo are a chat's last messages up to one, that one too, oldest first, at most limit; upto 0 is its end.
func (db *DB) ChatMessagesUpTo(chat string, upto int64, limit int) ([]ChatMessage, error) {
	if upto <= 0 {
		upto = math.MaxInt64
	}
	ms, err := chatRows(db.sql.Query(`SELECT id, role, text, at, files, writer, more FROM agent_chat_messages WHERE chat=? AND id<=? ORDER BY id DESC LIMIT ?`, chat, upto, limit))
	slices.Reverse(ms)
	return ms, err
}

// HasChatMessage says whether a message is one of a chat's.
func (db *DB) HasChatMessage(chat string, id int64) (there bool, err error) {
	err = db.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM agent_chat_messages WHERE chat=? AND id=?)`, chat, id).Scan(&there)
	return there, err
}

func chatRows(rows *sql.Rows, err error) ([]ChatMessage, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatMessage
	for rows.Next() {
		var m ChatMessage
		var at int64
		var files, by, more sql.NullString
		if err := rows.Scan(&m.ID, &m.Role, &m.Text, &at, &files, &by, &more); err != nil {
			return nil, err
		}
		if err := errors.Join(m.readFiles(files), m.More.read(more)); err != nil {
			return nil, err
		}
		m.At, m.By = time.UnixMilli(at).UTC(), writer(by)
		out = append(out, m)
	}
	return out, rows.Err()
}

// ChatAnswers is how many answers a chat has up to message upto, that one too.
func (db *DB) ChatAnswers(chat string, upto int64) (n int, err error) {
	err = db.sql.QueryRow(`SELECT COUNT(*) FROM agent_chat_messages WHERE chat=? AND id<=? AND role='assistant'`, chat, upto).Scan(&n)
	return n, err
}

// writer is who a message's row names, nil for nobody.
func writer(s sql.NullString) *who.Person {
	p := &who.Person{}
	if s.String == "" || json.Unmarshal([]byte(s.String), p) != nil {
		return nil
	}
	return p
}

// LastChatMessage is a chat's last message, the zero one when it has none.
func (db *DB) LastChatMessage(chat string) (m ChatMessage, err error) {
	var at int64
	var files, by, more sql.NullString
	err = db.sql.QueryRow(`SELECT id, role, text, at, files, writer, more FROM agent_chat_messages WHERE chat=? ORDER BY id DESC LIMIT 1`, chat).Scan(&m.ID, &m.Role, &m.Text, &at, &files, &by, &more)
	if errors.Is(err, sql.ErrNoRows) {
		return ChatMessage{}, nil
	}
	m.At, m.By = time.UnixMilli(at).UTC(), writer(by)
	return m, errors.Join(err, m.readFiles(files), m.More.read(more))
}

func (m *ChatMessage) readFiles(s sql.NullString) error {
	if s.String == "" {
		return nil
	}
	return json.Unmarshal([]byte(s.String), &m.Files)
}
