package store

import (
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"
)

// An operator ask is one explicit decision put to the operator on every chat
// channel at once (internal/opsask). The first answer wins, so deciding is a
// compare-and-set on state.

// OpsAsk is one stored ask.
type OpsAsk struct {
	ID, Code, Kind, Title, Body string
	OptionsJSON                 string
	Requester, Ref              string
	CallbackURL, CallbackToken  string
	State, Decision, Reason     string
	DecidedBy, DecidedVia       string
	DeliveriesJSON              string
	CreatedAt, ExpiresAt        time.Time
	RemindedAt, DecidedAt       *time.Time
}

// Ask states.
const (
	OpsAskPending = "pending"
	OpsAskDecided = "decided"
	OpsAskExpired = "expired"
)

// ErrOpsAskCode is a short code already taken by another ask.
var ErrOpsAskCode = errors.New("ask code already in use")

// opsAskDDL is kept beside its queries and applied on first use, so the table
// arrives with the feature.
var opsAskDDL = []string{
	`CREATE TABLE IF NOT EXISTS ops_asks (
		id              TEXT PRIMARY KEY,
		code            TEXT NOT NULL,
		kind            TEXT NOT NULL DEFAULT 'generic',
		title           TEXT NOT NULL DEFAULT '',
		body            TEXT NOT NULL DEFAULT '',
		options_json    TEXT NOT NULL DEFAULT '[]',
		requester       TEXT NOT NULL DEFAULT '',
		ref             TEXT NOT NULL DEFAULT '',
		callback_url    TEXT NOT NULL DEFAULT '',
		callback_token  TEXT NOT NULL DEFAULT '',
		state           TEXT NOT NULL DEFAULT 'pending',
		decision        TEXT NOT NULL DEFAULT '',
		reason          TEXT NOT NULL DEFAULT '',
		decided_by      TEXT NOT NULL DEFAULT '',
		decided_via     TEXT NOT NULL DEFAULT '',
		deliveries_json TEXT NOT NULL DEFAULT '[]',
		created_at      DATETIME NOT NULL,
		expires_at      DATETIME NOT NULL,
		reminded_at     DATETIME,
		decided_at      DATETIME
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_ops_asks_code ON ops_asks(code)`,
	`CREATE INDEX IF NOT EXISTS idx_ops_asks_state ON ops_asks(state, created_at)`,
}

var opsAskReady sync.Map // *Store -> struct{}

// EnsureOpsAsks creates the ops_asks table if it is not there yet.
func (s *Store) EnsureOpsAsks() error {
	if _, ok := opsAskReady.Load(s); ok {
		return nil
	}
	sch := buildSchema(opsAskDDL)
	for _, stmt := range opsAskDDL {
		out := s.d.DDL(stmt, sch)
		if strings.TrimSpace(out) == "" {
			continue
		}
		if _, err := s.db.Exec(out); err != nil && !s.d.Redundant(err) {
			return err
		}
	}
	opsAskReady.Store(s, struct{}{})
	return nil
}

const opsAskColumns = `id, code, kind, title, body, options_json, requester, ref, callback_url, callback_token,
	state, decision, reason, decided_by, decided_via, deliveries_json, created_at, expires_at, reminded_at, decided_at`

func scanOpsAsk(row rowScanner) (OpsAsk, error) {
	var a OpsAsk
	var reminded, decided sql.NullTime
	if err := row.Scan(&a.ID, &a.Code, &a.Kind, &a.Title, &a.Body, &a.OptionsJSON, &a.Requester, &a.Ref,
		&a.CallbackURL, &a.CallbackToken, &a.State, &a.Decision, &a.Reason, &a.DecidedBy, &a.DecidedVia,
		&a.DeliveriesJSON, &a.CreatedAt, &a.ExpiresAt, &reminded, &decided); err != nil {
		return OpsAsk{}, err
	}
	if reminded.Valid {
		t := reminded.Time
		a.RemindedAt = &t
	}
	if decided.Valid {
		t := decided.Time
		a.DecidedAt = &t
	}
	return a, nil
}

