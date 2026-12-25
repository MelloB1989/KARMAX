package work

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// onItem changes the item that now stands for id and returns it as stored.
func (e *Engine) onItem(ctx context.Context, id string, out *Item, fn func(*tx, *Item) error) error {
	return e.change(ctx, func(t *tx) error {
		it, err := t.current(id)
		if err != nil {
			return err
		}
		if err := fn(t, it); err != nil {
			return err
		}
		if err := t.flush(); err != nil {
			return err
		}
		t.dirty = nil
		*out = *it
		return nil
	})
}

func (o Owner) is(by Actor) bool {
	if o.Kind == "" || o.Kind != by.Kind {
		return false
	}
	// The operator is one person however many terminals they have, and an
	// item handed to a kind of owner waits for any session of it.
	return o.Kind == Operator || len(o.Sessions) == 0 || contains(o.Sessions, short(by.Session))
}

func checkActor(by Actor) error {
	switch by.Kind {
	case Operator:
		return nil
	case Orchestrator, Loop, Task, Fleet:
		if strings.TrimSpace(by.Session) != "" {
			return nil
		}
		return fmt.Errorf("%w: a %s needs a session", ErrInvalid, by.Kind)
	}
	return fmt.Errorf("%w: actor kind %q", ErrInvalid, by.Kind)
}

// authorise lets the owner act, anyone when there is none, the operator
// always, and others only with a reason, which is kept.
func (t *tx) authorise(it *Item, by Actor) error {
	if err := checkActor(by); err != nil {
		return err
	}
	if by.Epoch != 0 && by.Epoch != it.Epoch && !it.moved(by) {
		return fmt.Errorf("%w: %s is at epoch %d, not %d", ErrStale, it.ID, it.Epoch, by.Epoch)
	}
	if !t.e.o.Claims || by.Kind == Operator || it.Owner.Kind == "" || !it.Status.Live() || it.Owner.is(by) {
		return nil
	}
	reason := clip(t.e.o.Filter(by.Reason), 150)
	if reason == "" {
		return fmt.Errorf("%w: %s has %s", ErrOwned, it.Owner.Kind, it.ID)
	}
	return t.AddEvent(store.WorkEventRow{EventID: newID("noted_", t.now), ItemID: it.ID, Boundary: it.Boundary,
		Audience: AudienceOperator, At: t.now.Unix(), Placed: t.now.UnixMilli(),
		What: string(by.Kind) + " acted without owning it: " + reason, How: string(Noted), Delivery: DeliveryDelivered})
}

// Names reports whether by is one of the sessions the owner is written down as.
// An item handed to a kind of owner names nobody until one of them claims it.
func (o Owner) Names(by Actor) bool {
	return by.Session != "" && o.Kind == by.Kind && contains(o.Sessions, short(by.Session))
}

// own makes by the owner. The epoch rises because the owner changes.
func (t *tx) own(it *Item, by Actor, how Taking, lease time.Duration) {
	it.Owner = Owner{Kind: by.Kind, Sessions: []string{}, Since: t.now.Unix(), LeaseUntil: t.now.Add(lease).Unix(), Taken: how}
	if s := short(by.Session); s != "" {
		it.Owner.Sessions = []string{s}
	}
	it.Epoch++
	it.Told = false
	it.Lapsed = nil
	t.touch(it)
}

// moved reports that by owns the item since a join moved them to it, and
// names the epoch they had before.
func (it *Item) moved(by Actor) bool {
	for _, m := range it.OwnerMoves {
		if !m.Lost() && m.Epoch == by.Epoch && m.Now == it.Epoch && it.Owner.is(by) {
			return true
		}
	}
	return false
}

// maxMoves bounds each half of OwnerMoves: the owners who lost their work, and
// the epochs that led to the one there is.
const maxMoves = 20

// standing keeps the moves that still mean something: a moved owner's only
// while they are the owner. The two halves do not push each other out: a full list of
// owners to tell must not end the epoch somebody works under.
func (it *Item) standing() {
	var lost, led []OwnerMove
	for _, m := range it.OwnerMoves {
		switch {
		case m.Lost():
			lost = append(lost, m)
		case m.Now == it.Epoch && it.Owner.Kind != "":
			// Of the same epoch and sessions, once is enough.
			led = slices.DeleteFunc(led, func(o OwnerMove) bool {
				return o.Epoch == m.Epoch && slices.Equal(o.Owner.Sessions, m.Owner.Sessions)
			})
			led = append(led, m)
		}
	}
	it.OwnerMoves = append(it.fewer(lost, maxMoves), tail(led, maxMoves)...)
}

