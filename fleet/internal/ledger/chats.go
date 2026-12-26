package ledger

import (
	"encoding/json"
	"errors"
	"time"
)

// chatsSchema: chats of groups' members with fleet agents (internal/agentchat).
// A chat's state is JSON; its messages are rows, whose ids are their order.
const chatsSchema = `
CREATE TABLE IF NOT EXISTS agent_chats (
  n INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, owner TEXT NOT NULL, state TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS agent_chat_messages (
  id INTEGER PRIMARY KEY AUTOINCREMENT, chat TEXT NOT NULL, role TEXT NOT NULL, text TEXT NOT NULL, at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS agent_chat_messages_chat ON agent_chat_messages(chat, id);
`

// ErrNoChat is a chat the ledger has never heard of.
var ErrNoChat = errors.New("no such chat")

// ChatMessage is one message of a chat.
type ChatMessage struct {
	ID   int64
	Role string
	Text string
	At   time.Time
}

// ChatRow is a chat as it is kept: N is its number, never used again.
type ChatRow struct {
	N     int64
	State json.RawMessage
}

// AddChat files a new chat.
func (db *DB) AddChat(id, owner string, state any) error {
	b, err := json.Marshal(state)
	if err == nil {
		_, err = db.sql.Exec(`INSERT INTO agent_chats(id, owner, state) VALUES(?,?,?)`, id, owner, string(b))
	}
	return err
}

// SaveChat keeps a chat's state together with the message that came with it,
// if any, whose id the state is made with.
func (db *DB) SaveChat(id string, state func(msg int64) any, add *ChatMessage) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var msg int64
	if add != nil {
		res, err := tx.Exec(`INSERT INTO agent_chat_messages(chat, role, text, at) VALUES(?,?,?,?)`, id, add.Role, add.Text, add.At.UnixMilli())
		if err != nil {
			return err
		}
		if msg, err = res.LastInsertId(); err != nil {
			return err
		}
	}
	b, err := json.Marshal(state(msg))
	if err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE agent_chats SET state=? WHERE id=?`, string(b), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNoChat
	}
	return tx.Commit()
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

// ChatMessages are a chat's messages after one, oldest first, at most limit.
func (db *DB) ChatMessages(chat string, after int64, limit int) ([]ChatMessage, error) {
	rows, err := db.sql.Query(`SELECT id, role, text, at FROM agent_chat_messages WHERE chat=? AND id>? ORDER BY id LIMIT ?`, chat, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatMessage
	for rows.Next() {
		var m ChatMessage
		var at int64
		if err := rows.Scan(&m.ID, &m.Role, &m.Text, &at); err != nil {
			return nil, err
		}
		m.At = time.UnixMilli(at).UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}
