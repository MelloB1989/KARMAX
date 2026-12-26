package store

import "encoding/json"
import "database/sql"

// Rows for internal/memory's writes, which owns the rules.

// Outbox statuses. Pending and posted rows are unsaved: the store has not been
// seen to hold them.
const (
	OutboxPending     = "pending"
	OutboxPosted      = "posted"
	OutboxSaved       = "saved"
	OutboxSettled     = "settled" // a later change made it moot
	OutboxQuarantined = "quarantined"
	OutboxEnded       = "ended" // it was over before it was sent
)

// MemoryOutboxRow is one change to one fact, on its way to GitLoom.
type MemoryOutboxRow struct {
	ID, Namespace, AgentID, Path, Kind string
	Seq                                int64
	Priority                           int
	Entry, Old, Status                 string
	Attempts                           int
	Alone                              int
	NextAt, Failing, CreatedAt, DoneAt int64
	Reason                             string
}

// MemorySourceRow is where one fact of one document came from.
type MemorySourceRow struct {
	ID, Namespace, Doc, Fact, Audience, Boundary, Source string
	At                                                   int64
}

// MemoryHistoryRow is what a fact said before it was replaced.
type MemoryHistoryRow struct {
	ID, Doc, Old, New, Why, Source string
	At                             int64
}

const outboxCols = `id, namespace, agent_id, path, kind, seq, priority, entry, was, status, attempts, alone, next_at, failing, created_at, done_at, reason`

func (s *Store) outboxRows(q string, args ...any) ([]MemoryOutboxRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(q, args...)
	return workRows(rows, err, func(r *MemoryOutboxRow) []any {
		return []any{&r.ID, &r.Namespace, &r.AgentID, &r.Path, &r.Kind, &r.Seq, &r.Priority, &r.Entry, &r.Old, &r.Status,
			&r.Attempts, &r.Alone, &r.NextAt, &r.Failing, &r.CreatedAt, &r.DoneAt, &r.Reason}
	})
}

// inTx runs fn in one transaction under the write lock.
func (s *Store) inTx(fn func(q workQuerier) error) error {
	return s.WorkTx(func(t *WorkTx) error { return fn(t.q) })
}

// AddMemoryOutbox queues a change, settles the unsaved rows it makes moot and
// records where the fact came from, what it replaced and what it makes of the
// other notes, all or nothing.
func (s *Store) AddMemoryOutbox(r MemoryOutboxRow, settle []string, src []MemorySourceRow, was *MemoryHistoryRow, with *NoteChange) error {
	return s.inTx(func(q workQuerier) error {
		if err := saveNoteChange(q, with); err != nil {
			return err
		}
		if err := settleOutbox(q, settle, r.CreatedAt); err != nil {
			return err
		}
		if err := addOutbox(q, r); err != nil {
			return err
		}
		if err := addMemorySources(q, src); err != nil {
			return err
		}
		return addMemoryHistory(q, was)
	})
}

// MoveMemoryOutbox gives an unsaved row another document, with where its fact
// came from there, and queues what it leaves to do in the old one.
func (s *Store) MoveMemoryOutbox(r MemoryOutboxRow, rest []MemoryOutboxRow, src []MemorySourceRow) error {
	return s.inTx(func(q workQuerier) error {
		if _, err := q.Exec(`UPDATE memory_outbox SET path = ?, kind = ?, entry = ?, was = ?, status = ?, attempts = ?, alone = ?, next_at = ?
			WHERE id = ? AND status IN (?, ?)`, r.Path, r.Kind, r.Entry, r.Old, r.Status, r.Attempts, r.Alone, r.NextAt,
			r.ID, OutboxPending, OutboxPosted); err != nil {
			return err
		}
		for _, n := range rest {
			if err := addOutbox(q, n); err != nil {
				return err
			}
		}
		return addMemorySources(q, src)
	})
}

// SettleMemoryOutbox marks unsaved rows as made moot by a later change.
func (s *Store) SettleMemoryOutbox(ids []string, now int64) error {
	if len(ids) == 0 {
		return nil
	}
	return s.inTx(func(q workQuerier) error { return settleOutbox(q, ids, now) })
}

