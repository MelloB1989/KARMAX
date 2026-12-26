package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

const (
	retryFirst   = 2 * time.Second
	retryMost    = 5 * time.Minute
	probeOld     = time.Hour
	compareEvery = 24 * time.Hour
	// outage is how long copying must have failed for both sides to be
	// compared once it works again.
	outage    = time.Minute
	copyBatch = 50
	listPage  = 1000
)

// Copier sends state_outbox to GitLoom. Nothing waits for it: every write to
// the record is complete before the copier hears of it, and a crash at any
// point leaves a row that is still pending or already there.
//
// A Copier is used by one goroutine; Run is that goroutine.
type Copier struct {
	e *Engine
	c StateClient

	failures int       // transient failures in a row
	since    time.Time // when they began
	until    time.Time // nothing is sent before this
	compare  time.Time // when to compare next
	// Comparing fails on its own: it needs GitLoom's listing, which can be
	// broken while writes work.
	compareFailures int
	compareSince    time.Time
	old             bool
	why             string // the last error of a Step, for Status
	// kept: this install's row is in GitLoom, as last seen at checked.
	kept, blocked bool
	checked       time.Time
	// marking is the install row this process is writing. It is the same one
	// on every try: an answer can be lost though the write was stored.
	marking marker
}

func NewCopier(e *Engine, c StateClient) *Copier { return &Copier{e: e, c: c} }

// Run copies until ctx ends. When KARMAX_WORK is off it sends what is left
// from when it was on, and returns.
func (c *Copier) Run(ctx context.Context) {
	if c.e.o.Mode == Off {
		if err := c.Flush(ctx); err != nil && ctx.Err() == nil {
			c.e.log.Warn("work: switched off with rows not yet copied to GitLoom", zap.Error(err))
		}
		return
	}
	for ctx.Err() == nil {
		was := c.blocked
		more, err := c.Step(ctx)
		if err != nil && ctx.Err() == nil && !(was && c.blocked) {
			c.e.log.Warn("work: copying to GitLoom", zap.Error(err))
		}
		if more {
			continue
		}
		wait := time.NewTimer(retryFirst)
		if left := c.until.Sub(c.e.o.Now()); left > retryFirst && !c.blocked {
			// A wake-up would only find that it is still too early.
			wait.Reset(min(left, retryMost))
			select {
			case <-ctx.Done():
			case <-wait.C:
			}
		} else {
			select {
			case <-ctx.Done():
			case <-c.e.wake:
			case <-wait.C:
			}
		}
		wait.Stop()
	}
}

// Step compares when that is due, then sends one batch. more reports that
// there may be another batch to send now. A comparison that fails is tried
// again later and does not hold the batch up.
func (c *Copier) Step(ctx context.Context) (more bool, err error) {
	defer func() {
		if err != nil {
			c.why = clip(err.Error(), 300)
		}
		c.report(ctx)
	}()
	now := c.e.o.Now()
	if now.Before(c.until) && !(c.blocked && c.taking()) {
		return false, nil
	}
	if !now.Before(c.compare) {
		compareErr := c.Compare(ctx)
		if errors.Is(compareErr, ErrStateOld) || errors.Is(compareErr, ErrStateConfig) || errors.Is(compareErr, ErrInstall) {
			return false, c.failed(compareErr)
		}
		if compareErr != nil {
			if c.compareFailures == 0 {
				c.compareSince = now
			}
			c.compareFailures++
			c.compare = now.Add(backoff(c.compareFailures))
			if err := c.keep(ctx); err != nil {
				return false, c.failed(err)
			}
			more, _, err = c.batch(ctx, now.UnixMilli())
			if err == nil {
				err = fmt.Errorf("work: comparing with GitLoom, to be tried again: %w", compareErr)
			}
			return more, err
		}
		c.compareFailures, c.compare = 0, now.Add(compareEvery)
	} else if err := c.keep(ctx); err != nil {
		return false, c.failed(err)
	}
	more, _, err = c.batch(ctx, now.UnixMilli())
	return more, err
}