// fewer drops the oldest until n are left, those who know first. Who lost the
// work is still counted.
func (it *Item) fewer(moves []OwnerMove, n int) []OwnerMove {
	for len(moves) > n {
		i := max(slices.IndexFunc(moves, func(m OwnerMove) bool { return m.Lost() && m.Told }), 0)
		if m := moves[i]; m.Lost() {
			it.Earlier.add(EarlierOwners{Count: 1, From: m.At, To: m.At})
		}
		moves = slices.Delete(moves, i, i+1)
	}
	return moves
}

// ownerless: the owner died and nobody has been told or has taken over.
func (it *Item) ownerless() bool {
	return it.Status.Live() && it.Owner.Kind == "" && it.DeadOwners > 0 && !it.Told
}

func (it *Item) displaced() bool {
	for _, m := range it.OwnerMoves {
		if m.Lost() && !m.Told {
			return true
		}
	}
	return false
}

// joinOwners settles who has the work once from is part of into. into's owner
// keeps it, unless only from has one or from's is the operator, whom no
// machine beats. Both sides are remembered: one loses the work and goes on
// working until told, the other holds an epoch of an item that is gone.
func (t *tx) joinOwners(into, from *Item, as string) {
	// A dead turn's owner was only to be heard of through the ownerless item.
	// Once the work has an owner, or from is gone without its death carried
	// over, the loss goes on record, and the sweep names the owner.
	if from.Lapsed != nil {
		if from.ownerless() && into.Owner.Kind == "" && into.Lapsed == nil {
			into.Lapsed = from.Lapsed
		} else {
			into.OwnerMoves = append(into.OwnerMoves, *from.Lapsed)
		}
		from.Lapsed = nil
	}
	defer func() {
		if into.Lapsed != nil && into.Owner.Kind != "" {
			into.OwnerMoves, into.Lapsed = append(into.OwnerMoves, *into.Lapsed), nil
		}
		// An owner who lost part of the work, and has not been told, has all of
		// it again: the epoch they lost leads to the one there is.
		var led []OwnerMove
		for i, m := range into.OwnerMoves {
			if m.Lost() && !m.Told && into.Owner.Kind == m.Owner.Kind &&
				slices.ContainsFunc(m.Owner.Sessions, func(s string) bool { return contains(into.Owner.Sessions, s) }) {
				for _, b := range m.Before {
					led = append(led, OwnerMove{Item: m.Item, Owner: m.Owner, Epoch: b, Now: into.Epoch, At: m.At})
				}
				into.OwnerMoves[i].Now, into.OwnerMoves[i].Before = into.Epoch, nil
			}
		}
		into.OwnerMoves = append(into.OwnerMoves, led...)
	}()
	for _, m := range from.OwnerMoves {
		if m.Lost() {
			into.OwnerMoves = append(into.OwnerMoves, m)
		}
	}
	into.Earlier.add(from.Earlier)
	if from.ownerless() && into.Owner.Kind == "" {
		// Its owner died, and somebody still has to hear of it.
		into.DeadOwners, into.DeadTurns = max(into.DeadOwners, from.DeadOwners), max(into.DeadTurns, from.DeadTurns)
		into.Told = false
	}
	if from.Owner.Kind == "" || !from.Status.Live() {
		return
	}
	entry := func(item string, o Owner, epoch, now int64) OwnerMove {
		o.Sessions = append([]string{}, tail(o.Sessions, 3)...)
		return OwnerMove{Item: item, Owner: o, Epoch: epoch, Now: now, At: t.now.Unix()}
	}
	// lost records that it lost the work, with the epochs that led to the one it had.
	lost := func(it *Item, item string) OwnerMove {
		m := entry(item, it.Owner, it.Epoch, 0)
		for _, l := range it.OwnerMoves {
			if !l.Lost() && l.Now == it.Epoch {
				m.Before = append(m.Before, l.Epoch)
			}
		}
		return m
	}
	same := into.Owner.Kind == from.Owner.Kind && (into.Owner.Kind == Operator || len(into.Owner.Sessions) == 0 || len(from.Owner.Sessions) == 0)
	for _, s := range from.Owner.Sessions {
		same = same || into.Owner.Kind == from.Owner.Kind && contains(into.Owner.Sessions, s)
	}
	switch {
	case same:
		for _, s := range from.Owner.Sessions {
			if !contains(into.Owner.Sessions, s) {
				into.Owner.Sessions = append(into.Owner.Sessions, s)
			}
		}
		into.Owner.LeaseUntil = max(into.Owner.LeaseUntil, from.Owner.LeaseUntil)
		into.Owner.Held = into.Owner.Held && from.Owner.Held
	case into.Owner.Kind == "" || from.Owner.Kind == Operator:
		if into.Owner.Kind != "" {
			into.OwnerMoves = append(into.OwnerMoves, lost(into, into.ID))
		}
		into.Owner = from.Owner
		into.Owner.Sessions = append([]string{}, from.Owner.Sessions...)
		into.Epoch = max(into.Epoch, from.Epoch) + 1
		into.DeadOwners = 0
		if into.Status == Open {
			into.Status = Active
		}
	default:
		into.OwnerMoves = append(into.OwnerMoves, lost(from, as))
		return
	}
	// The epochs that led to from lead to into now.
	for _, m := range from.OwnerMoves {
		if !m.Lost() && m.Now == from.Epoch {
			m.Now = into.Epoch
			into.OwnerMoves = append(into.OwnerMoves, m)
		}
	}
	if from.Epoch != into.Epoch {
		into.OwnerMoves = append(into.OwnerMoves, entry(as, from.Owner, from.Epoch, into.Epoch))
	}
}