func addOutbox(q workQuerier, r MemoryOutboxRow) error {
	_, err := q.Exec(`INSERT INTO memory_outbox (`+outboxCols+`) VALUES (`+marks(17)+`)`,
		r.ID, r.Namespace, r.AgentID, r.Path, r.Kind, r.Seq, r.Priority, r.Entry, r.Old, r.Status,
		r.Attempts, r.Alone, r.NextAt, r.Failing, r.CreatedAt, r.DoneAt, r.Reason)
	return err
}

// DoneEntry is the entry of a row that is done: where it came from, and none
// of its words. Of a write to a person's page it keeps which tags it gave, as
// hashes, by which the undo of a move leaves them there; and of a move's own,
// which facts it was about.
func DoneEntry(entry string) string {
	var e struct {
		Source    json.RawMessage `json:"source,omitempty"`
		TagHashes []string        `json:"tag_hashes,omitempty"`
		Moved     bool            `json:"moved,omitempty"`
		MoveOf    json.RawMessage `json:"move_of,omitempty"`
	}
	_ = json.Unmarshal([]byte(entry), &e)
	out, err := json.Marshal(e)
	if err != nil {
		return "{}"
	}
	return string(out)
}

// MemoryOutboxSince are the rows for one document queued since a time, in any
// status, oldest first.
func (s *Store) MemoryOutboxSince(namespace, path string, since int64) ([]MemoryOutboxRow, error) {
	return s.outboxRows(`SELECT `+outboxCols+` FROM memory_outbox WHERE namespace = ? AND path = ? AND created_at >= ? ORDER BY seq`, namespace, path, since)
}

