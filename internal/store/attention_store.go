package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Attention: what is bound for the operator, what reached them, and what their
// reactions taught. The rules live in internal/policy/attention; this is only
// where they are kept.

// Statuses of an attention item.
const (
	AttentionHeld       = "held"       // waiting for quiet hours to end or a digest
	AttentionFlushed    = "flushed"    // carried by a digest
	AttentionPaging     = "paging"     // to be sent to the operator on its own, not confirmed yet
	AttentionPaged      = "paged"      // sent to the operator on its own
	AttentionLogged     = "logged"     // recorded only
	AttentionResolved   = "resolved"   // stopped mattering before it was delivered
	AttentionSuperseded = "superseded" // a newer item about the same thing replaced it
)

// AttentionItem is one thing bound for the operator.
type AttentionItem struct {
	ID       string
	Level    string
	Source   string
	Type     string
	Subjects map[string]string
	Title    string
	Body     string
	// Thread names what the item is about, so a newer item about the same
	// thing supersedes a held older one.
	Thread    string
	NeedsYou  bool
	Reason    string
	Status    string
	FlushKey  string
	CreatedAt time.Time
	DueAt     time.Time
}

func encodeSubjects(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func decodeSubjects(s string) map[string]string {
	if s == "" {
		return nil
	}
	var m map[string]string
	_ = json.Unmarshal([]byte(s), &m)
	return m
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func attentionTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// AddAttentionItem records an item. It reports false, and changes nothing,
// when an item with its id is already recorded: the same thing is never
// delivered twice.
func (s *Store) AddAttentionItem(it AttentionItem) (bool, error) {
	if strings.TrimSpace(it.ID) == "" {
		return false, fmt.Errorf("store: an attention item needs an id")
	}
	if it.Status == "" {
		it.Status = AttentionHeld
	}
	if it.CreatedAt.IsZero() {
		it.CreatedAt = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`
INSERT INTO attention_items (id, level, source, type, subjects, title, body, thread, needs_you, reason, status, flush_key, created_at, due_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?)
ON CONFLICT(id) DO NOTHING`,
		it.ID, it.Level, it.Source, it.Type, encodeSubjects(it.Subjects), it.Title, it.Body, it.Thread,
		boolInt(it.NeedsYou), it.Reason, it.Status, it.CreatedAt, attentionTime(it.DueAt))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// CloseAttentionThread marks the held items of a thread, other than except,
// with status (resolved or superseded). It returns how many it closed.
func (s *Store) CloseAttentionThread(thread, except, status string) (int, error) {
	if strings.TrimSpace(thread) == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`UPDATE attention_items SET status = ? WHERE thread = ? AND id <> ? AND status = ?`,
		status, thread, except, AttentionHeld)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// SetAttentionItemStatus moves one item to status, and to a new due time
// when one is given.
func (s *Store) SetAttentionItemStatus(id, status string, due time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if due.IsZero() {
		_, err := s.exec(`UPDATE attention_items SET status = ? WHERE id = ?`, status, id)
		return err
	}
	_, err := s.exec(`UPDATE attention_items SET status = ?, due_at = ? WHERE id = ?`, status, due, id)
	return err
}

// RewordAttentionItem changes a held item's title and body.
func (s *Store) RewordAttentionItem(id, title, body string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE attention_items SET title = ?, body = ? WHERE id = ? AND status = ?`, title, body, id, AttentionHeld)
	return err
}

// GetAttentionItem reads one item.
func (s *Store) GetAttentionItem(id string) (AttentionItem, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(attentionItemSelect+` WHERE id = ?`, id)
	if err != nil {
		return AttentionItem{}, false, err
	}
	items, err := scanAttentionItems(rows)
	if err != nil || len(items) == 0 {
		return AttentionItem{}, false, err
	}
	return items[0], true, nil
}

// DueAttentionItems lists held items due at or before now, oldest first.
func (s *Store) DueAttentionItems(now time.Time) ([]AttentionItem, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(attentionItemSelect+`
WHERE status = ? AND due_at IS NOT NULL AND due_at <= ? ORDER BY created_at ASC`, AttentionHeld, now)
	if err != nil {
		return nil, err
	}
	return scanAttentionItems(rows)
}

// HeldAttentionItems lists every held item, oldest first.
func (s *Store) HeldAttentionItems() ([]AttentionItem, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(attentionItemSelect+` WHERE status = ? ORDER BY created_at ASC`, AttentionHeld)
	if err != nil {
		return nil, err
	}
	return scanAttentionItems(rows)
}

// UnconfirmedAttentionPages lists items routed to page that were never
// confirmed sent, created before `before`: the daemon stopped between
// deciding to page and the send.
func (s *Store) UnconfirmedAttentionPages(before time.Time) ([]AttentionItem, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(attentionItemSelect+` WHERE status = ? AND created_at < ? ORDER BY created_at ASC`, AttentionPaging, before)
	if err != nil {
		return nil, err
	}
	return scanAttentionItems(rows)
}

const attentionItemSelect = `
SELECT id, level, source, type, subjects, title, body, thread, needs_you, reason, status, flush_key, created_at, due_at
FROM attention_items`

func scanAttentionItems(rows *sql.Rows) ([]AttentionItem, error) {
	defer rows.Close()
	var out []AttentionItem
	for rows.Next() {
		var (
			it       AttentionItem
			subjects string
			needs    int
			due      sql.NullTime
		)
		if err := rows.Scan(&it.ID, &it.Level, &it.Source, &it.Type, &subjects, &it.Title, &it.Body,
			&it.Thread, &needs, &it.Reason, &it.Status, &it.FlushKey, &it.CreatedAt, &due); err != nil {
			return nil, err
		}
		it.Subjects = decodeSubjects(subjects)
		it.NeedsYou = needs != 0
		if due.Valid {
			it.DueAt = due.Time
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// AttentionFlush is one digest: the message, and whether it went out.
type AttentionFlush struct {
	Key       string
	Content   string
	Sent      bool
	CreatedAt time.Time
}

// ClaimAttentionFlush records a digest under key and moves the items it
// carries out of the held set, in one transaction: once it returns true the
// digest is the only thing that will deliver them, and a restart finds it in
// PendingAttentionFlushes. It reports false when the key is already taken.
func (s *Store) ClaimAttentionFlush(f AttentionFlush, itemIDs []string) (bool, error) {
	if f.CreatedAt.IsZero() {
		f.CreatedAt = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`
INSERT INTO attention_flushes (flush_key, content, status, created_at) VALUES (?, ?, 'pending', ?)
ON CONFLICT(flush_key) DO NOTHING`, f.Key, f.Content, f.CreatedAt)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	for _, id := range itemIDs {
		if _, err := tx.Exec(`UPDATE attention_items SET status = ?, flush_key = ? WHERE id = ? AND status = ?`,
			AttentionFlushed, f.Key, id, AttentionHeld); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// ReleaseAttentionFlush undoes a claimed digest that was never sent: its
// items are held again, due when they were, and the digest is gone. It
// reports false when the digest is not pending.
func (s *Store) ReleaseAttentionFlush(key string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM attention_flushes WHERE flush_key = ? AND status = 'pending'`, key)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if _, err := tx.Exec(`UPDATE attention_items SET status = ?, flush_key = '' WHERE flush_key = ? AND status = ?`,
		AttentionHeld, key, AttentionFlushed); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// PendingAttentionFlushes lists digests claimed but not yet sent.
func (s *Store) PendingAttentionFlushes() ([]AttentionFlush, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT flush_key, content, created_at FROM attention_flushes WHERE status = 'pending' ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AttentionFlush
	for rows.Next() {
		var f AttentionFlush
		if err := rows.Scan(&f.Key, &f.Content, &f.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// FinishAttentionFlush marks a digest sent.
func (s *Store) FinishAttentionFlush(key string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE attention_flushes SET status = 'sent', sent_at = ? WHERE flush_key = ?`, at, key)
	return err
}

// AttentionPage is one message that reached the operator on its own, and
// what they did about it.
type AttentionPage struct {
	ID       string
	ItemID   string
	Source   string
	Type     string
	Subjects map[string]string
	Title    string
	Level    string
	Reason   string
	// Asks marks a page about something a person sent, which a reply would
	// answer: only its silence is evidence.
	Asks      bool
	SentAt    time.Time
	Outcome   string
	OutcomeAt time.Time
}

// RecordAttentionPage records a page.
func (s *Store) RecordAttentionPage(p AttentionPage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`
INSERT INTO attention_pages (id, item_id, source, type, subjects, title, level, reason, asks, sent_at, outcome)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')
ON CONFLICT(id) DO NOTHING`,
		p.ID, p.ItemID, p.Source, p.Type, encodeSubjects(p.Subjects), p.Title, p.Level, p.Reason, boolInt(p.Asks), p.SentAt)
	return err
}

// OpenAttentionPages lists pages sent since `since` that have no outcome yet,
// newest first.
func (s *Store) OpenAttentionPages(since time.Time) ([]AttentionPage, error) {
	return s.attentionPages(`WHERE outcome = '' AND sent_at >= ? ORDER BY sent_at DESC`, since)
}

// AttentionPagesSince lists pages sent since `since`, newest first.
func (s *Store) AttentionPagesSince(since time.Time) ([]AttentionPage, error) {
	return s.attentionPages(`WHERE sent_at >= ? ORDER BY sent_at DESC`, since)
}

// UnansweredAttentionPages lists pages sent before `before` that never got an
// outcome, oldest first.
func (s *Store) UnansweredAttentionPages(before time.Time) ([]AttentionPage, error) {
	return s.attentionPages(`WHERE outcome = '' AND sent_at < ? ORDER BY sent_at ASC`, before)
}

func (s *Store) attentionPages(where string, args ...any) ([]AttentionPage, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`
SELECT id, item_id, source, type, subjects, title, level, reason, asks, sent_at, outcome, outcome_at
FROM attention_pages `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AttentionPage
	for rows.Next() {
		var (
			p        AttentionPage
			subjects string
			asks     int
			at       sql.NullTime
		)
		if err := rows.Scan(&p.ID, &p.ItemID, &p.Source, &p.Type, &subjects, &p.Title, &p.Level,
			&p.Reason, &asks, &p.SentAt, &p.Outcome, &at); err != nil {
			return nil, err
		}
		p.Asks = asks != 0
		p.Subjects = decodeSubjects(subjects)
		if at.Valid {
			p.OutcomeAt = at.Time
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetAttentionPageOutcome records what the operator did about a page. Only
// the first outcome counts: it reports false when one is already recorded.
func (s *Store) SetAttentionPageOutcome(id, outcome string, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`UPDATE attention_pages SET outcome = ?, outcome_at = ? WHERE id = ? AND outcome = ''`, outcome, at, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReviseAttentionPageOutcome records outcome over none or `from`: the
// operator's explicit word about a page outranks what their reply was taken
// to mean.
func (s *Store) ReviseAttentionPageOutcome(id, from, outcome string, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`UPDATE attention_pages SET outcome = ?, outcome_at = ? WHERE id = ? AND (outcome = '' OR outcome = ?)`, outcome, at, id, from)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// AttentionPageCounts counts pages sent since `since`, by outcome ("" for
// none yet).
func (s *Store) AttentionPageCounts(since time.Time) (map[string]int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT outcome, COUNT(*) FROM attention_pages WHERE sent_at >= ? GROUP BY outcome`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var o string
		var n int
		if err := rows.Scan(&o, &n); err != nil {
			return nil, err
		}
		out[o] = n
	}
	return out, rows.Err()
}

// AttentionPref is one attention preference: the operator's own instruction
// (Explicit, with the Level they asked for), or one learned from their
// reactions (Score, with the Evidence behind it).
type AttentionPref struct {
	ID           string
	Explicit     bool
	Source       string
	Type         string
	SubjectKey   string
	SubjectValue string
	Contains     string
	Level        string
	Score        float64
	Evidence     int
	Note         string
	// CoversCritical marks an operator's lowering preference they said
	// covers critical items too (an outage, an alarm).
	CoversCritical bool
	CreatedAt      time.Time
	LastSeen       time.Time
	ChangedAt      time.Time
	RemovedAt      time.Time
}

// PutAttentionPref writes a preference, replacing one with its id (and
// bringing it back if it was removed).
func (s *Store) PutAttentionPref(p AttentionPref) error {
	if strings.TrimSpace(p.ID) == "" {
		return fmt.Errorf("store: an attention preference needs an id")
	}
	now := time.Now()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	if p.LastSeen.IsZero() {
		p.LastSeen = p.CreatedAt
	}
	if p.ChangedAt.IsZero() {
		p.ChangedAt = p.LastSeen
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`
INSERT INTO attention_prefs (id, explicit, source, type, subject_key, subject_value, contains, level, score, evidence, note, covers_critical, created_at, last_seen, changed_at, removed_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
ON CONFLICT(id) DO UPDATE SET
  explicit = excluded.explicit, source = excluded.source, type = excluded.type,
  subject_key = excluded.subject_key, subject_value = excluded.subject_value,
  contains = excluded.contains, level = excluded.level, score = excluded.score,
  evidence = excluded.evidence, note = excluded.note, covers_critical = excluded.covers_critical, last_seen = excluded.last_seen,
  changed_at = excluded.changed_at, removed_at = NULL`,
		p.ID, boolInt(p.Explicit), p.Source, p.Type, p.SubjectKey, p.SubjectValue, p.Contains, p.Level,
		p.Score, p.Evidence, p.Note, boolInt(p.CoversCritical), p.CreatedAt, p.LastSeen, p.ChangedAt)
	return err
}

// RemoveAttentionPref retires a preference. It stays on record, so a week's
// summary can count it, but no longer applies. It reports false when there
// was no such live preference.
func (s *Store) RemoveAttentionPref(id string, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`UPDATE attention_prefs SET removed_at = ?, changed_at = ? WHERE id = ? AND removed_at IS NULL`, at, at, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// AttentionPrefs lists the live preferences.
func (s *Store) AttentionPrefs() ([]AttentionPref, error) {
	return s.attentionPrefs(`WHERE removed_at IS NULL ORDER BY explicit DESC, changed_at DESC`)
}

// AttentionPrefsChangedSince lists every preference, live or removed, changed
// since `since`.
func (s *Store) AttentionPrefsChangedSince(since time.Time) ([]AttentionPref, error) {
	return s.attentionPrefs(`WHERE changed_at >= ? ORDER BY changed_at ASC`, since)
}

// GetAttentionPref reads one preference, removed or not.
func (s *Store) GetAttentionPref(id string) (AttentionPref, bool, error) {
	out, err := s.attentionPrefs(`WHERE id = ?`, id)
	if err != nil || len(out) == 0 {
		return AttentionPref{}, false, err
	}
	return out[0], true, nil
}

func (s *Store) attentionPrefs(where string, args ...any) ([]AttentionPref, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`
SELECT id, explicit, source, type, subject_key, subject_value, contains, level, score, evidence, note, covers_critical, created_at, last_seen, changed_at, removed_at
FROM attention_prefs `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AttentionPref
	for rows.Next() {
		var (
			p        AttentionPref
			explicit int
			covers   int
			removed  sql.NullTime
		)
		if err := rows.Scan(&p.ID, &explicit, &p.Source, &p.Type, &p.SubjectKey, &p.SubjectValue, &p.Contains,
			&p.Level, &p.Score, &p.Evidence, &p.Note, &covers, &p.CreatedAt, &p.LastSeen, &p.ChangedAt, &removed); err != nil {
			return nil, err
		}
		p.Explicit = explicit != 0
		p.CoversCritical = covers != 0
		if removed.Valid {
			p.RemovedAt = removed.Time
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// AttentionHealth is a component that is down.
type AttentionHealth struct {
	Component string
	DownSince time.Time
	Text      string
	// Paged is whether the operator was told it is down; ItemID is the item
	// that tells them.
	Paged  bool
	ItemID string
}

// PutAttentionHealth records a component as down.
func (s *Store) PutAttentionHealth(h AttentionHealth) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`
INSERT INTO attention_health (component, down_since, text, paged, item_id) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(component) DO UPDATE SET down_since = excluded.down_since, text = excluded.text,
  paged = excluded.paged, item_id = excluded.item_id`,
		h.Component, h.DownSince, h.Text, boolInt(h.Paged), h.ItemID)
	return err
}

// DeleteAttentionHealth records a component as up.
func (s *Store) DeleteAttentionHealth(component string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`DELETE FROM attention_health WHERE component = ?`, component)
	return err
}

// AttentionHealthDown lists the components that are down.
func (s *Store) AttentionHealthDown() ([]AttentionHealth, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT component, down_since, text, paged, item_id FROM attention_health ORDER BY down_since ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AttentionHealth
	for rows.Next() {
		var h AttentionHealth
		var paged int
		if err := rows.Scan(&h.Component, &h.DownSince, &h.Text, &paged, &h.ItemID); err != nil {
			return nil, err
		}
		h.Paged = paged != 0
		out = append(out, h)
	}
	return out, rows.Err()
}

// AttentionCondition is a standing condition that paged: when, by which
// item, and how many times it has come back since.
type AttentionCondition struct {
	Condition string
	ItemID    string
	PagedAt   time.Time
	Repeats   int
}

// ClaimAttentionCondition decides, atomically, whether an item about a
// condition pages: it does when the condition has not paged within the
// cooldown, and the claim is recorded before the send. Otherwise it counts
// one more repeat, and returns the condition as it stands.
func (s *Store) ClaimAttentionCondition(condition, itemID string, now time.Time, cooldown time.Duration) (bool, AttentionCondition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := AttentionCondition{Condition: condition}
	err := s.queryRow(`SELECT item_id, paged_at, repeats FROM attention_conditions WHERE condition_key = ?`, condition).
		Scan(&c.ItemID, &c.PagedAt, &c.Repeats)
	switch {
	case err == sql.ErrNoRows || (err == nil && !now.Before(c.PagedAt.Add(cooldown))):
		c = AttentionCondition{Condition: condition, ItemID: itemID, PagedAt: now}
		_, err = s.exec(`
INSERT INTO attention_conditions (condition_key, item_id, paged_at, repeats) VALUES (?, ?, ?, 0)
ON CONFLICT(condition_key) DO UPDATE SET item_id = excluded.item_id, paged_at = excluded.paged_at, repeats = 0`,
			condition, itemID, now)
		return err == nil, c, err
	case err != nil:
		return false, c, err
	}
	c.Repeats++
	_, err = s.exec(`UPDATE attention_conditions SET repeats = ? WHERE condition_key = ?`, c.Repeats, condition)
	return false, c, err
}

// ReleaseAttentionCondition gives back a claim whose page could not be sent.
func (s *Store) ReleaseAttentionCondition(condition, itemID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`DELETE FROM attention_conditions WHERE condition_key = ? AND item_id = ?`, condition, itemID)
	return err
}

// ClearAttentionCondition ends a condition: the next item about it pages.
func (s *Store) ClearAttentionCondition(condition string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`DELETE FROM attention_conditions WHERE condition_key = ?`, condition)
	return err
}
