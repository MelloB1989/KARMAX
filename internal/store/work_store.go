package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Rows and one transaction primitive for internal/work, which owns the rules.

// ErrWorkRace means another writer changed a row between this transaction's
// read and its write. The transaction was rolled back; run it again.
var ErrWorkRace = errors.New("store: work row changed underneath")

type WorkItemRow struct {
	ID, Boundary, Kind, Status, OwnerKind          string
	Epoch, Rev, LastEventAt, UpdatedAt, PurgeAfter int64
	Doc                                            string
}

type WorkRefRow struct {
	Boundary, Kind, Hash, Ref, ItemID, How, EventID string
	Rev                                             int64
}

type WorkNoteRow struct {
	ID, Boundary, Audience, ItemID, EventID string
	Rev, CreatedAt, ExpiresAt               int64
	Doc                                     string
}

type WorkEventRow struct {
	EventID, ItemID, Boundary, Chat, Audience string
	At, Placed                                int64
	What, Title, Severity, Outcome, How       string
	ViaKind, ViaHash, ViaRef                  string
	P                                         float64
	Delivery                                  string
}

type WorkSessionRow struct {
	ID, Boundary string
	Rev, SeenAt  int64
	Doc          string
}

type WorkMapRow struct {
	Hash, Ref, Boundary, Island string
	Rev, SeenAt                 int64
}

type WorkReceiptRow struct {
	ID, Session, ItemID, Hash, State string
	At                               int64
}

type WorkRouteRow struct {
	ID, EventID, Boundary, Chosen string
	P                             float64
	How, Model                    string
	At                            int64
	Verdict                       string
}

// State outbox statuses.
const (
	StatePending     = "pending"
	StateSent        = "sent"
	StateQuarantined = "quarantined"
)

// StateRow is one key of GitLoom's /v1/state as KARMAX last wrote it. Times
// are Unix milliseconds; Version is GitLoom's, 0 when it has no such row.
type StateRow struct {
	Key, Boundary                    string
	Rev                              int64
	Value, WriteID                   string
	WrittenAt, ExpiresAt, PurgeAfter int64
	Version                          int64
	Status                           string
	Attempts                         int
	NextAt, Failing                  int64
	Reason                           string
}

type workQuerier interface {
	Exec(q string, args ...any) (sql.Result, error)
	Query(q string, args ...any) (*sql.Rows, error)
	QueryRow(q string, args ...any) *sql.Row
}

type storeQuerier struct{ s *Store }

func (q storeQuerier) Exec(s string, a ...any) (sql.Result, error) { return q.s.exec(s, a...) }
func (q storeQuerier) Query(s string, a ...any) (*sql.Rows, error) { return q.s.query(s, a...) }
func (q storeQuerier) QueryRow(s string, a ...any) *sql.Row        { return q.s.queryRow(s, a...) }

// WorkTx reads and writes the work tables, inside a transaction when it came
// from Store.WorkTx.
type WorkTx struct{ q workQuerier }

// WorkTx runs fn in one transaction and commits it if fn returns nil. fn may
// run again after ErrWorkRace, so it must not act outside the database.
func (s *Store) WorkTx(fn func(*WorkTx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return err
	}
	// Also when fn panics: SQLite has one connection, and a transaction left
	// open on it would stop the whole daemon. After a commit this does nothing.
	defer func() { _ = tx.Rollback() }()
	if err := fn(&WorkTx{q: tx}); err != nil {
		return err
	}
	return tx.Commit()
}

// WorkRead runs fn without a transaction, so it works when writes do not.
func (s *Store) WorkRead(fn func(*WorkTx) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return fn(&WorkTx{q: storeQuerier{s}})
}

func workRows[T any](rows *sql.Rows, err error, scan func(*T) []any) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := rows.Scan(scan(&v)...); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func workOne[T any](row *sql.Row, scan func(*T) []any) (T, bool, error) {
	var v T
	err := row.Scan(scan(&v)...)
	if errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	}
	return v, err == nil, err
}

// wrote turns "no row matched" into ErrWorkRace.
func wrote(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrWorkRace
	}
	return nil
}