// taking reports that TakeInstall was called.
func (c *Copier) taking() bool {
	var row store.WorkInstallRow
	err := c.e.st.WorkRead(func(t *store.WorkTx) (err error) { row, _, err = t.Install(); return })
	return err == nil && row.Take
}

// Flush sends everything pending now, whatever its retry time, and stops when
// a pass over it gets nothing through.
func (c *Copier) Flush(ctx context.Context) error {
	defer c.report(ctx)
	var pending int
	if err := c.e.st.WorkRead(func(t *store.WorkTx) (err error) { pending, _, _, err = t.StateCounts(); return }); err != nil || pending == 0 {
		return err
	}
	if err := c.keep(ctx); err != nil {
		if errors.Is(err, ErrStateOld) {
			_ = c.failed(err)
		}
		return err
	}
	for {
		more, sent, err := c.batch(ctx, int64(1)<<62)
		if err == nil && c.old {
			err = ErrStateOld
		}
		if sent == 0 || err == nil && !more {
			return err
		}
	}
}

// batch sends one batch. A row that fails while GitLoom is well waits for its
// own retry and holds up nothing; err is then the first such failure.
func (c *Copier) batch(ctx context.Context, due int64) (more bool, sent int, err error) {
	var rows []store.StateRow
	if err := c.e.st.WorkRead(func(t *store.WorkTx) (err error) {
		rows, err = t.StateDue(due, copyBatch)
		return
	}); err != nil {
		return false, 0, err
	}
	for _, r := range rows {
		if err := ctx.Err(); err != nil {
			return false, sent, err
		}
		bad := c.send(ctx, r)
		if bad == nil {
			sent++
			continue
		}
		if errors.Is(bad, ErrStateOld) || errors.Is(bad, ErrStateConfig) || !c.well(ctx) {
			return false, sent, c.failed(bad)
		}
		if err == nil {
			err = bad
		}
	}
	return len(rows) == copyBatch, sent, err
}

// well asks GitLoom for a row it surely has, to tell a row it cannot store
// from an outage.
func (c *Copier) well(ctx context.Context) bool {
	get, ok := c.c.(stateGetter)
	if !ok {
		return false
	}
	_, err := get.Get(ctx, markerKey)
	if err == nil || errors.Is(err, ErrStateMissing) {
		c.old = false
		return true
	}
	return false
}

// failed decides when to try again after GitLoom did not answer as it should.
func (c *Copier) failed(err error) error {
	now := c.e.o.Now()
	if errors.Is(err, ErrStateOld) {
		// It answers, so what failed before is over.
		c.failures, c.compareFailures = 0, 0
		c.old, c.until, c.compare = true, now.Add(probeOld), time.Time{}
		return nil
	}
	if errors.Is(err, ErrStateConfig) {
		c.old = false // only a GitLoom with a state table says this
	}
	if c.blocked = errors.Is(err, ErrInstall); c.blocked {
		// Not an outage, and nothing to try: a person has to decide.
		c.failures, c.old, c.until, c.compare = 0, false, now.Add(checkEvery), time.Time{}
		return err
	}
	if c.failures == 0 {
		c.since = now
	}
	c.failures++
	c.until = now.Add(backoff(c.failures))
	return err
}

func (c *Copier) worked() {
	if c.old || c.failures > 0 && c.e.o.Now().Sub(c.since) >= outage {
		c.compare = time.Time{}
	}
	c.failures, c.old, c.until = 0, false, time.Time{}
}

func backoff(attempts int) time.Duration {
	d := retryFirst
	for i := 1; i < attempts && d < retryMost; i++ {
		d *= 2
	}
	return min(d, retryMost)
}

