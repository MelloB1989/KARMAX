package work

import (
	"context"
	"encoding/json"
	"fmt"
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
	return o.Kind == Operator || len(o.Sessions) == 0 || contains(o.Sessions, by.Session)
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
	if by.Epoch != 0 && by.Epoch != it.Epoch {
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

// own makes by the owner. The epoch rises because the owner changes.
func (t *tx) own(it *Item, by Actor, how Taking, lease time.Duration) {
	it.Owner = Owner{Kind: by.Kind, Sessions: []string{}, Since: t.now.Unix(), LeaseUntil: t.now.Add(lease).Unix(), Taken: how}
	if s := strings.TrimSpace(by.Session); s != "" {
		it.Owner.Sessions = []string{s}
	}
	it.Epoch++
	t.touch(it)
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
	err = e.onItem(ctx, c.Item, &out.Item, func(t *tx, it *Item) error {
		out.Won, out.Previous = false, nil
		if !it.Status.Live() {
			return fmt.Errorf("%w: %s is %s", ErrState, it.ID, it.Status)
		}
		if it.Owner.is(c.By) {
			// A renewal: same owner, same epoch.
			out.Won = true
			it.Owner.LeaseUntil = max(it.Owner.LeaseUntil, t.now.Add(c.Lease).Unix())
			it.Owner.Held = false
			if c.Taken == Taken {
				it.Owner.Taken = Taken
			}
			if s := strings.TrimSpace(c.By.Session); s != "" && !contains(it.Owner.Sessions, s) {
				it.Owner.Sessions = append(it.Owner.Sessions, s)
			}
			t.touch(it)
			return t.work(it, c.By)
		}
		if c.By.Epoch != 0 && c.By.Epoch != it.Epoch {
			return nil
		}
		if prev := it.Owner; prev.Kind != "" {
			// A task's or agent's lease running out does not free its item:
			// it may be alive, which only Sweep can ask.
			free := (prev.Kind == Orchestrator || prev.Kind == Loop) && prev.LeaseUntil < t.now.Unix()
			if c.By.Kind != Operator && !free {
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
		if w := strings.TrimSpace(ch.Watch); w != "" && !contains(it.Watching, w) {
			it.Watching = append(it.Watching, w)
		}
		if h := ch.Help; h != nil && h.Session != "" {
			keep := []Helper{}
			for _, x := range it.Helpers {
				if x.Session != h.Session {
					keep = append(keep, x)
				}
			}
			it.Helpers = append(keep, Helper{Session: h.Session, Role: clip(h.Role, 60)})
		}
		if acts && it.Owner.is(by) {
			it.DeadOwners = 0
			it.Owner.LeaseUntil = max(it.Owner.LeaseUntil, t.now.Add(Lease(by.Kind)).Unix())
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
			it.Outcome = reason
		}
		it.WaitingFor = ""
		return t.move(it, Dropped)
	})
	return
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
	b.Session = strings.TrimSpace(b.Session)
	if b.Session == "" || len(b.Session) > 190 {
		return out, fmt.Errorf("%w: a heartbeat needs a session of at most 190 characters", ErrInvalid)
	}
	by := Actor{Kind: b.Kind, Session: b.Session}
	if err = checkActor(by); err != nil {
		return
	}
	err = e.change(ctx, func(t *tx) error {
		b := b
		if b.Boundary == "" {
			if at, err := t.sessionBoundary(b.Directory, b.Remote); err == nil {
				b.Boundary = at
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
		out = Session{Beat: b, Items: []string{}, SeenAt: t.now.Unix()}
		rows, err := t.Items(store.WorkItemFilter{OwnerKind: string(b.Kind), Statuses: []string{string(Open), string(Active), string(Blocked)}})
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
			s.SeenAt-old.SeenAt < int64(sessionEvery/time.Second) {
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
		row, ok, err := t.WorkTx.Session(strings.TrimSpace(id))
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

func (e *Engine) Sweep(ctx context.Context, s Sweep) (out Swept, err error) {
	now := e.o.Now().UTC()
	var owned, quiet, folding []Item
	err = e.read(ctx, func(t *tx) error {
		for _, q := range []struct {
			f  store.WorkItemFilter
			to *[]Item
		}{
			{store.WorkItemFilter{Owned: true, Statuses: []string{string(Open), string(Active), string(Blocked)}}, &owned},
			{store.WorkItemFilter{QuietSince: now.Add(-quietAfter).Unix(), Statuses: []string{string(Open), string(Active), string(Blocked)}}, &quiet},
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
		if it.Owner.LeaseUntil >= now.Unix() || it.Owner.Held {
			continue
		}
		// Asking may take a network call, so it happens outside the
		// transaction; the epoch and lease are compared again inside.
		life, unpushed := LifeUnknown, true
		switch it.Owner.Kind {
		case Task, Fleet:
			if s.Alive != nil {
				life = s.Alive(ctx, it)
			}
		case Operator:
			if s.Unpushed != nil && it.Owner.Taken == Inferred {
				u, known := s.Unpushed(ctx, it)
				unpushed = u || !known
			}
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
	err = e.change(ctx, func(t *tx) error { return t.PurgeWork(now.Unix()) })
	return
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
		case Task, Fleet:
			switch {
			case life == Alive:
				it.Owner.LeaseUntil = t.now.Add(Lease(it.Owner.Kind)).Unix()
				t.touch(it)
				return nil
			case life == LifeUnknown && t.now.Unix() < it.Owner.LeaseUntil+int64(lifeUnknownGrace/time.Second):
				return nil
			}
		}
		it.DeadOwners++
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