func marks(n int) string { return strings.TrimSuffix(strings.Repeat("?, ", n), ", ") }

// ── items ───────────────────────────────────────────────────────────────────

const workItemCols = `id, boundary, kind, status, owner_kind, epoch, rev, last_event_at, updated_at, purge_after, doc`

func scanWorkItem(r *WorkItemRow) []any {
	return []any{&r.ID, &r.Boundary, &r.Kind, &r.Status, &r.OwnerKind, &r.Epoch, &r.Rev, &r.LastEventAt, &r.UpdatedAt, &r.PurgeAfter, &r.Doc}
}

func (t *WorkTx) Item(id string) (WorkItemRow, bool, error) {
	return workOne(t.q.QueryRow(`SELECT `+workItemCols+` FROM work_items WHERE id = ?`, id), scanWorkItem)
}

// PutItem inserts r when was is 0, and otherwise replaces revision was.
func (t *WorkTx) PutItem(r WorkItemRow, was int64) error {
	if was == 0 {
		return wrote(t.q.Exec(`INSERT INTO work_items (`+workItemCols+`) VALUES (`+marks(11)+`) ON CONFLICT(id) DO NOTHING`,
			r.ID, r.Boundary, r.Kind, r.Status, r.OwnerKind, r.Epoch, r.Rev, r.LastEventAt, r.UpdatedAt, r.PurgeAfter, r.Doc))
	}
	return wrote(t.q.Exec(`UPDATE work_items SET kind = ?, status = ?, owner_kind = ?, epoch = ?, rev = ?,
		last_event_at = ?, updated_at = ?, purge_after = ?, doc = ? WHERE id = ? AND rev = ?`,
		r.Kind, r.Status, r.OwnerKind, r.Epoch, r.Rev, r.LastEventAt, r.UpdatedAt, r.PurgeAfter, r.Doc, r.ID, was))
}

// WorkItemFilter selects items; zero fields do not filter.
type WorkItemFilter struct {
	Boundary, Kind, OwnerKind string
	Statuses                  []string
	Owned                     bool  // has an owner
	QuietSince                int64 // no event since
	Limit                     int   // 0 for all
}

// Items are newest activity first.
func (t *WorkTx) Items(f WorkItemFilter) ([]WorkItemRow, error) {
	q, args := `SELECT `+workItemCols+` FROM work_items WHERE 1 = 1`, []any{}
	add := func(cond string, v ...any) { q += " AND " + cond; args = append(args, v...) }
	if f.Boundary != "" {
		add("boundary = ?", f.Boundary)
	}
	if f.Kind != "" {
		add("kind = ?", f.Kind)
	}
	if f.OwnerKind != "" {
		add("owner_kind = ?", f.OwnerKind)
	}
	if f.Owned {
		add("owner_kind <> ''")
	}
	if f.QuietSince != 0 {
		add("last_event_at < ?", f.QuietSince)
	}
	if len(f.Statuses) > 0 {
		vals := make([]any, len(f.Statuses))
		for i, s := range f.Statuses {
			vals[i] = s
		}
		add("status IN ("+marks(len(vals))+")", vals...)
	}
	q += " ORDER BY last_event_at DESC, id DESC"
	if f.Limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", f.Limit)
	}
	rows, err := t.q.Query(q, args...)
	return workRows(rows, err, scanWorkItem)
}

// PurgeWork removes what is past its purge time: items with their refs and
// events, notes a week past their expiry, and sessions quiet for a week.
func (t *WorkTx) PurgeWork(now int64) error {
	const week = 7 * 24 * 3600
	const gone = `(SELECT id FROM work_items WHERE purge_after > 0 AND purge_after < ?)`
	for _, st := range []struct {
		q string
		v int64
	}{
		{`DELETE FROM work_refs WHERE item_id IN ` + gone, now},
		{`DELETE FROM work_events WHERE item_id IN ` + gone, now},
		{`DELETE FROM work_items WHERE purge_after > 0 AND purge_after < ?`, now},
		{`DELETE FROM work_notes WHERE expires_at < ?`, now - week},
		{`DELETE FROM work_sessions WHERE seen_at < ?`, now - week},
	} {
		if _, err := t.q.Exec(st.q, st.v); err != nil {
			return err
		}
	}
	// GitLoom removes its own copies by the purge time each was sent with.
	_, err := t.q.Exec(`DELETE FROM state_outbox WHERE status <> ? AND purge_after > 0 AND purge_after < ?`, StatePending, now*1000)
	return err
}