// settleOutbox marks rows as made moot, and empties them.
func settleOutbox(q workQuerier, ids []string, now int64) error {
	for _, id := range ids {
		entries, err := column(q, `SELECT entry FROM memory_outbox WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			continue
		}
		if _, err := q.Exec(`UPDATE memory_outbox SET status = ?, done_at = ?, entry = ?, was = '[]' WHERE id = ? AND status IN (?, ?, ?)`,
			OutboxSettled, now, DoneEntry(entries[0]), id, OutboxPending, OutboxPosted, OutboxQuarantined); err != nil {
			return err
		}
	}
	return nil
}

// UpdateMemoryOutbox writes back what the sender learned about unsaved rows. A
// row that was settled meanwhile stays settled.
func (s *Store) UpdateMemoryOutbox(rows ...MemoryOutboxRow) error {
	if len(rows) == 0 {
		return nil
	}
	return s.inTx(func(q workQuerier) error {
		for _, r := range rows {
			if _, err := q.Exec(`UPDATE memory_outbox SET path = ?, kind = ?, entry = ?, was = ?, status = ?, attempts = ?, alone = ?, next_at = ?, failing = ?, done_at = ?, reason = ?
				WHERE id = ? AND status IN (?, ?)`, r.Path, r.Kind, r.Entry, r.Old, r.Status, r.Attempts, r.Alone, r.NextAt, r.Failing,
				r.DoneAt, r.Reason, r.ID, OutboxPending, OutboxPosted); err != nil {
				return err
			}
		}
		return nil
	})
}

// MemoryOutboxQueue is a namespace with unsaved rows: when the first of them
// is due, and how urgent the most urgent is.
type MemoryOutboxQueue struct {
	Namespace string
	Next      int64
	Priority  int
}

// MemoryOutboxQueues are the namespaces with unsaved rows.
func (s *Store) MemoryOutboxQueues() ([]MemoryOutboxQueue, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT namespace, MIN(next_at), MIN(priority) FROM memory_outbox WHERE status IN (?, ?)
		GROUP BY namespace ORDER BY namespace`, OutboxPending, OutboxPosted)
	return workRows(rows, err, func(q *MemoryOutboxQueue) []any { return []any{&q.Namespace, &q.Next, &q.Priority} })
}

// MemoryOutboxDue are a namespace's unsaved rows to look at now, most urgent
// first.
func (s *Store) MemoryOutboxDue(namespace string, now int64, limit int) ([]MemoryOutboxRow, error) {
	return s.outboxRows(`SELECT `+outboxCols+` FROM memory_outbox WHERE namespace = ? AND status IN (?, ?) AND next_at <= ?
		ORDER BY priority, seq LIMIT ?`, namespace, OutboxPending, OutboxPosted, now, limit)
}

// UnsavedMemory are a namespace's unsaved rows, oldest first.
func (s *Store) UnsavedMemory(namespace string) ([]MemoryOutboxRow, error) {
	return s.outboxRows(`SELECT `+outboxCols+` FROM memory_outbox WHERE namespace = ? AND status IN (?, ?) ORDER BY seq`,
		namespace, OutboxPending, OutboxPosted)
}

// HeldMemory are a namespace's rows that the store does not show: the unsaved,
// and those it refused. Oldest first.
func (s *Store) HeldMemory(namespace string) ([]MemoryOutboxRow, error) {
	return s.outboxRows(`SELECT `+outboxCols+` FROM memory_outbox WHERE namespace = ? AND status IN (?, ?, ?) ORDER BY seq, id`,
		namespace, OutboxPending, OutboxPosted, OutboxQuarantined)
}

// MemoryOutboxByID is one row in any status, or none.
func (s *Store) MemoryOutboxByID(id string) ([]MemoryOutboxRow, error) {
	return s.outboxRows(`SELECT `+outboxCols+` FROM memory_outbox WHERE id = ?`, id)
}

// QuarantinedMemory are the rows GitLoom refused for good.
func (s *Store) QuarantinedMemory(limit int) ([]MemoryOutboxRow, error) {
	return s.outboxRows(`SELECT `+outboxCols+` FROM memory_outbox WHERE status = ? ORDER BY seq DESC LIMIT ?`, OutboxQuarantined, limit)
}

// MemoryOutboxCounts are how many rows are unsaved and quarantined, since when
// the oldest failure still going on has failed, and when the next is due (0
// for none).
func (s *Store) MemoryOutboxCounts() (unsaved, quarantined int, failing, next int64, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var f, n sql.NullInt64
	if err = s.queryRow(`SELECT COUNT(*), MIN(CASE WHEN failing > 0 THEN failing END), MIN(next_at) FROM memory_outbox WHERE status IN (?, ?)`,
		OutboxPending, OutboxPosted).Scan(&unsaved, &f, &n); err != nil {
		return
	}
	err = s.queryRow(`SELECT COUNT(*) FROM memory_outbox WHERE status = ?`, OutboxQuarantined).Scan(&quarantined)
	return unsaved, quarantined, f.Int64, n.Int64, err
}

// WaitingMemory counts the rows GitLoom has not accepted yet.
func (s *Store) WaitingMemory() (n int, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	err = s.queryRow(`SELECT COUNT(*) FROM memory_outbox WHERE status = ?`, OutboxPending).Scan(&n)
	return
}

// EndedMemory counts the rows that were over before they were sent.
func (s *Store) EndedMemory() (n int, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	err = s.queryRow(`SELECT COUNT(*) FROM memory_outbox WHERE status = ?`, OutboxEnded).Scan(&n)
	return
}

// ReleaseMemoryOutbox makes every waiting row due, once an outage is over.
func (s *Store) ReleaseMemoryOutbox(now int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE memory_outbox SET next_at = ? WHERE status = ? AND next_at > ?`, now, OutboxPending, now)
	return err
}

// PruneMemoryOutbox removes finished rows older than before. One that was over
// before it was sent stays while a write of its memory from before it was done
// is unsaved: that may be the one that ends what is held.
func (s *Store) PruneMemoryOutbox(before int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`DELETE FROM memory_outbox WHERE done_at < ? AND (status IN (?, ?) OR status = ? AND NOT EXISTS (
		SELECT 1 FROM memory_outbox u WHERE u.namespace = memory_outbox.namespace AND u.status IN (?, ?, ?) AND u.created_at <= memory_outbox.done_at))`,
		before, OutboxSaved, OutboxSettled, OutboxEnded, OutboxPending, OutboxPosted, OutboxQuarantined)
	return err
}

// AddMemorySources records where facts came from. Repeating it is no change.
func (s *Store) AddMemorySources(rows []MemorySourceRow) error {
	if len(rows) == 0 {
		return nil
	}
	return s.inTx(func(q workQuerier) error { return addMemorySources(q, rows) })
}

func addMemorySources(q workQuerier, rows []MemorySourceRow) error {
	for _, r := range rows {
		if _, err := q.Exec(`INSERT OR IGNORE INTO memory_sources (id, namespace, doc, fact, audience, boundary, source, at) VALUES (`+marks(8)+`)`,
			r.ID, r.Namespace, r.Doc, r.Fact, r.Audience, r.Boundary, r.Source, r.At); err != nil {
			return err
		}
	}
	return nil
}

// DropMemorySources removes the records of facts that are gone.
func (s *Store) DropMemorySources(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return s.inTx(func(q workQuerier) error {
		for _, id := range ids {
			if _, err := q.Exec(`DELETE FROM memory_sources WHERE id = ?`, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// MemorySourcesBefore are a namespace's records from before a time.
func (s *Store) MemorySourcesBefore(namespace string, before int64) ([]MemorySourceRow, error) {
	return s.sourceRows(`namespace = ? AND at < ?`, namespace, before)
}

func (s *Store) sourceRows(where string, args ...any) ([]MemorySourceRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT id, namespace, doc, fact, audience, boundary, source, at FROM memory_sources WHERE `+where+` ORDER BY at, id`, args...)
	return workRows(rows, err, func(r *MemorySourceRow) []any {
		return []any{&r.ID, &r.Namespace, &r.Doc, &r.Fact, &r.Audience, &r.Boundary, &r.Source, &r.At}
	})
}