// closes refuses to close a fault that a check opened, except to that check.
func (e *Engine) closes(it *Item) error {
	if it.checked() && it.GoneWhen.Check != e.checker {
		return fmt.Errorf("%w: %s is open until %q finds it gone", ErrChecker, it.ID, it.GoneWhen.Check)
	}
	return nil
}

func (e *Engine) Claim(ctx context.Context, c Claim) (out Claimed, err error) {
	if err = checkActor(c.By); err != nil {
		return
	}
	switch c.Taken {
	case "":
		c.Taken = Taken
	case Taken, Inferred:
	default:
		return out, fmt.Errorf("%w: taken %q", ErrInvalid, c.Taken)
	}
	if c.Lease <= 0 {
		c.Lease = Lease(c.By.Kind)
	}
	c.Lease = min(c.Lease, maxLease)
	err = e.onItem(ctx, c.Item, &out.Item, func(t *tx, it *Item) error {
		out.Won, out.Previous = false, nil
		if !it.Status.Live() {
			return fmt.Errorf("%w: %s is %s", ErrState, it.ID, it.Status)
		}
		if it.Owner.is(c.By) {
			// A renewal: same owner, same epoch.
			out.Won = true
			t.renew(it, c.Lease)
			it.Owner.Held = false
			if c.Taken == Taken {
				it.Owner.Taken = Taken
			}
			if s := short(c.By.Session); s != "" && !contains(it.Owner.Sessions, s) {
				it.Owner.Sessions = append(it.Owner.Sessions, s)
			}
			t.touch(it)
			return t.work(it, c.By)
		}
		if c.By.Epoch != 0 && c.By.Epoch != it.Epoch {
			return nil
		}
		if prev := it.Owner; prev.Kind != "" {
			// A lease that ran out does not free the item: its owner may be
			// alive, on a machine that slept. Only Sweep can tell.
			if c.By.Kind != Operator {
				return nil
			}
			out.Previous = &prev
		}
		out.Won = true
		t.own(it, c.By, c.Taken, c.Lease)
		return t.work(it, c.By)
	})
	return
}

// renew moves the end of the owner's lease, never back, and never further than
// maxLease from now even if the clock was ahead when it was set.
func (t *tx) renew(it *Item, lease time.Duration) {
	it.Owner.LeaseUntil = min(max(it.Owner.LeaseUntil, t.now.Add(lease).Unix()), t.now.Add(maxLease).Unix())
	t.touch(it)
}

// work marks a claimed item as being worked on. One that waits for something
// still waits, unless it was stopped because its owners kept dying.
func (t *tx) work(it *Item, by Actor) error {
	if by.Kind == Operator || it.DeadOwners >= maxDeadOwners {
		if it.DeadOwners >= maxDeadOwners {
			it.WaitingFor = ""
			if err := t.move(it, Active); err != nil {
				return err
			}
		}
		it.DeadOwners = 0
	}
	if it.Status == Open {
		return t.move(it, Active)
	}
	return nil
}