// ── refs ────────────────────────────────────────────────────────────────────

const workRefCols = `boundary, kind, ref_hash, ref, item_id, how, event_id, rev`

func scanWorkRef(r *WorkRefRow) []any {
	return []any{&r.Boundary, &r.Kind, &r.Hash, &r.Ref, &r.ItemID, &r.How, &r.EventID, &r.Rev}
}

func (t *WorkTx) Ref(boundary, kind, hash string) (WorkRefRow, bool, error) {
	return workOne(t.q.QueryRow(`SELECT `+workRefCols+` FROM work_refs WHERE boundary = ? AND kind = ? AND ref_hash = ?`,
		boundary, kind, hash), scanWorkRef)
}

func (t *WorkTx) RefsOf(item string) ([]WorkRefRow, error) {
	rows, err := t.q.Query(`SELECT `+workRefCols+` FROM work_refs WHERE item_id = ? ORDER BY kind, ref_hash`, item)
	return workRows(rows, err, scanWorkRef)
}

// PutRef inserts r when was is 0, and otherwise replaces revision was. Two
// writers of one new ref cannot both succeed.
func (t *WorkTx) PutRef(r WorkRefRow, was int64) error {
	if was == 0 {
		return wrote(t.q.Exec(`INSERT INTO work_refs (`+workRefCols+`) VALUES (`+marks(8)+`) ON CONFLICT(boundary, kind, ref_hash) DO NOTHING`,
			r.Boundary, r.Kind, r.Hash, r.Ref, r.ItemID, r.How, r.EventID, r.Rev))
	}
	return wrote(t.q.Exec(`UPDATE work_refs SET item_id = ?, how = ?, event_id = ?, rev = ?
		WHERE boundary = ? AND kind = ? AND ref_hash = ? AND rev = ?`,
		r.ItemID, r.How, r.EventID, r.Rev, r.Boundary, r.Kind, r.Hash, was))
}

// ── events ──────────────────────────────────────────────────────────────────

const workEventCols = `event_id, item_id, boundary, chat, audience, at, placed, what, title, severity, outcome, how, via_kind, via_hash, via_ref, p, delivery`

func scanWorkEvent(r *WorkEventRow) []any {
	return []any{&r.EventID, &r.ItemID, &r.Boundary, &r.Chat, &r.Audience, &r.At, &r.Placed, &r.What, &r.Title,
		&r.Severity, &r.Outcome, &r.How, &r.ViaKind, &r.ViaHash, &r.ViaRef, &r.P, &r.Delivery}
}

func (t *WorkTx) Event(id string) (WorkEventRow, bool, error) {
	return workOne(t.q.QueryRow(`SELECT `+workEventCols+` FROM work_events WHERE event_id = ?`, id), scanWorkEvent)
}

func (t *WorkTx) AddEvent(r WorkEventRow) error {
	return wrote(t.q.Exec(`INSERT INTO work_events (`+workEventCols+`) VALUES (`+marks(17)+`) ON CONFLICT(event_id) DO NOTHING`,
		r.EventID, r.ItemID, r.Boundary, r.Chat, r.Audience, r.At, r.Placed, r.What, r.Title,
		r.Severity, r.Outcome, r.How, r.ViaKind, r.ViaHash, r.ViaRef, r.P, r.Delivery))
}

// Events are the item's, newest first. An empty audience sees all of them.
func (t *WorkTx) Events(item, audience string, limit int) ([]WorkEventRow, error) {
	q, args := `SELECT `+workEventCols+` FROM work_events WHERE item_id = ?`, []any{item}
	if audience != "" {
		q += ` AND audience = ?`
		args = append(args, audience)
	}
	q += ` ORDER BY at DESC, placed DESC, event_id DESC`
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := t.q.Query(q, args...)
	return workRows(rows, err, scanWorkEvent)
}

