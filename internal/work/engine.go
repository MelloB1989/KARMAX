package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Options configure New. The zero value is usable and off.
type Options struct {
	Mode   Mode
	Claims bool
	// Install names this KARMAX to GitLoom, where only one may keep a record.
	// Keep it outside the database, so that a lost database is still the same
	// install. "" uses an id kept in the database.
	Install string
	// Filter masks secrets in every free-text field before it is stored.
	Filter func(string) string
	Now    func() time.Time
	Log    *zap.Logger
}

// ModeFromEnv reads KARMAX_WORK. Anything but "shadow" or "on" is off.
func ModeFromEnv() Mode {
	switch Mode(strings.ToLower(strings.TrimSpace(os.Getenv("KARMAX_WORK")))) {
	case On:
		return On
	case Shadow:
		return Shadow
	}
	return Off
}

// ClaimsFromEnv reads KARMAX_WORK_CLAIMS.
func ClaimsFromEnv() bool { return strings.TrimSpace(os.Getenv("KARMAX_WORK_CLAIMS")) == "1" }

// Engine is the Service backed by KARMAX's database. It is safe for
// concurrent use.
type Engine struct {
	st  *store.Store
	o   Options
	log *zap.Logger

	// wake tells the copier there is something to send; it never blocks.
	wake chan struct{}

	checker string // see AsChecker
	*memo
}

// memo is what an engine remembers between calls. AsChecker shares it.
type memo struct {
	mu     sync.Mutex
	status Status
	// swept is when the last sweep ran, and excused the leases it let pass.
	swept   time.Time
	excused map[string]int64
}

var _ Service = (*Engine)(nil)