func (e *Engine) Release(ctx context.Context, item string, by, to Actor) (out Item, err error) {
	if to.Kind != "" && to.Kind != Orchestrator {
		if err = checkActor(to); err != nil {
			return
		}
	}
	err = e.onItem(ctx, item, &out, func(t *tx, it *Item) error {
		if !it.Status.Live() {
			return fmt.Errorf("%w: %s is %s", ErrState, it.ID, it.Status)
		}
		if err := t.authorise(it, by); err != nil {
			return err
		}
		// A reason lets others help; it does not let them take the item.
		if t.e.o.Claims && by.Kind != Operator && it.Owner.Kind != "" && !it.Owner.is(by) {
			return fmt.Errorf("%w: only %s or the operator can give %s away", ErrOwned, it.Owner.Kind, it.ID)
		}
		it.DeadOwners = 0
		if to.Kind == "" {
			return t.letGo(it)
		}
		if it.Owner.is(to) {
			return nil
		}
		t.own(it, to, Taken, Lease(to.Kind))
		return t.work(it, to)
	})
	return
}

// letGo leaves an item with nobody.
func (t *tx) letGo(it *Item) error {
	if it.Owner.Kind == "" {
		return nil
	}
	it.Owner, it.Epoch = Owner{}, it.Epoch+1
	t.touch(it)
	if it.Status == Active {
		return t.move(it, Open)
	}
	return nil
}

func (e *Engine) Update(ctx context.Context, item string, by Actor, ch Change) (out Item, err error) {
	err = e.onItem(ctx, item, &out, func(t *tx, it *Item) error {
		// Watching is not acting, so it needs no ownership.
		acts := ch.Status != nil || ch.WaitingFor != nil || ch.NextStep != nil || ch.Summary != nil || ch.Severity != nil || ch.Help != nil
		if acts {
			if err := t.authorise(it, by); err != nil {
				return err
			}
		} else if err := checkActor(by); err != nil {
			return err
		}
		for _, f := range []struct{ to, from *string }{{&it.WaitingFor, ch.WaitingFor}, {&it.NextStep, ch.NextStep},
			{&it.Summary, ch.Summary}, {&it.Severity, ch.Severity}} {
			if f.from != nil {
				*f.to = *f.from
			}
		}
		if ch.Status != nil {
			switch *ch.Status {
			case Blocked:
				if strings.TrimSpace(it.WaitingFor) == "" {
					return fmt.Errorf("%w: say what it is waiting for", ErrInvalid)
				}
				if it.Status == Open {
					return fmt.Errorf("%w: %s has no owner to wait; claim it first", ErrState, it.ID)
				}
			case Active:
				if it.Owner.Kind == "" {
					return fmt.Errorf("%w: %s has no owner; claim it instead", ErrState, it.ID)
				}
				it.WaitingFor = ""
			default:
				return fmt.Errorf("%w: status %q; use finish, drop or release", ErrInvalid, *ch.Status)
			}
			if err := t.move(it, *ch.Status); err != nil {
				return err
			}
		}
		if ch.WaitingFor != nil && it.Status == Blocked && strings.TrimSpace(it.WaitingFor) == "" {
			return fmt.Errorf("%w: %s is blocked; say what it is waiting for, or make it active", ErrInvalid, it.ID)
		}
		if w := short(ch.Watch); w != "" && !contains(it.Watching, w) {
			it.Watching = append(it.Watching, w)
		}
		if h := ch.Help; h != nil && h.Session != "" {
			keep, session := []Helper{}, short(h.Session)
			for _, x := range it.Helpers {
				if x.Session != session {
					keep = append(keep, x)
				}
			}
			it.Helpers = append(keep, Helper{Session: session, Role: clip(h.Role, 60)})
		}
		if acts && it.Owner.is(by) {
			it.DeadOwners = 0
			t.renew(it, Lease(by.Kind))
		}
		t.touch(it)
		return nil
	})
	return
}

// gone reports whether an alarm or fault has stayed away as long as it must.
func (t *tx) gone(it *Item, f Finish) error {
	g := it.GoneWhen
	if it.Kind == KindWork {
		return nil
	}
	switch {
	case g.Check != "" && !f.CheckPassed:
		return fmt.Errorf("%w: %s needs its check %q to pass", ErrNotGone, it.ID, g.Check)
	case g.Successes > f.Successes:
		return fmt.Errorf("%w: %s needs %d good runs and has %d", ErrNotGone, it.ID, g.Successes, f.Successes)
	case t.now.Unix()-it.LastEvent.At < g.QuietS:
		return fmt.Errorf("%w: %s must be quiet for %ds", ErrNotGone, it.ID, g.QuietS)
	}
	return nil
}

