package ledger

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// claudeTokensSchema: people's own Claude tokens, sealed (internal/vault), one per person, and each use of one. They are
// not among the secrets, so no grant and no read of a secret reaches them. Never a value here, nor a hash of one.
const claudeTokensSchema = `
CREATE TABLE IF NOT EXISTS claude_tokens (
  login TEXT PRIMARY KEY, sealed BLOB NOT NULL, account TEXT NOT NULL, org TEXT NOT NULL, pool_told INTEGER NOT NULL,
  saved INTEGER NOT NULL, good INTEGER NOT NULL, expires INTEGER NOT NULL, checked INTEGER NOT NULL, refused INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS claude_token_uses (
  id INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER NOT NULL, login TEXT NOT NULL, task TEXT NOT NULL, via TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS claude_token_uses_login ON claude_token_uses(login, id);
CREATE TABLE IF NOT EXISTS claude_logins (
  agent TEXT PRIMARY KEY, login TEXT NOT NULL UNIQUE, by_login TEXT NOT NULL, at INTEGER NOT NULL);
`

// ErrNoClaudeToken is a person without a token.
var ErrNoClaudeToken = errors.New("there is no token under that name")

// ClaudeToken is a person's token without its value. Saved tells one token of a person from their next.
type ClaudeToken struct {
	Login, Account, Org string
	PoolTold            bool
	Saved, Good         time.Time
	Expires, Checked    time.Time
	Refused             time.Time // zero while Anthropic takes it
}

// ClaudeTokenUse is one opening of a token: by whom it is owned, for which task or chat, and what for.
type ClaudeTokenUse struct {
	At               time.Time
	Login, Task, Via string
}

func loginKey(login string) string { return strings.ToLower(strings.TrimSpace(login)) }

func nanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func fromNanos(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

// PutClaudeToken stores a person's token in place of the one before.
func (db *DB) PutClaudeToken(t ClaudeToken, sealed []byte) error {
	_, err := db.sql.Exec(`INSERT OR REPLACE INTO claude_tokens(login, sealed, account, org, pool_told, saved, good, expires, checked, refused)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, loginKey(t.Login), sealed, t.Account, t.Org, t.PoolTold,
		nanos(t.Saved), nanos(t.Good), nanos(t.Expires), nanos(t.Checked), nanos(t.Refused))
	return err
}

const claudeTokenCols = `login, account, org, pool_told, saved, good, expires, checked, refused`

func scanClaudeToken(scan func(...any) error, more ...any) (ClaudeToken, error) {
	var t ClaudeToken
	var saved, good, expires, checked, refused int64
	err := scan(append([]any{&t.Login, &t.Account, &t.Org, &t.PoolTold, &saved, &good, &expires, &checked, &refused}, more...)...)
	t.Saved, t.Good, t.Expires, t.Checked, t.Refused = fromNanos(saved), fromNanos(good), fromNanos(expires), fromNanos(checked), fromNanos(refused)
	return t, err
}

// ClaudeToken is a person's token, with its sealed value.
func (db *DB) ClaudeToken(login string) (ClaudeToken, []byte, error) {
	var sealed []byte
	t, err := scanClaudeToken(db.sql.QueryRow(`SELECT `+claudeTokenCols+`, sealed FROM claude_tokens WHERE login=?`, loginKey(login)).Scan, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNoClaudeToken
	}
	return t, sealed, err
}

// ClaudeTokens is everybody's, by login.
func (db *DB) ClaudeTokens() ([]ClaudeToken, error) {
	rows, err := db.sql.Query(`SELECT ` + claudeTokenCols + ` FROM claude_tokens ORDER BY login`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ClaudeToken
	for rows.Next() {
		t, err := scanClaudeToken(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SealedClaudeTokens is every sealed value, by login.
func (db *DB) SealedClaudeTokens() (map[string][]byte, error) {
	rows, err := db.sql.Query(`SELECT login, sealed FROM claude_tokens`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]byte{}
	for rows.Next() {
		var login string
		var sealed []byte
		if err := rows.Scan(&login, &sealed); err != nil {
			return nil, err
		}
		out[login] = sealed
	}
	return out, rows.Err()
}

// ClaudeTokenChecked files what a check of a token found, unless the person has another token by now.
func (db *DB) ClaudeTokenChecked(t ClaudeToken) error {
	_, err := db.sql.Exec(`UPDATE claude_tokens SET org=?, good=?, checked=?, refused=? WHERE login=? AND saved=?`,
		t.Org, nanos(t.Good), nanos(t.Checked), nanos(t.Refused), loginKey(t.Login), nanos(t.Saved))
	return err
}

// RemoveClaudeToken drops a person's token; the record of its uses stays.
func (db *DB) RemoveClaudeToken(login string) error {
	res, err := db.sql.Exec(`DELETE FROM claude_tokens WHERE login=?`, loginKey(login))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return ErrNoClaudeToken
}

// AddClaudeTokenUse files a use, before the token is opened.
func (db *DB) AddClaudeTokenUse(u ClaudeTokenUse) error {
	_, err := db.sql.Exec(`INSERT INTO claude_token_uses(at, login, task, via) VALUES(?,?,?,?)`, nanos(u.At), loginKey(u.Login), u.Task, u.Via)
	return err
}

// ClaudeTokenUses are a person's token's last uses, the newest first.
func (db *DB) ClaudeTokenUses(login string, limit int) ([]ClaudeTokenUse, error) {
	rows, err := db.sql.Query(`SELECT at, login, task, via FROM claude_token_uses WHERE login=? ORDER BY id DESC LIMIT ?`, loginKey(login), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ClaudeTokenUse
	for rows.Next() {
		var u ClaudeTokenUse
		var at int64
		if err := rows.Scan(&at, &u.Login, &u.Task, &u.Via); err != nil {
			return nil, err
		}
		u.At = fromNanos(at)
		out = append(out, u)
	}
	return out, rows.Err()
}

// ClaudeLogin is an agent that logs in with a person's own token: one agent for a token, and one token for an agent.
type ClaudeLogin struct {
	Agent, Login, By string
	At               time.Time
}

// PutClaudeLogin files that an agent has a person's token; the same again changes nothing.
func (db *DB) PutClaudeLogin(l ClaudeLogin) error {
	_, err := db.sql.Exec(`INSERT INTO claude_logins(agent, login, by_login, at) VALUES(?,?,?,?)
		ON CONFLICT(agent) DO UPDATE SET by_login=excluded.by_login, at=excluded.at WHERE login=excluded.login`,
		l.Agent, loginKey(l.Login), l.By, nanos(l.At))
	return err
}

// RemoveClaudeLogin forgets which agent has a person's token.
func (db *DB) RemoveClaudeLogin(login string) error {
	_, err := db.sql.Exec(`DELETE FROM claude_logins WHERE login=?`, loginKey(login))
	return err
}

// ClaudeLogins is every agent with a person's token.
func (db *DB) ClaudeLogins() ([]ClaudeLogin, error) {
	rows, err := db.sql.Query(`SELECT agent, login, by_login, at FROM claude_logins ORDER BY agent`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ClaudeLogin
	for rows.Next() {
		var l ClaudeLogin
		var at int64
		if err := rows.Scan(&l.Agent, &l.Login, &l.By, &at); err != nil {
			return nil, err
		}
		l.At = fromNanos(at)
		out = append(out, l)
	}
	return out, rows.Err()
}