func (t *WorkTx) MoveEvent(id, boundary, item string) error {
	_, err := t.q.Exec(`UPDATE work_events SET item_id = ?, boundary = ? WHERE event_id = ?`, item, boundary, id)
	return err
}

func (t *WorkTx) SetEventDelivery(id, delivery string) error {
	_, err := t.q.Exec(`UPDATE work_events SET delivery = ? WHERE event_id = ?`, delivery, id)
	return err
}

// ── notes ───────────────────────────────────────────────────────────────────

const workNoteCols = `id, boundary, audience, item_id, event_id, rev, created_at, expires_at, doc`

func scanWorkNote(r *WorkNoteRow) []any {
	return []any{&r.ID, &r.Boundary, &r.Audience, &r.ItemID, &r.EventID, &r.Rev, &r.CreatedAt, &r.ExpiresAt, &r.Doc}
}

func (t *WorkTx) Note(id string) (WorkNoteRow, bool, error) {
	return workOne(t.q.QueryRow(`SELECT `+workNoteCols+` FROM work_notes WHERE id = ?`, id), scanWorkNote)
}

func (t *WorkTx) PutNote(r WorkNoteRow, was int64) error {
	if was == 0 {
		return wrote(t.q.Exec(`INSERT INTO work_notes (`+workNoteCols+`) VALUES (`+marks(9)+`) ON CONFLICT(id) DO NOTHING`,
			r.ID, r.Boundary, r.Audience, r.ItemID, r.EventID, r.Rev, r.CreatedAt, r.ExpiresAt, r.Doc))
	}
	return wrote(t.q.Exec(`UPDATE work_notes SET item_id = ?, rev = ?, expires_at = ?, doc = ? WHERE id = ? AND rev = ?`,
		r.ItemID, r.Rev, r.ExpiresAt, r.Doc, r.ID, was))
}

// NotesOf are live notes (after now), newest first; empty strings do not
// filter.
func (t *WorkTx) NotesOf(boundary, item, audience string, now int64, limit int) ([]WorkNoteRow, error) {
	q, args := `SELECT `+workNoteCols+` FROM work_notes WHERE expires_at > ?`, []any{now}
	for _, c := range []struct{ col, v string }{{"boundary", boundary}, {"item_id", item}, {"audience", audience}} {
		if c.v != "" {
			q += " AND " + c.col + " = ?"
			args = append(args, c.v)
		}
	}
	q += ` ORDER BY created_at DESC, id DESC`
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := t.q.Query(q, args...)
	return workRows(rows, err, scanWorkNote)
}

// ── sessions ────────────────────────────────────────────────────────────────

func (t *WorkTx) Session(id string) (WorkSessionRow, bool, error) {
	return workOne(t.q.QueryRow(`SELECT id, boundary, rev, seen_at, doc FROM work_sessions WHERE id = ?`, id),
		func(r *WorkSessionRow) []any { return []any{&r.ID, &r.Boundary, &r.Rev, &r.SeenAt, &r.Doc} })
}