func (e *Engine) Finish(ctx context.Context, f Finish) (out Item, err error) {
	if strings.TrimSpace(f.Outcome) == "" {
		return out, fmt.Errorf("%w: finishing needs an outcome", ErrInvalid)
	}
	err = e.onItem(ctx, f.Item, &out, func(t *tx, it *Item) error {
		if f.Fact {
			if !it.Status.Live() {
				return nil // a second system said so too
			}
		} else if err := t.authorise(it, f.By); err != nil {
			return err
		}
		if !it.Status.Live() {
			return fmt.Errorf("%w: %s is already %s", ErrState, it.ID, it.Status)
		}
		if err := e.closes(it); err != nil {
			return err
		}
		if err := t.gone(it, f); err != nil {
			return err
		}
		it.Outcome, it.ClosedBy, it.WaitingFor, it.DeadOwners = f.Outcome, "", "", 0
		return t.move(it, Done)
	})
	return
}

func (e *Engine) Drop(ctx context.Context, item string, by Actor, reason string) (out Item, err error) {
	if strings.TrimSpace(reason) == "" {
		return out, fmt.Errorf("%w: dropping needs a reason", ErrInvalid)
	}
	err = e.onItem(ctx, item, &out, func(t *tx, it *Item) error {
		if err := t.authorise(it, by); err != nil {
			return err
		}
		if it.Status == Dropped {
			return fmt.Errorf("%w: %s is already dropped", ErrState, it.ID)
		}
		if it.Status.Live() {
			// Its check may, when what failed is no longer there. It comes back
			// the next time it is seen: only Dismiss keeps it away.
			if err := e.closes(it); err != nil {
				return err
			}
			if it.checked() && by.Kind == Operator {
				return fmt.Errorf("%w: %q does not speak for the operator", ErrChecker, e.checker)
			}
		}
		if it.Status.Live() {
			it.Outcome = reason
		}
		it.WaitingFor = ""
		return t.move(it, Dropped)
	})
	return
}

// checked: only its check says when this fault is over.
func (it *Item) checked() bool { return it.Kind == KindFault && it.GoneWhen.Check != "" }

func (e *Engine) Dismiss(ctx context.Context, item, seen, reason string) (out Item, err error) {
	if reason = clip(e.o.Filter(strings.TrimSpace(reason)), 300); reason == "" {
		return out, fmt.Errorf("%w: dismissing needs a reason", ErrInvalid)
	}
	if e.checker != "" {
		return out, fmt.Errorf("%w: %q cannot dismiss what it finds", ErrChecker, e.checker)
	}
	err = e.onItem(ctx, item, &out, func(t *tx, it *Item) error {
		if !it.checked() {
			return fmt.Errorf("%w: %s is not a fault with a check; drop it instead", ErrInvalid, it.ID)
		}
		if !it.Status.Live() {
			return fmt.Errorf("%w: %s is %s", ErrState, it.ID, it.Status)
		}
		if Worse(it.Severity, seen) {
			return fmt.Errorf("%w: %s is worse than when the operator was asked: %s, not %q", ErrState, it.ID, it.Severity, seen)
		}
		if o := it.Owner; o.Kind != "" && o.Kind != Operator {
			// Whoever works on it has to be told to stop.
			it.OwnerMoves = append(it.OwnerMoves, OwnerMove{Item: it.ID, Owner: o, Epoch: it.Epoch, At: t.now.Unix()})
		}
		it.Dismissed = &Dismissal{At: t.now.Unix(), Severity: it.Severity, Reason: reason}
		it.Outcome, it.ClosedBy, it.WaitingFor, it.DeadOwners = reason, "", "", 0
		it.Owner, it.Epoch = Owner{Kind: Operator, Since: t.now.Unix(), Sessions: []string{}, Taken: Taken}, it.Epoch+1
		return t.move(it, Dropped)
	})
	return
}

// back reports whether an event brings a dismissed fault back.
func (d *Dismissal) back(at int64, severity string) bool {
	return at-d.At >= int64(dismissedFor/time.Second) || Worse(severity, d.Severity)
}

// ── sessions ────────────────────────────────────────────────────────────────

// Session rows are written at most this often while nothing changes, and
// leases renewed at most once a minute, so a busy session does not keep the
// copier busy too.
const (
	sessionEvery = 5 * time.Minute
	renewEvery   = time.Minute
)