// send puts one row in GitLoom and settles what its answer means. An error
// means GitLoom did not answer properly; the row's own retry is set.
func (c *Copier) send(ctx context.Context, r store.StateRow) error {
	const tries = 5 // each answers a conflict, a missing row or a refusal
	filtered := false
	for range tries {
		version, err := c.c.Put(ctx, r.Key, r.Version, StatePut{Boundary: r.Boundary, Value: json.RawMessage(r.Value),
			ExpiresAt: r.ExpiresAt, PurgeAfter: r.PurgeAfter})
		var conflict *StateConflict
		var refused *StateRefused
		switch {
		case err == nil:
			c.worked()
			return c.sent(r, version)
		case errors.Is(err, ErrStateOld), errors.Is(err, ErrStateConfig):
			return err // about every row, not this one
		case errors.Is(err, ErrStateMissing), errors.As(err, &conflict) && conflict.Current == nil:
			if r.Version == 0 {
				return c.retry(r, err)
			}
			r.Version = 0 // purged there, or its database was lost
		case conflict != nil:
			c.worked()
			switch got := *conflict.Current; {
			case stampOf(string(got.Value)).writeID == r.WriteID:
				// It arrived, and the answer or this process did not survive.
				return c.sent(r, got.Version)
			case newer(string(got.Value), r.Value):
				return c.adoptOver(r, got)
			default:
				r.Version = got.Version
			}
		case errors.As(err, &refused):
			c.worked()
			if clean := c.filterJSON(r.Value); !filtered && clean != r.Value {
				filtered, r.Value = true, clean
				continue
			}
			return c.quarantine(r, refused.Error())
		default:
			return c.retry(r, err)
		}
	}
	return c.retry(r, errors.New("work: the row keeps changing in GitLoom"))
}

// settle changes the outbox row for r unless a newer revision replaced it,
// which keeps its place in the queue and only learns GitLoom's version.
func (c *Copier) settle(r store.StateRow, fn func(*store.StateRow)) error {
	return c.e.st.WorkTx(func(t *store.WorkTx) error {
		now, ok, err := t.State(r.Key)
		if err != nil || !ok {
			return err
		}
		if now.WriteID == r.WriteID {
			fn(&now)
		} else {
			now.Version = r.Version
		}
		_, err = t.SettleState(now, r.WriteID)
		return err
	})
}

func (c *Copier) sent(r store.StateRow, version int64) error {
	r.Version = version
	return c.settle(r, func(now *store.StateRow) {
		now.Status, now.Version, now.Value = store.StateSent, version, r.Value
		now.Attempts, now.NextAt, now.Failing, now.Reason = 0, 0, 0, ""
	})
}

func (c *Copier) quarantine(r store.StateRow, why string) error {
	c.e.log.Error("work: GitLoom refused a row for good", zap.String("key", r.Key), zap.String("reason", why))
	return c.settle(r, func(now *store.StateRow) {
		now.Status, now.Reason, now.Version, now.Failing = store.StateQuarantined, why, r.Version, 0
	})
}

func (c *Copier) retry(r store.StateRow, cause error) error {
	at := c.e.o.Now()
	if err := c.settle(r, func(now *store.StateRow) {
		now.Attempts++
		now.Version, now.Reason, now.NextAt = r.Version, clip(cause.Error(), 300), at.Add(backoff(now.Attempts)).UnixMilli()
		if now.Failing == 0 {
			now.Failing = at.UnixMilli()
		}
	}); err != nil {
		return err
	}
	return cause
}

// filterJSON masks secrets in every string of a value, so it stays JSON.
func (c *Copier) filterJSON(value string) string {
	var v any
	d := json.NewDecoder(strings.NewReader(value))
	d.UseNumber()
	if d.Decode(&v) != nil {
		return value
	}
	changed := false
	var walk func(any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case string:
			f := c.e.o.Filter(v)
			changed = changed || f != v
			return f
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
		case map[string]any:
			for k := range v {
				v[k] = walk(v[k])
			}
		}
		return v
	}
	v = walk(v)
	if b, err := json.Marshal(v); err == nil && changed {
		return string(b)
	}
	return value
}

// stamp says which of two copies of a row is the later one.
type stamp struct {
	rev     int64
	writeID string
}

