package store

import "time"

// JevSpend is what one use of the decision model came to on one day.
type JevSpend struct {
	Day    string `json:"day"`
	Use    string `json:"use"`
	Calls  int64  `json:"calls"`
	Failed int64  `json:"failed"`
	Tokens int64  `json:"tokens"`
}

// JevSpend is the spend of every use from a day on, newest day first.
func (t *WorkTx) JevSpend(from string) ([]JevSpend, error) {
	rows, err := t.q.Query(`SELECT day, used, calls, failed, tokens FROM jev_spend WHERE day >= ? ORDER BY day DESC, used`, from)
	return workRows(rows, err, func(s *JevSpend) []any { return []any{&s.Day, &s.Use, &s.Calls, &s.Failed, &s.Tokens} })
}

// AddJevSpend adds to a day's row; the numbers may be negative.
func (t *WorkTx) AddJevSpend(s JevSpend) error {
	_, err := t.q.Exec(`INSERT INTO jev_spend (day, used, calls, failed, tokens) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(day, used) DO UPDATE SET calls = jev_spend.calls + excluded.calls,
	failed = jev_spend.failed + excluded.failed, tokens = jev_spend.tokens + excluded.tokens`, s.Day, s.Use, s.Calls, s.Failed, s.Tokens)
	return err
}

// The short-term memory, inside a transaction. A transaction that has read
// fails at once when another process is writing; KVSet waits for it, and holds
// up every other write of this process meanwhile. So read first.

// KVGet is Store.KVGet.
func (t *WorkTx) KVGet(group, key string) (string, bool, error) {
	return workOne(t.q.QueryRow(`SELECT value FROM kv_memory
WHERE grp = ? AND key = ? AND (expires_at IS NULL OR expires_at > datetime('now'))`, group, key), func(v *string) []any { return []any{v} })
}

// KVSet is Store.KVSet.
func (t *WorkTx) KVSet(group, key, value string, ttl time.Duration) error {
	var expires any
	if ttl > 0 {
		expires = kvExpiry(ttl)
	}
	_, err := t.q.Exec(kvUpsert, group, key, value, expires)
	return err
}

// KVDelete is Store.KVDelete.
func (t *WorkTx) KVDelete(group, key string) error {
	_, err := t.q.Exec(`DELETE FROM kv_memory WHERE grp = ? AND key = ?`, group, key)
	return err
}