func (e *Engine) Heartbeat(ctx context.Context, b Beat) (out Session, err error) {
	if b.Session = short(b.Session); b.Session == "" {
		return out, fmt.Errorf("%w: a heartbeat needs a session", ErrInvalid)
	}
	by := Actor{Kind: b.Kind, Session: b.Session}
	if err = checkActor(by); err != nil {
		return
	}
	err = e.change(ctx, func(t *tx) error {
		b := b
		if b.Boundary == "" {
			p := place{Directory: DirKey(b.Directory), Remote: RemoteOwner(b.Remote)}
			if at, err := t.sessionPlace(p.Directory, p.Remote); err == nil {
				b.Boundary = at
				if err := t.saw(p, at); err != nil {
					return err
				}
			} else if !isRule(err) {
				return err
			} else {
				b.Boundary = islandOf("session:" + b.Session)
			}
		} else if !IsIsland(b.Boundary) {
			if err := checkBoundary(b.Boundary); err != nil {
				return err
			}
		}
		b.Directory, b.Remote, b.Branch, b.Head = clipText(b.Directory, 1000), clipText(b.Remote, 500), clipText(b.Branch, 300), clipText(b.Head, 100)
		out = Session{Beat: b, Items: []string{}, SeenAt: t.now.Unix()}
		rows, err := t.Items(store.WorkItemFilter{OwnerKind: string(b.Kind), Statuses: liveNames})
		if err != nil {
			return err
		}
		for _, row := range rows {
			it, err := t.item(row.ID)
			if err != nil {
				return err
			}
			if b.Kind != Operator && !contains(it.Owner.Sessions, b.Session) {
				continue
			}
			out.Items = append(out.Items, it.ID)
			until := t.now.Add(Lease(b.Kind)).Unix()
			if !b.Ended && !it.Owner.Held && until-it.Owner.LeaseUntil >= int64(renewEvery/time.Second) {
				it.Owner.LeaseUntil = until
				t.touch(it)
			}
		}
		out.Items = tail(out.Items, 200) // a state row holds no more
		return t.putSession(out)
	})
	return
}

type sessionValue struct {
	V       int    `json:"v"`
	Rev     int64  `json:"rev"`
	WriteID string `json:"write_id"`
	Session
}

func (t *tx) putSession(s Session) error {
	row, ok, err := t.WorkTx.Session(s.Beat.Session)
	if err != nil {
		return err
	}
	var old sessionValue
	if ok {
		if err := json.Unmarshal([]byte(row.Doc), &old); err != nil {
			return err
		}
		if old.Beat == s.Beat && strings.Join(old.Items, " ") == strings.Join(s.Items, " ") &&
			absent(t.now, old.SeenAt) < sessionEvery {
			return nil
		}
	}
	v := sessionValue{V: 1, Rev: row.Rev + 1, WriteID: newID("", t.now), Session: s}
	doc, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := t.PutSession(store.WorkSessionRow{ID: s.Beat.Session, Boundary: s.Boundary, Rev: v.Rev, SeenAt: s.SeenAt, Doc: string(doc)}, row.Rev); err != nil {
		return err
	}
	until := expiry(s.SeenAt, sessionKept)
	if ok && row.Boundary != s.Boundary {
		// It moved to another company's directory: its old row ends now.
		old.Rev, old.WriteID = v.Rev, newID("", t.now)
		b, err := json.Marshal(old)
		if err != nil {
			return err
		}
		if err := t.queue(sessionKey(row.Boundary, s.Beat.Session), row.Boundary, v.Rev, old.WriteID, string(b), t.now.Unix(), until); err != nil {
			return err
		}
	}
	return t.queue(sessionKey(s.Boundary, s.Beat.Session), s.Boundary, v.Rev, v.WriteID, string(doc), until, until)
}

func (e *Engine) Session(ctx context.Context, id string) (out Session, err error) {
	err = e.read(ctx, func(t *tx) error {
		row, ok, err := t.WorkTx.Session(short(id))
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: session %s", ErrNotFound, id)
		}
		var v sessionValue
		err = json.Unmarshal([]byte(row.Doc), &v)
		out = v.Session
		return err
	})
	return
}

// ── sweeping ────────────────────────────────────────────────────────────────