func stampOf(value string) stamp {
	var v struct {
		Rev     int64  `json:"rev"`
		WriteID string `json:"write_id"`
	}
	_ = json.Unmarshal([]byte(value), &v)
	return stamp{v.Rev, v.WriteID}
}

// newer: the higher rev, then the later write. A write id starts with the time
// it was made on KARMAX's own clock, so the ids themselves compare.
func newer(a, b string) bool {
	x, y := stampOf(a), stampOf(b)
	if x.rev != y.rev {
		return x.rev > y.rev
	}
	return x.writeID > y.writeID
}

// Compare makes both sides agree: after a restart, an outage, a restored
// backup on either side, or a lost database.
func (c *Copier) Compare(ctx context.Context) error {
	remote := map[string]StateRemote{}
	for after := ""; ; {
		rows, next, err := c.c.List(ctx, "", after, listPage)
		if err != nil {
			return err
		}
		for _, r := range rows {
			remote[r.Key] = r
		}
		if next == "" || next == after {
			break
		}
		after = next
	}
	c.worked()
	if err := c.keep(ctx); err != nil {
		return err
	}
	now := c.e.o.Now().UnixMilli()
	var split [][2]string

	seen := map[string]bool{}
	for after := ""; ; {
		var rows []store.StateRow
		if err := c.e.st.WorkRead(func(t *store.WorkTx) (err error) {
			rows, err = t.StateRows(after, copyBatch*4)
			return
		}); err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			after, seen[r.Key] = r.Key, true
			got, ok := remote[r.Key]
			var err error
			if ok && strings.Contains(r.Key, "/ref/") {
				if two, is := twoItems(r.Value, string(got.Value)); is {
					split = append(split, two)
				}
			}
			switch {
			case r.Key == markerKey:
			case r.Status == store.StateQuarantined:
			case !ok:
				// GitLoom does not list an expired row, and purges when told.
				hidden := r.ExpiresAt > 0 && r.ExpiresAt <= now || r.PurgeAfter > 0 && r.PurgeAfter <= now
				if r.Status == store.StateSent && !hidden {
					err = c.again(r, 0)
				}
			case stampOf(string(got.Value)).writeID == r.WriteID:
				if r.Status != store.StateSent || r.Version != got.Version {
					err = c.sent(r, got.Version)
				}
			case newer(string(got.Value), r.Value):
				err = c.adoptOver(r, got)
			case r.Status == store.StateSent || r.Version != got.Version:
				err = c.again(r, got.Version)
			}
			if err != nil {
				return err
			}
		}
	}
	// What only GitLoom has was lost here. Refs go first, so that an item is
	// never here without the refs that lead to it.
	var lost []StateRemote
	for k, r := range remote {
		if !seen[k] && k != markerKey && (r.PurgeAfter == 0 || r.PurgeAfter > now) {
			lost = append(lost, r)
		}
	}
	sort.Slice(lost, func(i, j int) bool {
		ri, rj := strings.Contains(lost[i].Key, "/ref/"), strings.Contains(lost[j].Key, "/ref/")
		if ri != rj {
			return ri
		}
		return lost[i].Key < lost[j].Key
	})
	for _, r := range lost {
		if _, err := c.adopt(r); err != nil {
			return err
		}
	}
	return c.e.mend(ctx, split)
}

// twoItems are the items two copies of a ref lead to, if they are not the same
// and both copies are facts.
func twoItems(ours, theirs string) (two [2]string, is bool) {
	var a, b refValue
	if json.Unmarshal([]byte(ours), &a) != nil || json.Unmarshal([]byte(theirs), &b) != nil {
		return two, false
	}
	return [2]string{a.Item, b.Item}, a.Item != b.Item && a.How != Judged && b.How != Judged
}