// CreateOpsAsk stores a new pending ask. A taken code is ErrOpsAskCode, so the
// caller can draw another.
func (s *Store) CreateOpsAsk(a OpsAsk) error {
	if err := s.EnsureOpsAsks(); err != nil {
		return err
	}
	if a.OptionsJSON == "" {
		a.OptionsJSON = "[]"
	}
	if a.DeliveriesJSON == "" {
		a.DeliveriesJSON = "[]"
	}
	if a.State == "" {
		a.State = OpsAskPending
	}
	a.CreatedAt, a.ExpiresAt = a.CreatedAt.UTC(), a.ExpiresAt.UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	if err := s.queryRow(`SELECT COUNT(*) FROM ops_asks WHERE code = ?`, a.Code).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrOpsAskCode
	}
	_, err := s.exec(`INSERT INTO ops_asks (`+opsAskColumns+`)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Code, a.Kind, a.Title, a.Body, a.OptionsJSON, a.Requester, a.Ref, a.CallbackURL, a.CallbackToken,
		a.State, a.Decision, a.Reason, a.DecidedBy, a.DecidedVia, a.DeliveriesJSON, a.CreatedAt, a.ExpiresAt,
		a.RemindedAt, a.DecidedAt)
	if err != nil && opsAskCodeTaken(err) {
		return ErrOpsAskCode
	}
	return err
}

func opsAskCodeTaken(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") || strings.Contains(msg, "duplicate")
}

// GetOpsAsk reads one ask by id; sql.ErrNoRows when there is none.
func (s *Store) GetOpsAsk(id string) (OpsAsk, error) {
	if err := s.EnsureOpsAsks(); err != nil {
		return OpsAsk{}, err
	}
	return scanOpsAsk(s.queryRow(`SELECT `+opsAskColumns+` FROM ops_asks WHERE id = ?`, id))
}

// GetOpsAskByCode reads one ask by its short code, case-insensitively.
func (s *Store) GetOpsAskByCode(code string) (OpsAsk, error) {
	if err := s.EnsureOpsAsks(); err != nil {
		return OpsAsk{}, err
	}
	return scanOpsAsk(s.queryRow(`SELECT `+opsAskColumns+` FROM ops_asks WHERE code = ?`, strings.ToUpper(code)))
}

// ListOpsAsks lists asks newest first; an empty state lists every one.
func (s *Store) ListOpsAsks(state string, limit int) ([]OpsAsk, error) {
	if err := s.EnsureOpsAsks(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	var rows *sql.Rows
	var err error
	if state == "" {
		rows, err = s.query(`SELECT `+opsAskColumns+` FROM ops_asks ORDER BY created_at DESC LIMIT ?`, limit)
	} else {
		rows, err = s.query(`SELECT `+opsAskColumns+` FROM ops_asks WHERE state = ? ORDER BY created_at DESC LIMIT ?`, state, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpsAsk
	for rows.Next() {
		a, err := scanOpsAsk(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListOpsAsksAfter pages through asks in state oldest first: pass the last
// row's created_at and id to get the next page.
func (s *Store) ListOpsAsksAfter(state string, created time.Time, id string, limit int) ([]OpsAsk, error) {
	if err := s.EnsureOpsAsks(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	created = created.UTC()
	rows, err := s.query(`SELECT `+opsAskColumns+` FROM ops_asks
WHERE state = ? AND (created_at > ? OR (created_at = ? AND id > ?))
ORDER BY created_at, id LIMIT ?`, state, created, created, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpsAsk
	for rows.Next() {
		a, err := scanOpsAsk(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SetOpsAskDeliveries records where an ask was posted.
func (s *Store) SetOpsAskDeliveries(id, deliveriesJSON string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE ops_asks SET deliveries_json = ? WHERE id = ?`, deliveriesJSON, id)
	return err
}

// ResolveOpsAsk moves a pending ask to state (decided or expired) and reports
// whether this call did it: the first answer wins. An ask is decided only
// before it expires, and expired only after.
func (s *Store) ResolveOpsAsk(id, state, decision, reason, by, via string, at time.Time) (bool, error) {
	at = at.UTC()
	expiry := `expires_at > ?`
	if state == OpsAskExpired {
		expiry = `expires_at <= ?`
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`
UPDATE ops_asks SET state = ?, decision = ?, reason = ?, decided_by = ?, decided_via = ?, decided_at = ?
WHERE id = ? AND state = 'pending' AND `+expiry, state, decision, reason, by, via, at, id, at)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// MarkOpsAskReminded records the one reminder, and reports whether this call
// did it.
func (s *Store) MarkOpsAskReminded(id string, at time.Time) (bool, error) {
	at = at.UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`UPDATE ops_asks SET reminded_at = ? WHERE id = ? AND state = 'pending' AND reminded_at IS NULL`, at, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