// dropQuiet closes what went quiet in shadow, where nobody finishes an item: it
// is then forgotten as any closed one is, counted from when it went quiet.
func (e *Engine) dropQuiet(ctx context.Context, quiet []Item) error {
	if e.o.Mode != Shadow {
		return nil
	}
	const atOnce = 200 // one transaction; the store has one writer
	for ; len(quiet) > 0; quiet = quiet[min(atOnce, len(quiet)):] {
		if err := e.change(ctx, func(t *tx) error {
			for _, was := range quiet[:min(atOnce, len(quiet))] {
				it, err := t.current(was.ID)
				if err != nil {
					return err
				}
				if it.Rev != was.Rev || !it.Status.Live() || it.Owner.Kind != "" {
					continue
				}
				it.ClosedAt = was.UpdatedAt + int64(quietAfter/time.Second)
				if err := t.move(it, Dropped); err != nil {
					return err
				}
				it.PurgeAfter = it.ClosedAt + int64(keepClosed/time.Second)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) Sweep(ctx context.Context, s Sweep) (out Swept, err error) {
	now := e.o.Now().UTC()
	pass := e.awake(now, s.Every)
	var owned, quiet, folding []Item
	err = e.read(ctx, func(t *tx) error {
		for _, q := range []struct {
			f  store.WorkItemFilter
			to *[]Item
		}{
			{store.WorkItemFilter{OwnerKinds: ownerKinds, Statuses: liveNames}, &owned},
			{store.WorkItemFilter{QuietSince: now.Add(-quietAfter).Unix(), Statuses: liveNames}, &quiet},
			{store.WorkItemFilter{Statuses: []string{string(Folding)}}, &folding},
		} {
			rows, err := t.Items(q.f)
			if err != nil {
				return err
			}
			for _, r := range rows {
				it, err := decodeItem(r)
				if err != nil {
					return err
				}
				*q.to = append(*q.to, *it)
			}
		}
		return nil
	})
	if err != nil {
		return
	}
	for _, it := range owned {
		if it.Owner.LeaseUntil > now.Add(maxLease).Unix() {
			// Taken while the clock was ahead.
			if err = e.onItem(ctx, it.ID, new(Item), func(t *tx, now *Item) error {
				if now.Epoch == it.Epoch && now.Owner.Kind != "" {
					t.renew(now, 0)
				}
				return nil
			}); err != nil {
				return
			}
			continue
		}
		if it.Owner.LeaseUntil >= now.Unix() || it.Owner.Held {
			continue
		}
		// Asking may take a network call, so it happens outside the
		// transaction; the epoch and lease are compared again inside.
		life, unpushed := LifeUnknown, true
		switch it.Owner.Kind {
		case Task, Fleet, Orchestrator, Loop:
			if s.Alive != nil {
				life = s.Alive(ctx, it)
			}
		case Operator:
			if s.Unpushed != nil && it.Owner.Taken == Inferred {
				u, known := s.Unpushed(ctx, it)
				unpushed = u || !known
			}
		}
		if life != Alive && pass(it) {
			continue
		}
		if err = e.lapse(ctx, it, life, unpushed, &out); err != nil {
			return
		}
	}
	for _, it := range quiet {
		if it.UpdatedAt < now.Add(-quietAfter).Unix() {
			out.Quiet = append(out.Quiet, it)
		}
	}
	if err = e.dropQuiet(ctx, out.Quiet); err != nil {
		return
	}
	for _, was := range folding {
		if was.UpdatedAt >= now.Add(-foldTimeout).Unix() {
			continue
		}
		var it Item
		moved := false
		if err = e.onItem(ctx, was.ID, &it, func(t *tx, it *Item) error {
			if moved = it.Status == Folding && it.Rev == was.Rev; !moved {
				return nil
			}
			return t.move(it, Done)
		}); err != nil {
			return
		}
		if moved {
			out.Unfolded = append(out.Unfolded, it)
		}
	}
	if err = e.settleAll(ctx); err != nil {
		return
	}
	if err = e.change(ctx, func(t *tx) error { return t.PurgeWork(now.Unix()) }); err != nil {
		return
	}
	err = e.read(ctx, func(t *tx) error {
		rows, err := t.Items(store.WorkItemFilter{Tell: true})
		if err != nil {
			return err
		}
		for _, r := range rows {
			it, err := decodeItem(r)
			if err != nil {
				return err
			}
			if it.ownerless() {
				out.Ownerless = append(out.Ownerless, *it)
			}
			if it.displaced() {
				out.Displaced = append(out.Displaced, *it)
			}
		}
		return nil
	})
	return
}

// awake notes that a sweep runs now. The answer says whether to let an item's
// lease pass this once: it ran out while nothing swept, so its owner had no
// chance to renew it.
func (e *Engine) awake(now time.Time, every time.Duration) func(Item) bool {
	gap := sweepGap
	if every > 0 {
		gap = 3 * every
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	slept := !e.swept.IsZero() && now.Sub(e.swept) > gap
	before := e.excused
	e.swept, e.excused = now, map[string]int64{}
	return func(it Item) bool {
		if !slept || before[it.ID] == it.Owner.LeaseUntil {
			return false
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		e.excused[it.ID] = it.Owner.LeaseUntil
		return true
	}
}

func (e *Engine) MarkTold(ctx context.Context, listed Item) error {
	return e.onItem(ctx, listed.ID, new(Item), func(t *tx, it *Item) error {
		if it.ID == listed.ID && it.Epoch == listed.Epoch && it.ownerless() {
			it.Told, it.Lapsed = true, nil
			t.touch(it)
		}
		for i := range it.OwnerMoves {
			for _, m := range listed.OwnerMoves {
				if o := &it.OwnerMoves[i]; o.Lost() && !o.Told && o.Item == m.Item && o.Epoch == m.Epoch && o.At == m.At {
					o.Told = true
					t.touch(it)
				}
			}
		}
		return nil
	})
}

// lapse applies the lease table to one item whose lease ran out.
func (e *Engine) lapse(ctx context.Context, was Item, life Liveness, unpushed bool, out *Swept) error {
	var it Item
	var list *[]Item
	err := e.onItem(ctx, was.ID, &it, func(t *tx, it *Item) error {
		list = nil
		if it.ID != was.ID || it.Epoch != was.Epoch || it.Owner.LeaseUntil != was.Owner.LeaseUntil || !it.Status.Live() {
			return nil // renewed or taken over since
		}
		switch it.Owner.Kind {
		case Operator:
			if it.Owner.Taken == Inferred && !unpushed {
				list = &out.TakenOver
				t.own(it, Actor{Kind: Orchestrator}, Taken, Lease(Orchestrator))
				return t.work(it, Actor{Kind: Orchestrator})
			}
			list = &out.Held
			it.Owner.Held = true
			t.touch(it)
			return nil
		default:
			switch {
			case life == Alive:
				t.renew(it, Lease(it.Owner.Kind))
				return nil
			case life == LifeUnknown && (it.Owner.Kind == Task || it.Owner.Kind == Fleet) && t.now.Unix() < it.Owner.LeaseUntil+int64(lifeUnknownGrace/time.Second):
				return nil
			}
		}
		it.DeadOwners++
		it.Told = false
		turn := it.Owner.Kind == Orchestrator || it.Owner.Kind == Loop
		switch {
		case it.DeadOwners >= maxDeadOwners:
			list = &out.Stuck
			if err := t.letGo(it); err != nil {
				return err
			}
			it.WaitingFor = "the operator: three owners in a row died on it"
			return t.move(it, Blocked)
		case turn:
			if it.DeadTurns++; it.DeadTurns == 1 {
				list = &out.Redeliver
			}
			// Until the item is owned again or what was said of it is told,
			// a join that gives it to an owner keeps the loss (joinOwners).
			o := it.Owner
			o.Sessions = append([]string{}, tail(o.Sessions, 3)...)
			it.Lapsed = &OwnerMove{Item: it.ID, Owner: o, Epoch: it.Epoch, At: t.now.Unix()}
			return t.letGo(it)
		}
		list = &out.TakenOver
		t.own(it, Actor{Kind: Orchestrator}, Taken, Lease(Orchestrator))
		return nil
	})
	if err == nil && list != nil {
		*list = append(*list, it)
	}
	return err
}

// ── folding ─────────────────────────────────────────────────────────────────

func (e *Engine) StartFold(ctx context.Context, item string) (out Item, err error) {
	err = e.onItem(ctx, item, &out, func(t *tx, it *Item) error {
		if it.Status != Done {
			return fmt.Errorf("%w: %s is %s, not done", ErrState, it.ID, it.Status)
		}
		if err := t.notStray(it); err != nil {
			return err // its text is another company's by now
		}
		return t.move(it, Folding)
	})
	return
}

func (e *Engine) FinishFold(ctx context.Context, item string) (out Item, err error) {
	err = e.onItem(ctx, item, &out, func(t *tx, it *Item) error {
		if it.Status != Folding {
			return fmt.Errorf("%w: %s is %s, not folding", ErrState, it.ID, it.Status)
		}
		return t.move(it, Folded)
	})
	return
}
