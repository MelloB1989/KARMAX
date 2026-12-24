package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// arrival is an event made ready to place: its boundary known, its refs
// clean, and every mention that may not count already gone.
type arrival struct {
	Event
	boundary string
	unmapped []string
	refs     []Ref
	mentions []Ref
	chat     string
}

// maxKeys bounds how many map keys one arrival has.
const maxKeys = 24

func (t *tx) prepare(ev Event) (*arrival, error) {
	a := &arrival{Event: ev}
	a.ID = strings.TrimSpace(ev.ID)
	if a.ID == "" || len(a.ID) > 190 {
		return nil, fmt.Errorf("%w: an event needs an id of at most 190 characters", ErrInvalid)
	}
	switch a.Kind {
	case "":
		a.Kind = KindWork
	case KindWork, KindAlarm, KindFault:
	default:
		return nil, fmt.Errorf("%w: kind %q", ErrInvalid, a.Kind)
	}
	if a.Audience = short(a.Audience); a.Audience == "" {
		a.Audience = AudienceOperator
	}
	a.GoneWhen.Check = clip(a.GoneWhen.Check, 300)
	if a.At.IsZero() {
		a.At = t.now
	}
	if chats := cleanKeys(ev.Arrival.Chats); len(chats) > 0 {
		a.chat = chats[0]
	}
	a.Arrival = cleanArrival(ev.Arrival)
	if n := len(a.Arrival.Chats) + len(a.Arrival.Accounts) + len(a.Arrival.Owners); n > maxKeys {
		return nil, fmt.Errorf("%w: an arrival has at most %d keys", ErrInvalid, maxKeys)
	}
	if t.e.checker == "" && (contains(ev.Arrival.Accounts, SelfAccount) || contains(ev.Arrival.Chats, SelfAccount) || contains(ev.Arrival.Owners, SelfAccount)) {
		return nil, fmt.Errorf("%w: %s is where KARMAX's own faults arrive, and only their checker places them", ErrInvalid, SelfAccount)
	}
	var err error
	if a.boundary, a.unmapped, err = t.place(ev.Arrival); err != nil {
		return nil, err
	}
	for _, r := range ev.Refs {
		if r, err = cleanRef(r); err != nil {
			return nil, err
		}
		r.How = ""
		if !contains(a.refs, r) {
			a.refs = append(a.refs, r)
		}
	}
	for _, m := range ev.Mentions {
		// A mention counts only when its owner is known to be the arrival's
		// own company. Anything else leaves no trace, not even a link.
		found, err := t.answers(cleanKeys(m.Owners))
		if err != nil {
			return nil, err
		}
		if len(found) != 1 || found[0] != a.boundary {
			continue
		}
		r, err := cleanRef(m.Ref)
		if err != nil {
			continue
		}
		r.How = ""
		if !contains(a.refs, r) && !contains(a.mentions, r) {
			a.mentions = append(a.mentions, r)
		}
	}
	f := t.e.o.Filter
	a.Title, a.What, a.Severity = clip(f(ev.Title), 200), clip(f(ev.What), 200), clip(ev.Severity, 40)
	a.Outcome = clip(f(ev.Outcome), 300)
	return a, nil
}

// match is one ref of the event that is already known.
type match struct {
	ref  Ref
	row  store.WorkRefRow
	item *Item // nil when the item has been purged
	own  bool  // the event's own ref, not a mention
}

func (m match) fact() bool { return m.item != nil && How(m.row.How) != Judged }