// mend joins the live items that both sides had for one ref, which happens
// when each was written without the other: a record taken over from another
// install, or a database back from a backup.
func (e *Engine) mend(ctx context.Context, split [][2]string) error {
	for _, two := range split {
		if err := e.change(ctx, func(t *tx) error {
			a, err := t.current(two[0])
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			b, err := t.current(two[1])
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if a.ID == b.ID || a.Boundary != b.Boundary || !a.Status.Live() || !b.Status.Live() ||
				t.apart(a, b) {
				return nil
			}
			refs, err := t.refsOf(a)
			if err != nil {
				return err
			}
			if other, err := t.differs(refs, b); err != nil || other {
				return err
			}
			if b.CreatedAt < a.CreatedAt || b.CreatedAt == a.CreatedAt && b.ID < a.ID {
				a, b = b, a
			}
			return t.join(b, a)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (t *tx) refsOf(it *Item) ([]Ref, error) {
	rows, err := t.RefsOf(it.ID)
	var out []Ref
	for _, r := range rows {
		out = append(out, Ref{Kind: r.Kind, Key: r.Ref})
	}
	return out, err
}

// again queues a row GitLoom has lost or has an older copy of.
func (c *Copier) again(r store.StateRow, version int64) error {
	r.Version = version
	return c.settle(r, func(now *store.StateRow) {
		now.Status, now.Version, now.NextAt = store.StatePending, version, 0
	})
}

// adoptOver takes GitLoom's later copy in place of ours. When this KARMAX
// cannot read it, neither side may overwrite the other, so ours is set aside.
func (c *Copier) adoptOver(ours store.StateRow, got StateRemote) error {
	readable, err := c.adopt(got)
	if err != nil || readable {
		return err
	}
	return c.quarantine(ours, "GitLoom has a later copy that this KARMAX cannot read")
}

// adopt takes GitLoom's copy of a row into KARMAX's tables, unless ours has
// become the later one meanwhile. A row that cannot be read is left alone.
func (c *Copier) adopt(r StateRemote) (readable bool, err error) {
	value := string(r.Value)
	st := stampOf(value)
	parts := strings.SplitN(r.Key, "/", 4)
	if st.rev == 0 || st.writeID == "" || len(parts) < 3 {
		return false, nil
	}
	err = c.e.st.WorkTx(func(t *store.WorkTx) error {
		ours, ok, err := t.State(r.Key)
		if err != nil {
			return err
		}
		if ok && !newer(value, ours.Value) {
			return nil
		}
		if err := c.e.adoptRow(t, parts, value); err != nil {
			return err
		}
		row := store.StateRow{Key: r.Key, Boundary: parts[0], Rev: st.rev, Value: value, WriteID: st.writeID,
			WrittenAt: c.e.o.Now().UnixMilli(), ExpiresAt: r.ExpiresAt, PurgeAfter: r.PurgeAfter, Version: r.Version, Status: store.StateSent}
		if !ok {
			return t.PutState(row)
		}
		if settled, err := t.SettleState(row, ours.WriteID); err != nil || settled {
			return err
		}
		return store.ErrWorkRace
	})
	var bad *json.SyntaxError
	var typ *json.UnmarshalTypeError
	if errors.As(err, &bad) || errors.As(err, &typ) || errors.Is(err, errOdd) {
		c.e.log.Warn("work: GitLoom has a row that cannot be read back", zap.String("key", r.Key), zap.Error(err))
		return false, nil
	}
	return true, err
}

var errOdd = errors.New("work: the value does not match its key")

func (e *Engine) adoptRow(t *store.WorkTx, key []string, value string) error {
	boundary, kind, id := key[0], key[1], key[2]
	switch kind {
	case "item":
		var it Item
		if err := json.Unmarshal([]byte(value), &it); err != nil {
			return err
		}
		if it.ID != id || it.Boundary != boundary {
			return errOdd
		}
		old, _, err := t.Item(id)
		if err != nil {
			return err
		}
		if !it.Arrival.empty() {
			// Events are not copied, so this is all that says where it came from.
			if err := e.newTx(t).saw(place{Arrival: &it.Arrival}, boundary); err != nil {
				return err
			}
		}
		return t.PutItem(it.row(value), old.Rev)
	case "note":
		var n Note
		if err := json.Unmarshal([]byte(value), &n); err != nil {
			return err
		}
		if n.ID != id || n.Boundary != boundary {
			return errOdd
		}
		old, _, err := t.Note(id)
		if err != nil {
			return err
		}
		return t.PutNote(store.WorkNoteRow{ID: id, Boundary: boundary, Audience: n.Audience, ItemID: n.Item, EventID: n.Event,
			Rev: n.Rev, CreatedAt: n.CreatedAt, ExpiresAt: n.ExpiresAt, Doc: value}, old.Rev)
	case "ref":
		var v refValue
		if err := json.Unmarshal([]byte(value), &v); err != nil {
			return err
		}
		if v.Kind != id || len(key) != 4 || hashOf(v.Key) != key[3] {
			return errOdd
		}
		old, _, err := t.Ref(boundary, v.Kind, key[3])
		if err != nil {
			return err
		}
		return t.PutRef(store.WorkRefRow{Boundary: boundary, Kind: v.Kind, Hash: key[3], Ref: v.Key, ItemID: v.Item,
			How: string(v.How), EventID: v.Event, Rev: v.Rev}, old.Rev)
	case "session":
		var v sessionValue
		if err := json.Unmarshal([]byte(value), &v); err != nil {
			return err
		}
		if hashOf(v.Beat.Session) != id {
			return errOdd
		}
		old, ok, err := t.Session(v.Beat.Session)
		if err != nil || ok && old.Rev >= v.Rev {
			return err // it has moved to another boundary since
		}
		return t.PutSession(store.WorkSessionRow{ID: v.Beat.Session, Boundary: boundary, Rev: v.Rev, SeenAt: v.SeenAt, Doc: value}, old.Rev)
	case "map":
		var v mapValue
		if err := json.Unmarshal([]byte(value), &v); err != nil {
			return err
		}
		if boundary != mapBoundary || hashOf(v.Ref) != id {
			return errOdd
		}
		old, _, err := t.Mapped(id)
		if err != nil {
			return err
		}
		// Rows here that only record an unmapped ref have no copy, and their
		// revisions say nothing about the map.
		return t.PutMapped(store.WorkMapRow{Hash: id, Ref: v.Ref, Boundary: v.Boundary, Island: v.Island,
			Rev: max(v.Rev, old.Rev+1), SeenAt: e.o.Now().Unix(), Unsettled: true}, old.Rev)
	}
	return nil
}

// report puts the copy's condition where Status can read it without a
// database.
func (c *Copier) report(ctx context.Context) {
	var pending, refused int
	var failing int64
	var rows []store.StateRow
	err := c.e.st.WorkRead(func(t *store.WorkTx) (err error) {
		if pending, refused, failing, err = t.StateCounts(); err == nil && refused > 0 {
			rows, err = t.StateQuarantine(20)
		}
		return
	})
	if err != nil {
		return
	}
	var names []string
	for _, r := range rows {
		names = append(names, fmt.Sprintf("%s: %s", r.Key, r.Reason))
	}
	if c.old {
		failing = 0 // rows marked in an earlier outage wait for the upgrade now
	}
	// A comparison that fails holds up every row without marking one.
	if since := c.since.UnixMilli(); c.failures > 0 && (failing == 0 || since < failing) {
		failing = since
	}
	if since := c.compareSince.UnixMilli(); c.compareFailures > 0 && (failing == 0 || since < failing) {
		failing = since
	}
	if failing == 0 {
		c.why = ""
	}
	c.e.mu.Lock()
	defer c.e.mu.Unlock()
	c.e.status.StuckWhy = c.why
	c.e.status.ComparePending = c.compare.IsZero() || c.compareFailures > 0
	c.e.status.Pending, c.e.status.Quarantined, c.e.status.StuckSince = pending, refused, failing/1000
	c.e.status.Quarantine, c.e.status.CopyWaits = names, c.old
}