func (t *WorkTx) PutSession(r WorkSessionRow, was int64) error {
	if was == 0 {
		return wrote(t.q.Exec(`INSERT INTO work_sessions (id, boundary, rev, seen_at, doc) VALUES (?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
			r.ID, r.Boundary, r.Rev, r.SeenAt, r.Doc))
	}
	return wrote(t.q.Exec(`UPDATE work_sessions SET boundary = ?, rev = ?, seen_at = ?, doc = ? WHERE id = ? AND rev = ?`,
		r.Boundary, r.Rev, r.SeenAt, r.Doc, r.ID, was))
}

// ── the boundary map ────────────────────────────────────────────────────────

const workMapCols = `ref_hash, ref, boundary, island, rev, seen_at`

func scanWorkMap(r *WorkMapRow) []any {
	return []any{&r.Hash, &r.Ref, &r.Boundary, &r.Island, &r.Rev, &r.SeenAt}
}

func (t *WorkTx) Mapped(hash string) (WorkMapRow, bool, error) {
	return workOne(t.q.QueryRow(`SELECT `+workMapCols+` FROM work_map WHERE ref_hash = ?`, hash), scanWorkMap)
}

func (t *WorkTx) PutMapped(r WorkMapRow, was int64) error {
	if was == 0 {
		return wrote(t.q.Exec(`INSERT INTO work_map (`+workMapCols+`) VALUES (`+marks(6)+`) ON CONFLICT(ref_hash) DO NOTHING`,
			r.Hash, r.Ref, r.Boundary, r.Island, r.Rev, r.SeenAt))
	}
	return wrote(t.q.Exec(`UPDATE work_map SET boundary = ?, rev = ?, seen_at = ? WHERE ref_hash = ? AND rev = ?`,
		r.Boundary, r.Rev, r.SeenAt, r.Hash, was))
}

func (t *WorkTx) MapRows() ([]WorkMapRow, error) {
	rows, err := t.q.Query(`SELECT ` + workMapCols + ` FROM work_map ORDER BY seen_at DESC, ref_hash`)
	return workRows(rows, err, scanWorkMap)
}

// ── receipts and the shadow log ─────────────────────────────────────────────

func (t *WorkTx) AddReceipt(r WorkReceiptRow) error {
	_, err := t.q.Exec(`INSERT INTO work_receipts (id, session, item_id, hash, state, at) VALUES (?, ?, ?, ?, ?, ?)`,
		r.ID, r.Session, r.ItemID, r.Hash, r.State, r.At)
	return err
}

func (t *WorkTx) Receipts(session string, limit int) ([]WorkReceiptRow, error) {
	rows, err := t.q.Query(fmt.Sprintf(`SELECT id, session, item_id, hash, state, at FROM work_receipts
		WHERE session = ? ORDER BY at DESC, id DESC LIMIT %d`, limit), session)
	return workRows(rows, err, func(r *WorkReceiptRow) []any {
		return []any{&r.ID, &r.Session, &r.ItemID, &r.Hash, &r.State, &r.At}
	})
}

func (t *WorkTx) AddRoute(r WorkRouteRow) error {
	_, err := t.q.Exec(`INSERT INTO work_routes (id, event_id, boundary, chosen, p, how, model, at, verdict) VALUES (`+marks(9)+`)`,
		r.ID, r.EventID, r.Boundary, r.Chosen, r.P, r.How, r.Model, r.At, r.Verdict)
	return err
}

func (t *WorkTx) Routes(unmarked bool, limit int) ([]WorkRouteRow, error) {
	q := `SELECT id, event_id, boundary, chosen, p, how, model, at, verdict FROM work_routes`
	if unmarked {
		q += ` WHERE verdict = ''`
	}
	rows, err := t.q.Query(q + fmt.Sprintf(` ORDER BY at DESC, id DESC LIMIT %d`, limit))
	return workRows(rows, err, func(r *WorkRouteRow) []any {
		return []any{&r.ID, &r.EventID, &r.Boundary, &r.Chosen, &r.P, &r.How, &r.Model, &r.At, &r.Verdict}
	})
}

// MarkRoute reports whether there was such a route.
func (t *WorkTx) MarkRoute(id, verdict string) (bool, error) {
	var n int
	if err := t.q.QueryRow(`SELECT COUNT(*) FROM work_routes WHERE id = ?`, id).Scan(&n); err != nil || n == 0 {
		return false, err
	}
	_, err := t.q.Exec(`UPDATE work_routes SET verdict = ? WHERE id = ?`, verdict, id)
	return err == nil, err
}

// ── the copy to GitLoom ─────────────────────────────────────────────────────

const stateCols = `skey, boundary, rev, value, write_id, written_at, expires_at, purge_after, version, status, attempts, next_at, failing, reason`

func scanState(r *StateRow) []any {
	return []any{&r.Key, &r.Boundary, &r.Rev, &r.Value, &r.WriteID, &r.WrittenAt, &r.ExpiresAt, &r.PurgeAfter,
		&r.Version, &r.Status, &r.Attempts, &r.NextAt, &r.Failing, &r.Reason}
}

func (t *WorkTx) State(key string) (StateRow, bool, error) {
	return workOne(t.q.QueryRow(`SELECT `+stateCols+` FROM state_outbox WHERE skey = ?`, key), scanState)
}

// PutState replaces the whole outbox row for r.Key.
func (t *WorkTx) PutState(r StateRow) error {
	_, err := t.q.Exec(`INSERT INTO state_outbox (`+stateCols+`) VALUES (`+marks(14)+`)
ON CONFLICT(skey) DO UPDATE SET
	rev = excluded.rev, value = excluded.value, write_id = excluded.write_id, written_at = excluded.written_at,
	expires_at = excluded.expires_at, purge_after = excluded.purge_after, version = excluded.version,
	status = excluded.status, attempts = excluded.attempts, next_at = excluded.next_at,
	failing = excluded.failing, reason = excluded.reason`,
		r.Key, r.Boundary, r.Rev, r.Value, r.WriteID, r.WrittenAt, r.ExpiresAt, r.PurgeAfter,
		r.Version, r.Status, r.Attempts, r.NextAt, r.Failing, r.Reason)
	return err
}

// SettleState replaces the outbox row for r.Key if it still holds the write
// writeID, and otherwise only records GitLoom's version of the older one.
func (t *WorkTx) SettleState(r StateRow, writeID string) (settled bool, err error) {
	err = wrote(t.q.Exec(`UPDATE state_outbox SET rev = ?, value = ?, write_id = ?, written_at = ?, expires_at = ?, purge_after = ?,
		version = ?, status = ?, attempts = ?, next_at = ?, failing = ?, reason = ? WHERE skey = ? AND write_id = ?`,
		r.Rev, r.Value, r.WriteID, r.WrittenAt, r.ExpiresAt, r.PurgeAfter,
		r.Version, r.Status, r.Attempts, r.NextAt, r.Failing, r.Reason, r.Key, writeID))
	if !errors.Is(err, ErrWorkRace) {
		return err == nil, err
	}
	_, err = t.q.Exec(`UPDATE state_outbox SET version = ?, next_at = 0 WHERE skey = ? AND write_id <> ?`, r.Version, r.Key, writeID)
	return false, err
}

// QueueState makes r the newest revision of its key, keeping what is known of
// GitLoom's copy and any backoff in progress.
func (t *WorkTx) QueueState(r StateRow) error {
	old, ok, err := t.State(r.Key)
	if err != nil {
		return err
	}
	r.Status = StatePending
	if ok {
		r.Version = old.Version
		if old.Status == StatePending {
			r.Attempts, r.NextAt, r.Failing, r.Reason = old.Attempts, old.NextAt, old.Failing, old.Reason
		}
	}
	return t.PutState(r)
}

// StateDue are the pending rows whose retry time has come, oldest first.
func (t *WorkTx) StateDue(nowMS int64, limit int) ([]StateRow, error) {
	rows, err := t.q.Query(fmt.Sprintf(`SELECT `+stateCols+` FROM state_outbox
		WHERE status = ? AND next_at <= ? ORDER BY next_at, written_at, skey LIMIT %d`, limit), StatePending, nowMS)
	return workRows(rows, err, scanState)
}

// StateRows pages through every row in key order.
func (t *WorkTx) StateRows(after string, limit int) ([]StateRow, error) {
	rows, err := t.q.Query(fmt.Sprintf(`SELECT `+stateCols+` FROM state_outbox WHERE skey > ? ORDER BY skey LIMIT %d`, limit), after)
	return workRows(rows, err, scanState)
}

// StateQuarantine are the rows GitLoom refused for good.
func (t *WorkTx) StateQuarantine() ([]StateRow, error) {
	rows, err := t.q.Query(`SELECT `+stateCols+` FROM state_outbox WHERE status = ? ORDER BY skey`, StateQuarantined)
	return workRows(rows, err, scanState)
}

// StateCounts are the rows waiting, those refused, and when the oldest
// failure still going on began (0 for none).
func (t *WorkTx) StateCounts() (pending, quarantined int, failing int64, err error) {
	err = t.q.QueryRow(`SELECT
		COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0),
		COALESCE(MIN(CASE WHEN status = ? AND failing > 0 THEN failing END), 0) FROM state_outbox`,
		StatePending, StateQuarantined, StatePending).Scan(&pending, &quarantined, &failing)
	return
}