func (t *tx) matches(a *arrival) ([]match, error) {
	var out []match
	for i, r := range append(append([]Ref{}, a.refs...), a.mentions...) {
		row, ok, err := t.Ref(a.boundary, r.Kind, hashOf(r.Key))
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		m := match{ref: r, row: row, own: i < len(a.refs)}
		if m.item, err = t.holder(row); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// lapsed: closed too long ago for the same ref to mean the same work.
func (t *tx) lapsed(it *Item) bool {
	return !it.Status.Live() && it.ClosedAt > 0 && t.now.Unix()-it.ClosedAt > int64(reopenWithin/time.Second)
}

// differs reports that the event's own system object is not the item's: two
// PRs, or two alarms, are two pieces of work whatever else they share.
func (t *tx) differs(refs []Ref, it *Item) (bool, error) {
	rows, err := t.RefsOf(it.ID)
	if err != nil {
		return false, err
	}
	for _, kind := range []string{RefPR, RefAlarm} {
		has, same := false, false
		for _, row := range rows {
			if row.Kind == kind && How(row.How) != Judged {
				has = true
				same = same || contains(refs, Ref{Kind: kind, Key: row.Ref})
			}
		}
		for _, r := range refs {
			if r.Kind == kind && has && !same {
				return true, nil
			}
		}
	}
	return false, nil
}

func (e *Engine) Attach(ctx context.Context, ev Event) (Placed, error) {
	return e.arrive(ctx, ev, func(t *tx, a *arrival, ms []match) (Placed, error) {
		p := Placed{Boundary: a.boundary, How: Unmatched}
		for _, m := range ms {
			if m.item != nil && !contains(p.Suggested, m.item.ID) {
				p.Suggested = append(p.Suggested, m.item.ID)
			}
		}
		return p, nil
	})
}

func (e *Engine) Create(ctx context.Context, ev Event, related []Related) (Placed, error) {
	return e.arrive(ctx, ev, func(t *tx, a *arrival, ms []match) (Placed, error) {
		return t.create(a, ms, related)
	})
}

func (e *Engine) AttachTo(ctx context.Context, ev Event, item string, p float64) (Placed, error) {
	return e.arrive(ctx, ev, func(t *tx, a *arrival, ms []match) (Placed, error) {
		it, err := t.joinable(a, item, ms)
		if err != nil {
			return Placed{}, err
		}
		for _, r := range a.refs {
			if !known(ms, r) {
				if err := t.setRef(it, r, Judged, a.ID, store.WorkRefRow{}); err != nil {
					return Placed{}, err
				}
			}
		}
		return t.record(a, it, Judged, Ref{}, p, false)
	})
}

func (e *Engine) AttachUnsure(ctx context.Context, ev Event, item string, p float64) (Placed, error) {
	return e.arrive(ctx, ev, func(t *tx, a *arrival, ms []match) (Placed, error) {
		it, err := t.joinable(a, item, ms)
		if err != nil {
			return Placed{}, err
		}
		if !it.Status.Live() {
			return Placed{}, fmt.Errorf("%w: %s is not live, and an unsure event never takes work up again", ErrState, it.ID)
		}
		return t.record(a, it, Unsure, Ref{}, p, false)
	})
}

// joinable is the item a judged event may join, or why it may not.
func (t *tx) joinable(a *arrival, item string, ms []match) (*Item, error) {
	it, err := t.current(item)
	if err != nil {
		return nil, err
	}
	if it.Boundary != a.boundary {
		return nil, fmt.Errorf("%w: the event is in %s and %s is in %s", ErrBoundary, a.boundary, it.ID, it.Boundary)
	}
	if IsIsland(a.boundary) {
		// Nobody knows what an island is, so only one chat vouches for
		// two events in it being about one thing.
		same, err := t.fromChat(it.ID, a.chat)
		if err != nil {
			return nil, err
		}
		if !same {
			return nil, fmt.Errorf("%w: %s is unmapped, and the event is from another chat", ErrBoundary, a.boundary)
		}
	}
	for _, m := range ms {
		if m.item != nil && t.apart(it, m.item) {
			return nil, fmt.Errorf("%w: %s and %s", ErrNotSame, it.ID, m.item.ID)
		}
	}
	if t.lapsed(it) {
		return nil, fmt.Errorf("%w: %s closed over 14 days ago", ErrState, it.ID)
	}
	if other, err := t.differs(a.refs, it); err != nil {
		return nil, err
	} else if other {
		return nil, fmt.Errorf("%w: the event is about another PR or alarm than %s", ErrNotSame, it.ID)
	}
	return it, nil
}

func (t *tx) fromChat(item, chat string) (bool, error) {
	if chat == "" {
		return false, nil
	}
	rows, err := t.WorkTx.Events(item, "", 0)
	for _, r := range rows {
		if r.Chat == chat {
			return true, nil
		}
	}
	return false, err
}

func known(ms []match, r Ref) bool {
	for _, m := range ms {
		if m.ref == r {
			return true
		}
	}
	return false
}

// arrive places an event by fact, and asks unmatched when no fact decides.
func (e *Engine) arrive(ctx context.Context, ev Event, unmatched func(*tx, *arrival, []match) (Placed, error)) (out Placed, err error) {
	place := func(t *tx) error {
		out = Placed{}
		a, err := t.prepare(ev)
		if err != nil {
			return err
		}
		if row, ok, err := t.Event(a.ID); err != nil {
			return err
		} else if ok {
			it, err := t.current(row.ItemID)
			if err != nil {
				return err
			}
			out = Placed{Boundary: it.Boundary, How: How(row.How), Item: *it, Repeat: true}
			return nil
		}
		ms, err := t.matches(a)
		if err != nil {
			return err
		}
		var facts []match
		for _, m := range ms {
			if m.fact() {
				facts = append(facts, m)
			}
		}
		if len(facts) > 0 {
			out, err = t.byFact(a, ms, facts)
		} else {
			out, err = unmatched(t, a, ms)
		}
		return err
	}
	if err = e.change(ctx, place); err != nil {
		return Placed{}, err
	}
	// The item was filled in when the transaction was written.
	return out, nil
}

// byFact joins the most recent item a known ref points to, and links the rest.
func (t *tx) byFact(a *arrival, ms, facts []match) (Placed, error) {
	var best match
	for _, m := range facts {
		other, err := t.differs(a.refs, m.item)
		if err != nil {
			return Placed{}, err
		}
		if other {
			continue // linked below, never joined
		}
		if best.item == nil || m.item.LastEvent.At > best.item.LastEvent.At ||
			m.item.LastEvent.At == best.item.LastEvent.At && m.item.ID > best.item.ID {
			best = m
		}
	}
	it := best.item
	if it == nil || t.lapsed(it) && a.Outcome == "" {
		return t.create(a, ms, nil)
	}
	for _, m := range ms {
		switch {
		case m.item == nil || m.own && !m.fact():
			// Purged, or only judged until now: this event is the second,
			// independent fact.
			how := Fact
			if m.item != nil && m.item.ID == it.ID {
				how = Confirmed
			}
			if m.item != nil && m.item.ID != it.ID {
				t.relate(it, m.item, m.row0(), a.ID)
			}
			if m.own {
				event := a.ID
				if how == Confirmed {
					event = m.row.EventID
				}
				if err := t.setRef(it, m.ref, how, event, m.row); err != nil {
					return Placed{}, err
				}
			}
		case m.item.ID != it.ID:
			t.relate(it, m.item, 1, a.ID)
		}
	}
	for _, r := range a.refs {
		if !known(ms, r) {
			if err := t.setRef(it, r, Fact, a.ID, store.WorkRefRow{}); err != nil {
				return Placed{}, err
			}
		}
	}
	return t.record(a, it, Fact, best.ref, 1, false)
}

// row0 is the weight of a link that comes from a judged ref.
func (m match) row0() float64 { return 0.5 }

// relate adds a visible link from it to other, unless a person split them.
func (t *tx) relate(it, other *Item, p float64, event string) {
	if other.ID == it.ID || contains(it.NotSame, other.ID) || it.Boundary != other.Boundary {
		return
	}
	for _, r := range it.Related {
		if r.Item == other.ID {
			return
		}
	}
	it.Related = append(it.Related, Related{Item: other.ID, P: p, Event: event})
	t.touch(it)
}

func (t *tx) relateAll(it *Item, related []Related, event string) error {
	for _, r := range related {
		other, err := t.current(r.Item)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		t.relate(it, other, r.P, event)
	}
	return nil
}

func (t *tx) create(a *arrival, ms []match, related []Related) (Placed, error) {
	it := &Item{ID: newID("w_", t.now), Boundary: a.boundary, Audience: a.Audience, Kind: a.Kind,
		Title: a.Title, Status: Open, GoneWhen: a.GoneWhen, Arrival: a.Arrival}
	if it.Kind != KindWork && it.GoneWhen == (GoneWhen{}) {
		it.GoneWhen.QuietS = int64(defaultClear / time.Second)
	}
	t.add(it)
	if err := t.relateAll(it, related, a.ID); err != nil {
		return Placed{}, err
	}
	own := a.refs
	if len(a.mentions) == 1 && !known(ms, a.mentions[0]) {
		// One mention says what a new item is about; several would fuse.
		own = append(append([]Ref{}, own...), a.mentions[0])
	}
	for _, m := range ms {
		if m.item != nil {
			p := 1.0
			if !m.fact() {
				p = m.row0()
			}
			t.relate(it, m.item, p, a.ID)
		}
		if m.item != nil && !t.lapsed(m.item) && (m.fact() || !m.own) {
			continue
		}
		if err := t.setRef(it, m.ref, Fact, a.ID, m.row); err != nil {
			return Placed{}, err
		}
	}
	for _, r := range own {
		if !known(ms, r) {
			if err := t.setRef(it, r, Fact, a.ID, store.WorkRefRow{}); err != nil {
				return Placed{}, err
			}
		}
	}
	if err := t.sawIsland(a.boundary, a.unmapped); err != nil {
		return Placed{}, err
	}
	return t.record(a, it, Started, Ref{}, 0, true)
}

// record writes the event on its item and moves the item's state.
func (t *tx) record(a *arrival, it *Item, how How, via Ref, p float64, created bool) (Placed, error) {
	out := Placed{Boundary: a.boundary, How: how, Created: created}
	row := store.WorkEventRow{EventID: a.ID, ItemID: it.ID, Boundary: a.boundary, Chat: a.chat, Audience: a.Audience,
		At: a.At.Unix(), Placed: t.now.UnixMilli(), What: a.What, Title: a.Title, Severity: a.Severity, Outcome: a.Outcome,
		How: string(how), P: p, Delivery: DeliveryPending, Place: a.Arrival.placeHash()}
	if len(a.refs) > 0 {
		refs := make([]SaidRef, len(a.refs))
		for i, r := range a.refs {
			refs[i] = SaidRef{Ref: r, Said: a.Said}
		}
		b, err := json.Marshal(refs)
		if err != nil {
			return out, err
		}
		row.Refs = string(b)
	}
	if err := t.saw(place{Arrival: &a.Arrival}, a.boundary); err != nil {
		return out, err
	}
	if via.Key != "" {
		row.ViaKind, row.ViaHash, row.ViaRef = via.Kind, hashOf(via.Key), via.Key
	}
	if err := t.AddEvent(row); err != nil {
		return out, err
	}
	if err := t.relateAll(it, a.Related, a.ID); err != nil {
		return out, err
	}
	it.Count++
	if row.At >= it.LastEvent.At || it.LastEvent.At > t.now.Add(maxLease).Unix() { // or the clock was ahead
		it.LastEvent = LastEvent{Ref: a.ID, At: row.At, What: a.What}
		if len(a.refs) > 0 {
			it.LastEvent.Ref = a.refs[0].Kind + ":" + a.refs[0].Key
		}
	}
	if a.Severity != "" && how != Unsure {
		it.Severity = a.Severity
	}
	t.touch(it)
	switch {
	case how == Unsure:
		// It says nothing of the item until it is settled.
	case a.Outcome != "":
		// Proof that the work is finished. An alarm still has to be gone for
		// long enough, which its own closing event never is.
		// A judgement that the event belongs here is not proof either.
		if how != Judged && it.Status.Live() && t.gone(it, Finish{}) == nil {
			if err := t.move(it, Done); err != nil {
				return out, err
			}
			it.Outcome, it.ClosedBy, it.DeadOwners = a.Outcome, a.ID, 0
		}
	case !it.Status.Live() && !a.Quiet:
		if it.Dismissed != nil && !it.Dismissed.back(row.At, a.Severity) {
			break // it is counted, and stays away
		}
		if err := t.reopen(it); err != nil {
			return out, err
		}
		if err := t.claimFacts(it); err != nil {
			return out, err
		}
		out.Reopened = true
	}
	return out, t.fill(&out, it)
}

// fill copies the item as it will be stored, so a caller sees its revision.
func (t *tx) fill(out *Placed, it *Item) error {
	if err := t.flush(); err != nil {
		return err
	}
	t.dirty = nil
	out.Item = *it
	return nil
}

func (t *tx) reopen(it *Item) error {
	if err := t.notStray(it); err != nil {
		return err
	}
	if err := t.move(it, Open); err != nil {
		return err
	}
	it.Outcome, it.ClosedBy, it.DeadOwners, it.Dismissed = "", "", 0, nil
	if it.Owner.Kind != "" {
		it.Owner, it.Epoch = Owner{}, it.Epoch+1
	}
	return nil
}

func (e *Engine) Confirm(ctx context.Context, item string, ref Ref, by Actor) (out Item, err error) {
	if ref, err = cleanRef(ref); err != nil {
		return
	}
	err = e.onItem(ctx, item, &out, func(t *tx, it *Item) error {
		if err := t.authorise(it, by); err != nil {
			return err
		}
		row, ok, err := t.Ref(it.Boundary, ref.Kind, hashOf(ref.Key))
		if err != nil {
			return err
		}
		if !ok || row.ItemID != it.ID {
			return fmt.Errorf("%w: ref %s:%s on %s", ErrNotFound, ref.Kind, ref.Key, it.ID)
		}
		if How(row.How) != Judged {
			return nil
		}
		return t.setRef(it, ref, Confirmed, row.EventID, row)
	})
	return
}

// absorb adds what an item knows to the one that replaces it. as is the id its
// owner knows it by.
func (t *tx) absorb(into, from *Item, as string) {
	into.Count += from.Count
	if from.LastEvent.At > into.LastEvent.At {
		into.LastEvent = from.LastEvent
	}
	if into.Severity == "" {
		into.Severity = from.Severity
	}
	for _, r := range from.Related {
		if other, err := t.item(r.Item); err == nil {
			t.relate(into, other, r.P, r.Event)
		}
	}
	for _, n := range from.NotSame {
		if n != into.ID && !contains(into.NotSame, n) {
			into.NotSame = append(into.NotSame, n)
		}
	}
	for _, w := range from.Watching {
		if !contains(into.Watching, w) {
			into.Watching = append(into.Watching, w)
		}
	}
	if into.Summary == "" && into.NextStep == "" {
		into.Summary, into.NextStep = from.Summary, from.NextStep
	}
	t.joinOwners(into, from, as)
	t.touch(into)
}

func (e *Engine) Join(ctx context.Context, from, into string, by Actor) (out Item, err error) {
	err = e.onItem(ctx, into, &out, func(t *tx, dst *Item) error {
		src, err := t.current(from)
		if err != nil {
			return err
		}
		if src.ID == dst.ID {
			if first, err := t.item(strings.TrimSpace(from)); err == nil && first.ID != dst.ID {
				return nil // joined before
			}
			return fmt.Errorf("%w: an item cannot join itself", ErrInvalid)
		}
		if src.Boundary != dst.Boundary {
			return fmt.Errorf("%w: %s is in %s and %s is in %s", ErrBoundary, src.ID, src.Boundary, dst.ID, dst.Boundary)
		}
		if contains(src.NotSame, dst.ID) || contains(dst.NotSame, src.ID) {
			if by.Kind != Operator {
				if undoes, err := t.splitBySession(src.ID, dst.ID); err != nil {
					return err
				} else if !undoes || !by.Signed {
					return fmt.Errorf("%w: %s and %s", ErrNotSame, src.ID, dst.ID)
				}
			}
			src.NotSame, dst.NotSame = without(src.NotSame, dst.ID), without(dst.NotSame, src.ID)
		}
		if err := t.e.closes(src); err != nil {
			return err
		}
		for _, it := range []*Item{src, dst} {
			if err := t.notStray(it); err != nil {
				return err
			}
			if it.Dismissed != nil {
				return fmt.Errorf("%w: the operator dismissed %s", ErrChecker, it.ID)
			}
		}
		if err := t.authorise(src, by); err != nil {
			return err
		}
		into := by
		into.Epoch = 0 // the epoch is that of from
		if err := t.authorise(dst, into); err != nil {
			return err
		}
		if live := src.Status.Live(); live != dst.Status.Live() {
			closed, other := dst, src
			if !live {
				closed, other = src, dst
			}
			if err := t.superseded(closed, other); err != nil {
				return err
			}
		}
		if by.Signed {
			if err := t.noteJoin(src, dst, by); err != nil {
				return err
			}
		}
		return t.join(src, dst)
	})
	return
}

// What it takes to undo a join or a split, by the join's own event or by the two
// items of the split.
const (
	joinsKept  = "work.joins"
	splitsKept = "work.splits"
	undoKept   = 365 * 24 * time.Hour
)

// noteJoin writes on dst who joined src into it. Split takes the line's id for
// everything src had, which undoes the join.
func (t *tx) noteJoin(src, dst *Item, by Actor) error {
	events, err := t.WorkTx.Events(src.ID, "", 0)
	if err != nil {
		return err
	}
	ids := []string{}
	for _, ev := range events {
		if How(ev.How) != Noted {
			ids = append(ids, ev.EventID)
		}
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	id := newID("joined_", t.now)
	if err := t.KVSet(joinsKept, id, string(raw), undoKept); err != nil {
		return err
	}
	return t.noted(dst, id, "joined "+src.ID+" into this, by "+by.name()+"; to undo it, split "+id)
}

// joined are the events a join brought, for the id of its line; else the one
// event that is named.
func (t *tx) joined(event string) ([]string, error) {
	raw, ok, err := t.KVGet(joinsKept, event)
	if err != nil || !ok {
		return []string{event}, err
	}
	var ids []string
	return ids, json.Unmarshal([]byte(raw), &ids)
}

// splitBySession reports that no person parted the two items: a session that
// was proven to be one did, so such a session may join them again.
func (t *tx) splitBySession(a, b string) (bool, error) {
	for _, k := range []string{a + "|" + b, b + "|" + a} {
		if _, ok, err := t.KVGet(splitsKept, k); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

func (by Actor) name() string { return strings.Trim(string(by.Kind)+":"+short(by.Session), ":") }

// noted writes a line on an item that is no arrival.
func (t *tx) noted(it *Item, id, what string) error {
	return t.AddEvent(store.WorkEventRow{EventID: id, ItemID: it.ID, Boundary: it.Boundary, Audience: AudienceOperator,
		At: t.now.Unix(), Placed: t.now.UnixMilli(), What: what, How: string(Noted), Delivery: DeliveryDelivered})
}

// superseded refuses to bring a closed item back in a join when its PR, thread
// or alarm has gone to another live item since it closed: there would be two for it.
func (t *tx) superseded(it, src *Item) error {
	events, err := t.WorkTx.Events(it.ID, "", 0)
	if err != nil {
		return err
	}
	for _, r := range alsoCarried(nil, events) {
		row, ok, err := t.Ref(it.Boundary, r.Kind, r.Hash)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		has, err := t.holder(row)
		if err != nil {
			return err
		}
		if has != nil && has.ID != it.ID && has.ID != src.ID && has.Status.Live() && !t.apart(has, it) {
			return fmt.Errorf("%w: %s is finished, and %s goes on with its %s; join into that one", ErrState, it.ID, has.ID, r.Kind)
		}
	}
	return nil
}

// join puts all of src on dst, in the same boundary, and drops src.
func (t *tx) join(src, dst *Item) error {
	if src.Status.Live() && !dst.Status.Live() {
		if err := t.reopen(dst); err != nil {
			return err
		}
	}
	if dst.PurgeAfter > 0 && !src.Status.Live() {
		// Both are finished: what src knows is kept as long as before.
		dst.PurgeAfter, dst.ClosedAt = max(dst.PurgeAfter, src.PurgeAfter), max(dst.ClosedAt, src.ClosedAt)
	}
	t.absorb(dst, src, src.ID)
	keep := []Related{}
	for _, r := range dst.Related {
		if r.Item != src.ID {
			keep = append(keep, r)
		}
	}
	dst.Related = keep
	refs, err := t.RefsOf(src.ID)
	if err != nil {
		return err
	}
	for _, r := range refs {
		if err := t.setRef(dst, Ref{Kind: r.Kind, Key: r.Ref}, How(r.How), r.EventID, r); err != nil {
			return err
		}
	}
	events, err := t.WorkTx.Events(src.ID, "", 0)
	if err != nil {
		return err
	}
	for _, ev := range events {
		if err := t.MoveEvent(ev.EventID, dst.Boundary, dst.ID); err != nil {
			return err
		}
	}
	if err := t.moveNotes(src.ID, dst.ID, func(string) bool { return true }); err != nil {
		return err
	}
	if err := t.close(src, dst); err != nil {
		return err
	}
	return t.claimFacts(dst)
}

func (e *Engine) Split(ctx context.Context, item, eventID string, by Actor) (out Item, err error) {
	err = e.change(ctx, func(t *tx) error {
		it, err := t.current(item)
		if err != nil {
			return err
		}
		if err := t.authorise(it, by); err != nil {
			return err
		}
		if it.Status == Folding {
			return fmt.Errorf("%w: %s is being written to memory", ErrState, it.ID)
		}
		if it.Dismissed != nil {
			return fmt.Errorf("%w: the operator dismissed %s", ErrChecker, it.ID)
		}
		if err := t.notStray(it); err != nil {
			return err // the half split off would be live where it no longer belongs
		}
		apart, err := t.split(it, eventID, by)
		if err != nil {
			return err
		}
		if err := t.flush(); err != nil {
			return err
		}
		t.dirty = nil
		out = *apart
		return nil
	})
	return
}

// split moves eventID, and what came through it, from it to a new item.
func (t *tx) split(it *Item, eventID string, by Actor) (*Item, error) {
	events, err := t.WorkTx.Events(it.ID, "", 0)
	if err != nil {
		return nil, err
	}
	refs, err := t.RefsOf(it.ID)
	if err != nil {
		return nil, err
	}
	ids, err := t.joined(eventID)
	if err != nil {
		return nil, err
	}
	gone, goneRefs := map[string]bool{}, map[string]bool{}
	for _, id := range ids {
		evs, brought := through(id, events, refs)
		maps.Copy(gone, evs)
		maps.Copy(goneRefs, brought)
	}
	var moved, kept []store.WorkEventRow
	for _, ev := range events {
		switch {
		case gone[ev.EventID]:
			moved = append(moved, ev)
		case How(ev.How) != Noted:
			kept = append(kept, ev)
		}
	}
	if len(moved) == 0 {
		return nil, fmt.Errorf("%w: event %s on %s", ErrNotFound, eventID, it.ID)
	}
	if len(kept) == 0 {
		return nil, fmt.Errorf("%w: every event of %s came through %s, so there is nothing to split it from", ErrInvalid, it.ID, eventID)
	}

	var first store.WorkEventRow
	for _, ev := range moved {
		if contains(ids, ev.EventID) {
			first = ev
		}
	}
	apart := &Item{ID: newID("w_", t.now), Boundary: it.Boundary, Audience: first.Audience, Kind: it.Kind,
		Title: first.Title, Status: Open, GoneWhen: it.GoneWhen, NotSame: []string{it.ID}}
	if _, p, err := t.leads(first.Place); err != nil {
		return nil, err
	} else if p.Arrival != nil {
		apart.Arrival = *p.Arrival
	}
	t.add(apart)
	apart.tally(moved)
	it.NotSame = append(it.NotSame, apart.ID)
	if by.Signed {
		if err := t.KVSet(splitsKept, it.ID+"|"+apart.ID, by.name(), undoKept); err != nil {
			return nil, err
		}
		if err := t.noted(it, newID("split_", t.now), "split "+apart.ID+" off this, by "+by.name()+"; to undo it, join it again"); err != nil {
			return nil, err
		}
	}
	it.tally(kept)
	stays := map[string]bool{}
	for _, ev := range kept {
		stays[ev.Place] = true
	}
	for _, ev := range moved {
		if !stays[ev.Place] {
			t.forget(it)
			break
		}
	}
	if err := t.named(it, kept); err != nil {
		return nil, err
	}
	t.touch(it)

	for _, ev := range moved {
		if err := t.MoveEvent(ev.EventID, apart.Boundary, apart.ID); err != nil {
			return nil, err
		}
	}
	for _, r := range refs {
		if !goneRefs[r.Kind+"/"+r.Hash] {
			continue
		}
		// On its own item the event's ref is a plain fact.
		if err := t.setRef(apart, Ref{Kind: r.Kind, Key: r.Ref}, Fact, r.EventID, r); err != nil {
			return nil, err
		}
	}
	keep := []Related{}
	for _, r := range it.Related {
		if gone[r.Event] {
			apart.Related = append(apart.Related, r)
		} else {
			keep = append(keep, r)
		}
	}
	it.Related = keep
	if err := t.moveNotes(it.ID, apart.ID, func(ev string) bool { return gone[ev] }); err != nil {
		return nil, err
	}
	// Each side is finished if its own newest event says so.
	if last := moved[0]; last.Outcome != "" && t.gone(apart, Finish{}) == nil {
		apart.Outcome, apart.ClosedBy = last.Outcome, last.EventID
		if err := t.move(apart, Done); err != nil {
			return nil, err
		}
	}
	if it.ClosedBy != "" && gone[it.ClosedBy] {
		if last := kept[0]; last.Outcome != "" && How(last.How) != Judged {
			it.Outcome, it.ClosedBy = last.Outcome, last.EventID
		} else if err := t.reopen(it); err != nil {
			return nil, err
		} else if err := t.claimFacts(it); err != nil {
			return nil, err
		}
	}
	return apart, nil
}

// through is the event and everything that reached the item because of it:
// the refs it brought, the events those refs matched, the refs those brought.
func through(event string, events []store.WorkEventRow, refs []store.WorkRefRow) (map[string]bool, map[string]bool) {
	gone, goneRefs := map[string]bool{}, map[string]bool{}
	for _, ev := range events {
		if ev.EventID == event {
			gone[event] = true
		}
	}
	for more := len(gone) > 0; more; {
		more = false
		for _, r := range refs {
			if k := r.Kind + "/" + r.Hash; gone[r.EventID] && !goneRefs[k] {
				goneRefs[k], more = true, true
			}
		}
		for _, ev := range events {
			if ev.ViaHash != "" && goneRefs[ev.ViaKind+"/"+ev.ViaHash] && !gone[ev.EventID] {
				gone[ev.EventID], more = true, true
			}
		}
	}
	return gone, goneRefs
}

// tally recomputes what an item says about its events. They are newest first.
func (it *Item) tally(events []store.WorkEventRow) {
	it.Count, it.Severity, it.LastEvent = len(events), "", LastEvent{}
	for _, ev := range events {
		if it.LastEvent.At == 0 {
			it.LastEvent = LastEvent{Ref: ev.EventID, At: ev.At, What: ev.What}
			if ev.ViaRef != "" {
				it.LastEvent.Ref = ev.ViaKind + ":" + ev.ViaRef
			}
		}
		if it.Severity == "" {
			it.Severity = ev.Severity
		}
	}
}

func (e *Engine) SetDelivery(ctx context.Context, eventID, delivery string) error {
	if !contains([]string{DeliveryPending, DeliveryDelivered, DeliveryFailed}, delivery) {
		return fmt.Errorf("%w: delivery %q", ErrInvalid, delivery)
	}
	return e.change(ctx, func(t *tx) error {
		if _, ok, err := t.Event(eventID); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%w: event %s", ErrNotFound, eventID)
		}
		return t.SetEventDelivery(eventID, delivery)
	})
}