// MemorySources are the recorded sources of these documents' facts.
func (s *Store) MemorySources(docs []string) ([]MemorySourceRow, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	args := make([]any, len(docs))
	for i, d := range docs {
		args[i] = d
	}
	return s.sourceRows(`doc IN (`+marks(len(docs))+`)`, args...)
}

// AddMemoryHistory keeps what a fact said before it was replaced.
func (s *Store) AddMemoryHistory(r MemoryHistoryRow) error {
	return s.inTx(func(q workQuerier) error { return addMemoryHistory(q, &r) })
}

func addMemoryHistory(q workQuerier, r *MemoryHistoryRow) error {
	if r == nil {
		return nil
	}
	_, err := q.Exec(`INSERT INTO memory_history (id, doc, was, became, why, source, at) VALUES (`+marks(7)+`)`,
		r.ID, r.Doc, r.Old, r.New, r.Why, r.Source, r.At)
	return err
}

// DropMemoryHistory takes back a row whose replacement never happened.
func (s *Store) DropMemoryHistory(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`DELETE FROM memory_history WHERE id = ?`, id)
	return err
}

// MemoryHistory is what a document's facts used to say, newest first.
func (s *Store) MemoryHistory(doc string, limit int) ([]MemoryHistoryRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT id, doc, was, became, why, source, at FROM memory_history WHERE doc = ? ORDER BY at DESC LIMIT ?`, doc, limit)
	return workRows(rows, err, func(r *MemoryHistoryRow) []any {
		return []any{&r.ID, &r.Doc, &r.Old, &r.New, &r.Why, &r.Source, &r.At}
	})
}

// PendingMemoryOutbox counts a document's rows the store does not show yet:
// the unsaved, and those it refused.
func (s *Store) PendingMemoryOutbox(namespace, path string) (n int, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	err = s.queryRow(`SELECT COUNT(*) FROM memory_outbox WHERE namespace = ? AND path = ? AND status IN (?, ?, ?)`,
		namespace, path, OutboxPending, OutboxPosted, OutboxQuarantined).Scan(&n)
	return
}