// New is the record kept in st.
func New(st *store.Store, o Options) *Engine {
	if o.Mode == "" {
		o.Mode = Off
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Filter == nil {
		o.Filter = func(s string) string { return s }
	}
	if o.Log == nil {
		o.Log = zap.NewNop()
	}
	e := &Engine{st: st, o: o, log: o.Log, wake: make(chan struct{}, 1), memo: &memo{status: Status{Mode: o.Mode, Claims: o.Claims}}}
	if o.Mode != Off {
		var row store.WorkInstallRow
		if err := st.WorkRead(func(t *store.WorkTx) (err error) { row, _, err = t.Install(); return }); err == nil && row.Refused != "" {
			e.wrote(refusedBy(row.Refused))
		}
	}
	return e
}

// AsChecker is the same engine for the check that opens and closes KARMAX's
// own faults. Only through it do events arrive on SelfAccount, and is a fault
// whose GoneWhen.Check is check finished, dropped or joined.
func (e *Engine) AsChecker(check string) Service {
	c := *e
	c.checker = check
	return &c
}

func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

// isRule reports an error that is an answer rather than a failure.
func isRule(err error) bool {
	for _, r := range []error{ErrNotFound, ErrOwned, ErrStale, ErrBoundary, ErrNotSame, ErrState, ErrNotGone, ErrInvalid, ErrChecker, ErrOff, errPreview} {
		if errors.Is(err, r) {
			return true
		}
	}
	return false
}

func (e *Engine) wrote(err error) {
	if err != nil && isRule(err) {
		return
	}
	e.mu.Lock()
	was := e.status.Degraded
	e.status.Degraded, e.status.Reason, e.status.OtherInstall = err != nil, "", ""
	var other refusedBy
	if errors.As(err, &other) {
		e.status.OtherInstall = string(other)
	}
	if err != nil {
		e.status.Reason = "the last write failed: " + err.Error()
	}
	e.mu.Unlock()
	if err != nil && !was {
		e.log.Error("work: writes are failing; reads still work", zap.Error(err))
	}
	if err == nil {
		select {
		case e.wake <- struct{}{}:
		default:
		}
	}
}

// tx is one unit of work: items are loaded once, changed in memory, and
// written with their copies to the outbox when fn returns.
type tx struct {
	*store.WorkTx
	e     *Engine
	now   time.Time
	items map[string]*Item
	was   map[string]int64 // revision read; 0 for a new item
	purge map[string]int64
	dirty []string
}

const (
	// A change that keeps losing races is given up after this long.
	raceBound = 20 * time.Second
)

// change runs fn in a transaction, again if another writer got there first.
func (e *Engine) change(ctx context.Context, fn func(*tx) error) error {
	if e.o.Mode == Off {
		return ErrOff
	}
	var err error
	began := time.Now()
	for i := 0; i == 0 || time.Since(began) < raceBound; i++ {
		if err = ctx.Err(); err != nil {
			return err
		}
		err = e.st.WorkTx(func(w *store.WorkTx) error {
			if row, _, err := w.Install(); err != nil {
				return err
			} else if row.Refused != "" {
				return refusedBy(row.Refused)
			}
			t := e.newTx(w)
			if err := fn(t); err != nil {
				return err
			}
			return t.flush()
		})
		if !raced(err) {
			break
		}
		// Not in step with whoever else is waiting.
		time.Sleep(time.Duration(rand.Int64N(int64(min(i+1, 50) * int(2*time.Millisecond)))))
	}
	e.wrote(err)
	return err
}

// raced reports that another writer was in the way and nothing was written:
// on one of the rows, or, with a second process on SQLite, on the file.
func raced(err error) bool {
	if err == nil || errors.Is(err, store.ErrWorkRace) {
		return err != nil
	}
	s := strings.ToLower(err.Error())
	for _, busy := range []string{"deadlock", "database is locked", "database table is locked", "lock wait timeout", "could not serialize"} {
		if strings.Contains(s, busy) {
			return true
		}
	}
	return false
}

// read runs fn outside a transaction, so it works while writes fail.
func (e *Engine) read(ctx context.Context, fn func(*tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return e.st.WorkRead(func(w *store.WorkTx) error { return fn(e.newTx(w)) })
}

func (e *Engine) newTx(w *store.WorkTx) *tx {
	return &tx{WorkTx: w, e: e, now: e.o.Now().UTC(), items: map[string]*Item{}, was: map[string]int64{}, purge: map[string]int64{}}
}

// item loads one item, which may since have been joined into another.
func (t *tx) item(id string) (*Item, error) {
	if it, ok := t.items[id]; ok {
		return it, nil
	}
	row, ok, err := t.Item(id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: item %s", ErrNotFound, id)
	}
	it, err := decodeItem(row)
	if err != nil {
		return nil, err
	}
	t.items[id], t.was[id], t.purge[id] = it, row.Rev, it.PurgeAfter
	return it, nil
}

func decodeItem(row store.WorkItemRow) (*Item, error) {
	var it Item
	if err := json.Unmarshal([]byte(row.Doc), &it); err != nil {
		return nil, fmt.Errorf("work: item %s: %w", row.ID, err)
	}
	return &it, nil
}

// current loads the item that now stands for id, following joins.
func (t *tx) current(id string) (*Item, error) {
	seen := map[string]bool{}
	for {
		it, err := t.item(strings.TrimSpace(id))
		if err != nil {
			return nil, err
		}
		if it.JoinedInto == "" || seen[it.ID] {
			return it, nil
		}
		seen[it.ID] = true
		id = it.JoinedInto
	}
}

func (t *tx) add(it *Item) {
	it.V = 1
	it.CreatedAt = t.now.Unix()
	t.items[it.ID], t.was[it.ID] = it, 0
	t.touch(it)
}

func (t *tx) touch(it *Item) {
	for _, id := range t.dirty {
		if id == it.ID {
			return
		}
	}
	t.dirty = append(t.dirty, it.ID)
}

// move changes an item's state if the table allows it.
func (t *tx) move(it *Item, to State) error {
	if !CanMove(it.Status, to) {
		return fmt.Errorf("%w: %s is %s and cannot become %s", ErrState, it.ID, it.Status, to)
	}
	it.Status = to
	switch to {
	case Open, Active, Blocked:
		it.ClosedAt, it.PurgeAfter = 0, 0
	case Done:
		if it.ClosedAt == 0 {
			it.ClosedAt = t.now.Unix()
		}
		it.PurgeAfter = t.now.Add(keepDone).Unix()
	case Folded, Dropped:
		if it.ClosedAt == 0 {
			it.ClosedAt = t.now.Unix()
		}
		it.PurgeAfter = t.now.Add(keepClosed).Unix()
	}
	t.touch(it)
	return nil
}

func tail[T any](s []T, n int) []T {
	if s == nil {
		return []T{}
	}
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// flush writes every changed item, and queues each change for GitLoom.
func (t *tx) flush() error {
	for _, id := range t.dirty {
		it := t.items[id]
		if it.DeadOwners == 0 {
			it.DeadTurns, it.Told = 0, false
		}
		rows, err := t.RefsOf(id)
		if err != nil {
			return err
		}
		if it.JoinedInto == "" {
			it.Refs = it.Refs[:0]
			for _, r := range rows {
				it.Refs = append(it.Refs, Ref{Kind: r.Kind, Key: r.Ref, How: How(r.How)})
			}
		}
		f := t.e.o.Filter
		it.Title, it.NextStep = clip(f(it.Title), 200), clip(f(it.NextStep), 300)
		it.WaitingFor, it.Outcome = clip(f(it.WaitingFor), 300), clip(f(it.Outcome), 300)
		it.Summary, it.Severity = clipText(f(it.Summary), 2000), clip(it.Severity, 40)
		// A value is at most 32 KB, so the lists are bounded too.
		it.Refs, it.Related, it.NotSame = tail(it.Refs, 50), tail(it.Related, 20), tail(it.NotSame, 100)
		it.Helpers, it.Watching, it.Owner.Sessions = tail(it.Helpers, 20), tail(it.Watching, 20), tail(it.Owner.Sessions, 10)
		it.standing()

		was := t.was[id]
		it.Rev, it.UpdatedAt, it.WriteID = was+1, t.now.Unix(), newID("", t.now)
		doc, err := it.fit()
		if err != nil {
			return err
		}
		if err := t.PutItem(it.row(string(doc)), was); err != nil {
			return err
		}
		if err := t.queue(itemKey(it.Boundary, it.ID), it.Boundary, it.Rev, it.WriteID, string(doc), 0, it.PurgeAfter); err != nil {
			return err
		}
		// A ref is purged with its item, and kept when the item comes back.
		if t.purge[id] != it.PurgeAfter {
			notes, err := t.NotesOf("", id, "", t.now.Unix(), 0)
			if err != nil {
				return err
			}
			for _, r := range notes {
				if err := t.moveNote(r, r.Boundary, id); err != nil {
					return err
				}
			}
			for _, r := range rows {
				if err := t.queueRef(r, 0, it.PurgeAfter); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// row is the item as it is stored.
func (it *Item) row(doc string) store.WorkItemRow {
	return store.WorkItemRow{ID: it.ID, Boundary: it.Boundary, Kind: string(it.Kind), Status: string(it.Status),
		OwnerKind: string(it.Owner.Kind), Epoch: it.Epoch, Rev: it.Rev, LastEventAt: it.LastEvent.At,
		UpdatedAt: it.UpdatedAt, PurgeAfter: it.PurgeAfter, Place: it.Arrival.placeHash(), Tell: it.ownerless() || it.displaced(), Doc: doc}
}

// maxValue leaves room below GitLoom's 32 KB for how it writes the value.
const maxValue = 30 << 10

// fit is the item's JSON within maxValue. Refs, whose rows are kept apart, and
// the other lists give way first, the largest of them each time.
func (it *Item) fit() ([]byte, error) {
	for {
		doc, err := json.Marshal(it)
		if err != nil || len(doc) <= maxValue {
			return doc, err
		}
		cut, most := func() { it.Summary = clipText(it.Summary, len([]rune(it.Summary))/2) }, 200
		for _, l := range []struct {
			v   any
			n   int
			cut func()
		}{
			{it.Refs, len(it.Refs), func() { it.Refs = tail(it.Refs, len(it.Refs)/2) }},
			{it.Helpers, len(it.Helpers), func() { it.Helpers = tail(it.Helpers, len(it.Helpers)/2) }},
			{it.Watching, len(it.Watching), func() { it.Watching = tail(it.Watching, len(it.Watching)/2) }},
			{it.Related, len(it.Related), func() { it.Related = tail(it.Related, len(it.Related)/2) }},
			{it.OwnerMoves, len(it.OwnerMoves), func() { it.OwnerMoves = it.fewer(it.OwnerMoves, len(it.OwnerMoves)/2) }},
		} {
			if b, _ := json.Marshal(l.v); l.n > 0 && len(b) > most {
				cut, most = l.cut, len(b)
			}
		}
		if most == 200 && it.Summary == "" {
			return doc, nil // nothing left to give; GitLoom has the last word
		}
		cut()
	}
}

// queue puts one row's newest revision in the outbox. Times are seconds.
func (t *tx) queue(key, boundary string, rev int64, writeID, value string, expires, purge int64) error {
	return t.QueueState(store.StateRow{Key: key, Boundary: boundary, Rev: rev, Value: value, WriteID: writeID,
		WrittenAt: t.now.UnixMilli(), ExpiresAt: expires * 1000, PurgeAfter: purge * 1000})
}

// refValue and mapValue are the copies of rows that have no struct of their
// own in the interface.
type refValue struct {
	V       int    `json:"v"`
	Rev     int64  `json:"rev"`
	Item    string `json:"item"`
	Kind    string `json:"kind"`
	Key     string `json:"key"`
	How     How    `json:"how"`
	Event   string `json:"event,omitempty"`
	WriteID string `json:"write_id"`
}

type mapValue struct {
	V        int    `json:"v"`
	Rev      int64  `json:"rev"`
	Ref      string `json:"ref"`
	Boundary string `json:"boundary"`
	Island   string `json:"island"`
	WriteID  string `json:"write_id"`
}

func (t *tx) queueRef(r store.WorkRefRow, expires, purge int64) error {
	v := refValue{V: 1, Rev: r.Rev, Item: r.ItemID, Kind: r.Kind, Key: r.Ref, How: How(r.How), Event: r.EventID, WriteID: newID("", t.now)}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return t.queue(refKey(r.Boundary, r.Kind, r.Hash), r.Boundary, r.Rev, v.WriteID, string(b), expires, purge)
}

// setRef points a ref at an item. was is the row it replaces, zero for none.
func (t *tx) setRef(it *Item, r Ref, how How, event string, was store.WorkRefRow) error {
	row := store.WorkRefRow{Boundary: it.Boundary, Kind: r.Kind, Hash: hashOf(r.Key), Ref: r.Key,
		ItemID: it.ID, How: string(how), EventID: event, Rev: was.Rev + 1}
	if err := t.PutRef(row, was.Rev); err != nil {
		return err
	}
	t.touch(it)
	if was.ItemID != "" && was.ItemID != it.ID {
		if old, err := t.item(was.ItemID); err == nil {
			t.touch(old)
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return t.queueRef(row, 0, it.PurgeAfter)
}

// ── reading ─────────────────────────────────────────────────────────────────

func (e *Engine) Get(ctx context.Context, id string) (out Item, err error) {
	err = e.read(ctx, func(t *tx) error {
		it, err := t.item(strings.TrimSpace(id))
		if err == nil {
			out = *it
		}
		return err
	})
	return
}

// View builds the answer from the chat's own events. A summary or an outcome
// may have been written by somebody who read the other chats too.
func (e *Engine) View(ctx context.Context, id, audience string) (out Item, err error) {
	if audience == "" || audience == AudienceOperator {
		return e.Get(ctx, id)
	}
	audience = short(audience)
	err = e.read(ctx, func(t *tx) error {
		it, err := t.current(id)
		if err != nil {
			return err
		}
		rows, err := t.WorkTx.Events(it.ID, audience, 0)
		if err != nil {
			return err
		}
		rows = slices.DeleteFunc(rows, unsure) // a chat reads no item through an unsure event
		if len(rows) == 0 {
			return fmt.Errorf("%w: item %s", ErrNotFound, id)
		}
		first := rows[len(rows)-1]
		out = Item{V: 1, ID: it.ID, Rev: it.Rev, Boundary: it.Boundary, Audience: audience, Kind: it.Kind, Title: first.Title,
			Status: it.Status, Epoch: it.Epoch, Helpers: []Helper{}, Watching: []string{}, Refs: []Ref{}, Related: []Related{}, NotSame: []string{},
			Owner:     Owner{Kind: it.Owner.Kind, Sessions: []string{}, Since: it.Owner.Since, LeaseUntil: it.Owner.LeaseUntil, Held: it.Owner.Held},
			CreatedAt: first.At, UpdatedAt: rows[0].At}
		out.tally(rows)
		return nil
	})
	return
}

func (e *Engine) List(ctx context.Context, q Query) (out []Item, err error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	states := q.States
	if len(states) == 0 {
		states = liveStates
	}
	f := store.WorkItemFilter{Boundary: q.Boundary, Kind: string(q.Kind), OwnerKind: string(q.Owner), Limit: limit}
	for _, s := range states {
		f.Statuses = append(f.Statuses, string(s))
	}
	if q.Session != "" {
		q.Session = short(q.Session)
		f.OwnerKinds, f.Limit = ownerKinds, 0
	}
	out = []Item{}
	err = e.read(ctx, func(t *tx) error {
		rows, err := t.Items(f)
		if err != nil {
			return err
		}
		for _, row := range rows {
			it, err := decodeItem(row)
			if err != nil {
				return err
			}
			if q.Session != "" && !contains(it.Owner.Sessions, q.Session) {
				continue
			}
			if out = append(out, *it); len(out) == limit {
				break
			}
		}
		return nil
	})
	return
}

func (e *Engine) Lookup(ctx context.Context, boundary string, ref Ref) (out Item, how How, err error) {
	if ref, err = cleanRef(ref); err != nil {
		return
	}
	err = e.read(ctx, func(t *tx) error {
		row, ok, err := t.Ref(boundary, ref.Kind, hashOf(ref.Key))
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: ref %s:%s in %s", ErrNotFound, ref.Kind, ref.Key, boundary)
		}
		// A ref whose work moved to another company leads nowhere from here.
		it, err := t.holder(row)
		if err != nil {
			return err
		}
		if it == nil {
			return fmt.Errorf("%w: ref %s:%s in %s", ErrNotFound, ref.Kind, ref.Key, boundary)
		}
		out, how = *it, How(row.How)
		return nil
	})
	return
}

func (e *Engine) Events(ctx context.Context, id, audience string, limit int) (out []EventLine, err error) {
	if limit <= 0 {
		limit = 50
	}
	if audience = short(audience); audience == AudienceOperator {
		audience = ""
	}
	out = []EventLine{}
	err = e.read(ctx, func(t *tx) error {
		it, err := t.current(id)
		if err != nil {
			return err
		}
		rows, err := t.WorkTx.Events(it.ID, audience, limit)
		if audience != "" {
			rows = slices.DeleteFunc(rows, unsure)
		}
		for _, r := range rows {
			out = append(out, EventLine{EventID: r.EventID, Item: r.ItemID, At: r.At, What: r.What, How: How(r.How),
				Via: Ref{Kind: r.ViaKind, Key: r.ViaRef}, P: r.P, Audience: r.Audience, Delivery: r.Delivery})
		}
		return err
	})
	return
}

func contains[T comparable](s []T, v T) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func without[T comparable](s []T, v T) []T {
	out := []T{}
	for _, x := range s {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}
