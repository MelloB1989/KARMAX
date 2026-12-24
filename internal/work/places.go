package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// place is where something came from: the keys that decide its boundary. Every
// distinct one is kept with each boundary it has led to. When the map changes,
// it is worked out again, and what came from it follows.
type place struct {
	Arrival *Arrival `json:"arrival,omitempty"`
	// Directory and Remote are a session's map keys.
	Directory string `json:"directory,omitempty"`
	Remote    string `json:"remote,omitempty"`
}

const (
	placeArrival = "arrival"
	placeSession = "session"
	placeSeen    = day
	// closedAtOnce is how many closed items move in one transaction. They can
	// be many, and nobody is working on them.
	closedAtOnce = 100
	// settleFor is how long after a change of the map a transaction that began
	// before it can still end.
	settleFor = time.Minute
)

// cleanArrival keeps only the keys that count, so that one PR seen by several
// logins came from one place.
func cleanArrival(a Arrival) Arrival {
	if owners := cleanKeys(a.Owners); a.ObjectIsEvent && len(owners) > 0 {
		return Arrival{Owners: owners, ObjectIsEvent: true}
	}
	return Arrival{Chats: cleanKeys(a.Chats), Accounts: cleanKeys(a.Accounts)}
}

func (a Arrival) empty() bool { return len(a.Chats)+len(a.Accounts)+len(a.Owners) == 0 }

// placeHash is the arrival's place, "" when it came from nowhere known.
func (a Arrival) placeHash() string {
	if a.empty() {
		return ""
	}
	return place{Arrival: &a}.hash()
}

func (p place) doc() string  { b, _ := json.Marshal(p); return string(b) }
func (p place) hash() string { return hashOf(p.doc()) }

func (t *tx) leadsTo(p place) (string, error) {
	if p.Arrival != nil {
		b, _, err := t.place(*p.Arrival)
		return b, err
	}
	return t.sessionPlace(p.Directory, p.Remote)
}

// leads is leadsTo for a stored place, "" when it is not known.
func (t *tx) leads(hash string) (boundary string, p place, err error) {
	if hash == "" {
		return "", p, nil
	}
	row, ok, err := t.Place(hash)
	if err != nil || !ok {
		return "", p, err
	}
	if err = json.Unmarshal([]byte(row.Doc), &p); err != nil {
		return "", p, err
	}
	boundary, err = t.leadsTo(p)
	return boundary, p, err
}

// saw remembers that a place leads to a boundary.
func (t *tx) saw(p place, boundary string) error {
	hash := p.hash()
	at, err := t.PlaceAt(hash, boundary)
	if err != nil || at > 0 && absent(t.now, at) < placeSeen {
		return err
	}
	kind, keys := placeSession, []string{p.Remote}
	if p.Arrival != nil {
		kind, keys = placeArrival, append(append(append([]string{}, p.Arrival.Chats...), p.Arrival.Accounts...), p.Arrival.Owners...)
	}
	var hashes []string
	for _, k := range keys {
		if k != "" {
			hashes = append(hashes, hashOf(k))
		}
	}
	return t.PutPlace(store.WorkPlaceRow{Place: hash, Boundary: boundary, Kind: kind, Doc: p.doc(), SeenAt: t.now.Unix()}, hashes)
}

// absent is the time between now and at, whichever way the clock moved.
func absent(now time.Time, at int64) time.Duration {
	return now.Sub(time.Unix(at, 0)).Abs()
}

// remember is saw for a caller that only asked. A note it writes there has no
// arrival of its own, so the place has to be known. The answer stands even
// when this cannot be stored.
func (e *Engine) remember(ctx context.Context, p place, boundary string) {
	if e.o.Mode == Off {
		return
	}
	known := false
	if err := e.read(ctx, func(t *tx) error {
		at, err := t.PlaceAt(p.hash(), boundary)
		known = at > 0 && absent(t.now, at) < placeSeen
		return err
	}); err != nil || known {
		return
	}
	if err := e.change(ctx, func(t *tx) error { return t.saw(p, boundary) }); err != nil {
		e.log.Warn("work: a place could not be remembered", zap.Error(err))
	}
}

// placesWith are the places a map ref can decide about, each once.
func (t *tx) placesWith(ref string) (places map[string]place, led map[string]bool, err error) {
	rows, err := t.PlacesWith(hashOf(ref))
	if err != nil {
		return nil, nil, err
	}
	if strings.HasPrefix(ref, "dir:") {
		// A directory decides about every one below it.
		sessions, err := t.PlacesOfKind(placeSession)
		if err != nil {
			return nil, nil, err
		}
		rows = append(rows, sessions...)
	}
	places, led = map[string]place{}, map[string]bool{}
	for _, r := range rows {
		var p place
		if err := json.Unmarshal([]byte(r.Doc), &p); err != nil {
			return nil, nil, err
		}
		if strings.HasPrefix(ref, "dir:") && p.Arrival == nil && p.Directory != ref && !strings.HasPrefix(p.Directory, ref+"/") {
			continue
		}
		places[r.Place], led[r.Boundary] = p, true
	}
	return places, led, nil
}

// link is a visible link to be made once every item has moved.
type link struct {
	of *Item
	to []Related
}

// settle moves what came from the places a ref decides about, and is not in
// the boundary they lead to now: live items when live, and otherwise at most
// closedAtOnce closed ones. left reports that some are still to be moved.
func (t *tx) settle(ref string, live bool, out *Remapped) (moved int, left bool, err error) {
	places, led, err := t.placesWith(ref)
	if err != nil {
		return 0, false, err
	}
	var links []link
	from := map[string]bool{}
	for range 20 { // joining on the way can bring what is misplaced to an item that was done
		var its []*Item
		if its, left, err = t.misplaced(places, live); err != nil {
			return 0, false, err
		}
		for _, it := range its {
			from[it.Boundary] = true
			if err := t.rehome(it, out, &links); err != nil {
				return 0, false, err
			}
		}
		if moved += len(its); len(its) == 0 || !live {
			break
		}
	}
	if err := t.relink(links, from, live, out.Items); err != nil {
		return 0, false, err
	}
	if live {
		for b := range led {
			if err := t.rehomeNotes(b); err != nil {
				return 0, false, err
			}
		}
	}
	return moved, left, nil
}

// misplaced are the items, live or closed, of which something came from one of
// the places and is not where that leads now, oldest first.
func (t *tx) misplaced(places map[string]place, live bool) (its []*Item, left bool, err error) {
	hashes := make([]string, 0, len(places))
	for h := range places {
		hashes = append(hashes, h)
	}
	sort.Strings(hashes)
	have := map[string]bool{}
	for _, h := range hashes {
		b, err := t.leadsTo(places[h])
		if err != nil {
			return nil, false, err
		}
		if err := t.saw(places[h], b); err != nil {
			return nil, false, err
		}
		ids, err := t.Misplaced(h, b)
		if err != nil {
			return nil, false, err
		}
		for _, id := range ids {
			if have[id] {
				continue
			}
			have[id] = true
			it, err := t.item(id)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, false, err
			}
			switch {
			case it.Status == Folding:
				left = true // it is being written to memory; the next sweep asks again
			case it.Status.Live() == live:
				its = append(its, it)
			}
		}
	}
	sort.Slice(its, func(i, j int) bool { // oldest first, so it is joined into
		if its[i].CreatedAt != its[j].CreatedAt {
			return its[i].CreatedAt < its[j].CreatedAt
		}
		return its[i].ID < its[j].ID
	})
	if !live && len(its) > closedAtOnce {
		its, left = its[:closedAtOnce], true
	}
	return its, left, nil
}

// rehome puts each event of an item where its place leads now. The item goes
// where its own arrival leads, with its owner; events that belong elsewhere
// become items of their own there.
func (t *tx) rehome(it *Item, out *Remapped, links *[]link) error {
	if it.JoinedInto != "" {
		// What it knew moved with the item it was joined to.
		t.scrub(it)
		return nil
	}
	events, err := t.WorkTx.Events(it.ID, "", 0)
	if err != nil {
		return err
	}
	refs, err := t.RefsOf(it.ID)
	if err != nil {
		return err
	}
	notes, err := t.NotesOf("", it.ID, "", 0, 0)
	if err != nil {
		return err
	}
	home, _, err := t.leads(it.Arrival.placeHash())
	if err != nil {
		return err
	}
	groups, places, order := map[string][]store.WorkEventRow{}, map[string]place{}, []string{}
	oldest := ""
	var stay []store.WorkEventRow // lines about the item, which belong to it
	for _, ev := range events {
		b, p, err := t.leads(ev.Place)
		if err != nil {
			return err
		}
		if b == "" {
			stay = append(stay, ev)
			continue
		}
		if groups[b] == nil {
			order = append(order, b)
		}
		groups[b], oldest = append(groups[b], ev), b
		places[ev.EventID] = p
	}
	if len(groups) > 0 && groups[home] == nil {
		home = oldest
	}
	if home == "" {
		home = it.Boundary
	}
	theirs := func(b string) (map[string]bool, []store.WorkRefRow, []store.WorkNoteRow) {
		mine := map[string]bool{}
		for _, ev := range groups[b] {
			mine[ev.EventID] = true
		}
		rs := []store.WorkRefRow{}
		for _, r := range refs {
			if mine[r.EventID] {
				rs = append(rs, r)
			}
		}
		rs = alsoCarried(rs, groups[b])
		var ns []store.WorkNoteRow
		for _, n := range notes {
			if mine[n.EventID] {
				ns = append(ns, n)
			}
		}
		return mine, rs, ns
	}
	apart := false
	gone := map[string]bool{} // events that leave this item
	for _, b := range order {
		if b == home {
			continue
		}
		apart = true
		evs := groups[b]
		mine, rs, ns := theirs(b)
		first := evs[len(evs)-1]
		n := &Item{ID: newID("w_", t.now), Boundary: b, Audience: first.Audience, Kind: it.Kind, Title: first.Title,
			Status: Open, GoneWhen: it.GoneWhen, Arrival: *places[first.EventID].Arrival, NotSame: append([]string{}, it.NotSame...)}
		n.tally(evs)
		if last := evs[0]; !it.Status.Live() {
			n.Status, n.ClosedAt, n.PurgeAfter, n.Outcome = it.Status, it.ClosedAt, it.PurgeAfter, last.Outcome
		} else if last.Outcome != "" && How(last.How) != Judged && t.gone(n, Finish{}) == nil {
			n.Outcome, n.ClosedBy = last.Outcome, last.EventID
			n.Status, n.ClosedAt, n.PurgeAfter = Done, t.now.Unix(), t.now.Add(keepDone).Unix()
		}
		into, err := t.land(n, it.ID, rs, evs, ns)
		if err != nil {
			return err
		}
		var keep, go_ []Related
		for _, r := range it.Related {
			if mine[r.Event] {
				go_ = append(go_, r)
			} else {
				keep = append(keep, r)
			}
		}
		it.Related = keep
		*links = append(*links, link{into, go_})
		notes = less(notes, ns, func(n store.WorkNoteRow) string { return n.ID })
		for id := range mine {
			gone[id] = true
		}
	}
	kept := groups[home]
	if err := t.named(it, kept); err != nil {
		return err
	}
	left := refs
	refs = nil
	for _, r := range left {
		if !gone[r.EventID] {
			refs = append(refs, r)
		}
	}
	refs = alsoCarried(refs, kept)
	if apart {
		it.tally(kept)
		t.forget(it)
	}
	if home == it.Boundary {
		for _, r := range left {
			if !gone[r.EventID] {
				continue
			}
			i := slices.IndexFunc(refs, func(k store.WorkRefRow) bool { return k.Kind == r.Kind && k.Hash == r.Hash })
			if i < 0 {
				err = t.unref(it, r)
			} else {
				err = t.setRef(it, Ref{Kind: r.Kind, Key: r.Ref}, How(refs[i].How), refs[i].EventID, r)
			}
			if err != nil {
				return err
			}
		}
		*links = append(*links, link{it, it.Related})
		it.Related = nil
		return nil
	}
	n := *it
	n.ID, n.Boundary, n.Rev, n.Refs, n.Related = newID("w_", t.now), home, 0, nil, nil
	n.NotSame, n.OwnerMoves = append([]string{}, it.NotSame...), append([]OwnerMove{}, it.OwnerMoves...)
	n.Helpers, n.Watching = append([]Helper{}, it.Helpers...), append([]string{}, it.Watching...)
	n.Owner.Sessions = append([]string{}, it.Owner.Sessions...)
	into, err := t.land(&n, it.ID, refs, append(append([]store.WorkEventRow{}, kept...), stay...), notes)
	if err != nil {
		return err
	}
	out.Items[it.ID] = into.ID
	*links = append(*links, link{into, it.Related})
	if into.ID != n.ID {
		for _, m := range into.OwnerMoves {
			if m.Item == it.ID || m.Item == into.ID {
				out.Owners = append(out.Owners, m)
			}
		}
	}
	// Its refs lead nowhere from here now. Left to lead through this item, they
	// would find the work again if it came back, whoever has the ref by then.
	was, err := t.RefsOf(it.ID)
	if err != nil {
		return err
	}
	for _, r := range was {
		if err := t.unref(it, r); err != nil {
			return err
		}
	}
	t.scrub(it)
	it.JoinedInto = into.ID
	// From any state, a folded one too: it is a signpost now.
	it.Status = Dropped
	if it.ClosedAt == 0 {
		it.ClosedAt = t.now.Unix()
	}
	it.PurgeAfter = t.now.Add(keepClosed).Unix()
	return nil
}

// forget takes off what somebody wrote about the item as a whole. They had
// read events that are no longer on it, and that may be another company's.
func (t *tx) forget(it *Item) {
	it.Summary, it.NextStep, it.Outcome = "", "", ""
	if it.WaitingFor != "" {
		it.WaitingFor = "not known: events were taken off this item"
	}
	t.touch(it)
}

// named makes sure that an item is called after one of its own events, and has
// its arrival: the one it began with may have been taken off it.
func (t *tx) named(it *Item, events []store.WorkEventRow) error {
	var oldest store.WorkEventRow
	for _, ev := range events {
		if ev.Place == it.Arrival.placeHash() && ev.Title == it.Title {
			return nil
		}
		if ev.Place != "" {
			oldest = ev // the newest come first
		}
	}
	if oldest.Place == "" {
		return nil
	}
	_, p, err := t.leads(oldest.Place)
	if err != nil || p.Arrival == nil {
		return err
	}
	it.Arrival, it.Audience = *p.Arrival, oldest.Audience
	if oldest.Title != "" {
		it.Title = oldest.Title
	}
	t.touch(it)
	return nil
}

// alsoCarried adds the facts these events brought that the rows do not have:
// a ref names one event, and others may have brought it too.
func alsoCarried(rows []store.WorkRefRow, events []store.WorkEventRow) []store.WorkRefRow {
	had := len(rows)
	for i := len(events) - 1; i >= 0; i-- { // oldest first
		if How(events[i].How) == Unsure {
			continue // it gives its item nothing until it is settled
		}
		var refs []Ref
		_ = json.Unmarshal([]byte(events[i].Refs), &refs)
		how := Fact
		if How(events[i].How) == Judged {
			how = Judged // somebody thought that the event belongs here, so its refs do no more
		}
		for _, r := range refs {
			h := hashOf(r.Key)
			at := slices.IndexFunc(rows, func(k store.WorkRefRow) bool { return k.Kind == r.Kind && k.Hash == h })
			row := store.WorkRefRow{Kind: r.Kind, Hash: h, Ref: r.Key, How: string(how), EventID: events[i].EventID}
			if at < 0 {
				rows = append(rows, row)
			} else if at >= had && how == Fact && How(rows[at].How) == Judged {
				rows[at] = row
			}
		}
	}
	return rows
}

// claimFacts gives a live item the facts its events brought that lead nowhere,
// or to an item that is closed. Without that, a closed item it shares one with
// could come back beside it. Another live one is joined, as in bring.
func (t *tx) claimFacts(it *Item) error {
	if !it.Status.Live() {
		return nil
	}
	rows, err := t.RefsOf(it.ID)
	if err != nil {
		return err
	}
	events, err := t.WorkTx.Events(it.ID, "", 0)
	if err != nil {
		return err
	}
	for _, r := range alsoCarried(rows, events)[len(rows):] {
		if err := t.bring(it, r, ""); err != nil {
			return err
		}
	}
	return nil
}

// unref takes a ref off an item. The row stays, leading nowhere, so that its
// revisions go on; its copy leaves GitLoom.
func (t *tx) unref(it *Item, r store.WorkRefRow) error {
	was := r.Rev
	r.ItemID, r.EventID, r.Rev = "", "", was+1
	if err := t.PutRef(r, was); err != nil {
		return err
	}
	t.touch(it)
	return t.queueRef(r, t.now.Unix(), t.now.Add(keepClosed).Unix())
}

func less[T any](all, gone []T, key func(T) string) []T {
	drop := map[string]bool{}
	for _, g := range gone {
		drop[key(g)] = true
	}
	var out []T
	for _, a := range all {
		if !drop[key(a)] {
			out = append(out, a)
		}
	}
	return out
}

// scrub leaves only the id and where it leads: the rest belongs to another
// boundary now.
func (t *tx) scrub(it *Item) {
	epoch := it.Epoch
	if it.Owner.Kind != "" {
		epoch++
	}
	*it = Item{ID: it.ID, Rev: it.Rev, Boundary: it.Boundary, Audience: AudienceOperator, Kind: it.Kind, Status: it.Status,
		Title: "moved when the company map changed", Epoch: epoch, JoinedInto: it.JoinedInto, Moved: true, Refs: []Ref{},
		LastEvent: LastEvent{At: it.LastEvent.At}, CreatedAt: it.CreatedAt, ClosedAt: it.ClosedAt, PurgeAfter: it.PurgeAfter, V: 1}
	t.touch(it)
}

// land puts work that was item from into n's boundary: on the live item a fact
// there says is the same, and otherwise as n itself.
func (t *tx) land(n *Item, from string, refs []store.WorkRefRow, events []store.WorkEventRow, notes []store.WorkNoteRow) (*Item, error) {
	into, err := t.twin(n, from, refs)
	if err != nil {
		return nil, err
	}
	if into != nil {
		t.absorb(into, n, from)
	} else {
		into = n
		created := n.CreatedAt
		t.add(n)
		if created != 0 {
			n.CreatedAt = created
		}
	}
	// What says that two are different comes first.
	object := func(r store.WorkRefRow) int {
		if (r.Kind == RefPR || r.Kind == RefAlarm) && How(r.How) != Judged {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(refs, func(a, b store.WorkRefRow) int { return object(a) - object(b) })
	for _, r := range refs {
		if err := t.bring(into, r, from); err != nil {
			return nil, err
		}
	}
	for _, ev := range events {
		if err := t.MoveEvent(ev.EventID, into.Boundary, into.ID); err != nil {
			return nil, err
		}
	}
	for _, r := range notes {
		if err := t.moveNote(r, into.Boundary, into.ID); err != nil {
			return nil, err
		}
	}
	return into, nil
}

// twin is the live item in n's boundary that has one of these refs as a fact
// and may be joined, nil for none. The one with the same PR or alarm counts
// before one that shares only a thread.
func (t *tx) twin(n *Item, from string, refs []store.WorkRefRow) (*Item, error) {
	if !n.Status.Live() {
		return nil, nil
	}
	var facts []Ref
	for _, r := range refs {
		if How(r.How) != Judged {
			facts = append(facts, Ref{Kind: r.Kind, Key: r.Ref})
		}
	}
	var best *Item
	object := false
	for _, r := range facts {
		row, ok, err := t.Ref(n.Boundary, r.Kind, hashOf(r.Key))
		if err != nil {
			return nil, err
		}
		if !ok || How(row.How) == Judged || row.ItemID == from {
			continue
		}
		it, err := t.holder(row)
		if err != nil {
			return nil, err
		}
		if it == nil || it.ID == from || !it.Status.Live() || contains(it.NotSame, from) || t.apart(it, n) {
			continue
		}
		if other, err := t.differs(facts, it); err != nil {
			return nil, err
		} else if other {
			continue
		}
		isObject := r.Kind == RefPR || r.Kind == RefAlarm
		if best == nil || isObject && !object || isObject == object && it.LastEvent.At > best.LastEvent.At {
			best, object = it, isObject
		}
	}
	return best, nil
}

// apart reports that a person said these are two pieces of work. The ids they
// said it of may have been joined or moved since.
func (t *tx) apart(a, b *Item) bool {
	for _, two := range [][2]*Item{{a, b}, {b, a}} {
		for _, id := range two[0].NotSame {
			if id == two[1].ID {
				return true
			}
			if it, err := t.current(id); err == nil && it.ID == two[1].ID {
				return true
			}
		}
	}
	return false
}

// holder is the item a ref leads to within the ref's own boundary, nil when
// it is gone or has moved to another.
func (t *tx) holder(row store.WorkRefRow) (*Item, error) {
	it, err := t.current(row.ItemID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil || it.Boundary != row.Boundary {
		return nil, err
	}
	if gone, err := t.stray(it); err != nil || gone {
		return nil, err
	}
	return it, nil
}

// stray says that a closed item is another company's since the map changed,
// and has not followed yet: closed items do so in a transaction of their own.
// Until then it must not come back, or be joined, where it is.
func (t *tx) stray(it *Item) (bool, error) {
	if it.Status.Live() {
		return false, nil
	}
	events, err := t.WorkTx.Events(it.ID, "", 0)
	if err != nil {
		return false, err
	}
	seen := map[string]bool{}
	for _, ev := range events {
		if seen[ev.Place] {
			continue
		}
		seen[ev.Place] = true
		if b, _, err := t.leads(ev.Place); err != nil {
			return false, err
		} else if b != "" && b != it.Boundary {
			return true, nil
		}
	}
	return false, nil
}

func (t *tx) notStray(it *Item) error {
	gone, err := t.stray(it)
	if err == nil && gone {
		err = fmt.Errorf("%w: the company map changed and %s is about to move with it; try again after the next sweep", ErrState, it.ID)
	}
	return err
}

// bring gives an item a ref that work it took over had. A live item gets it
// from an old one, and a fact from a judgement. When a live item has the
// same fact, or one that finished a short while ago, that is the same work too
// and is joined; what may not be joined is linked.
func (t *tx) bring(into *Item, r store.WorkRefRow, from string) error {
	row, ok, err := t.Ref(into.Boundary, r.Kind, r.Hash)
	if err != nil {
		return err
	}
	var has *Item
	if ok && row.ItemID != from {
		if has, err = t.holder(row); err != nil {
			return err
		}
	}
	fact := How(r.How) != Judged
	switch {
	case has == nil:
	case has.ID == into.ID:
		if row.ItemID == into.ID && (!fact || How(row.How) != Judged) {
			return nil
		}
	case fact && How(row.How) != Judged && into.Status.Live() && has.Status != Folding && !t.lapsed(has):
		same := !t.apart(into, has)
		if same && r.Kind != RefPR && r.Kind != RefAlarm {
			// A thread can have the work of two PRs in it. The same PR is the
			// same work, whatever else either of them stands for: into may not
			// have got back all its refs yet.
			theirs, err := t.refsOf(has)
			if err != nil {
				return err
			}
			other, err := t.differs(theirs, into)
			if err != nil {
				return err
			}
			same = !other
		}
		if same {
			return t.join(has, into)
		}
		t.relate(into, has, 1, r.EventID)
		if has.Status.Live() {
			return nil
		}
	case into.Status.Live() && (!has.Status.Live() || fact && How(row.How) == Judged):
		t.relate(into, has, 1, r.EventID)
	default:
		t.relate(into, has, 1, r.EventID)
		return nil
	}
	return t.setRef(into, Ref{Kind: r.Kind, Key: r.Ref}, How(r.How), r.EventID, row)
}

// moveNote gives a note to another item, in another boundary if need be. The
// old copy ends without its text.
func (t *tx) moveNote(r store.WorkNoteRow, boundary, item string) error {
	var n Note
	if err := json.Unmarshal([]byte(r.Doc), &n); err != nil {
		return err
	}
	if n.Boundary == boundary {
		n.Item = item
		return t.putNote(&n)
	}
	old := n
	old.Text, old.ExpiresAt = "", min(old.ExpiresAt, t.now.Unix())
	if err := t.putNote(&old); err != nil {
		return err
	}
	n.ID, n.Boundary, n.Item, n.Rev = newID("n_", t.now), boundary, item, 0
	return t.putNote(&n)
}

// relink makes the links between items that moved, now that all have, and
// takes links to items of another boundary off those that stayed.
func (t *tx) relink(links []link, from map[string]bool, live bool, moved map[string]string) error {
	now := func(id string) string {
		if to := moved[id]; to != "" {
			return to
		}
		return id
	}
	for _, l := range links {
		for _, r := range l.to {
			other, err := t.current(now(r.Item))
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			t.relate(l.of, other, r.P, r.Event)
		}
		var apart []string
		for _, n := range l.of.NotSame {
			if n = now(n); n != l.of.ID && !contains(apart, n) {
				apart = append(apart, n)
			}
		}
		l.of.NotSame = apart
		t.touch(l.of)
	}
	if !live || len(moved) == 0 {
		return nil
	}
	for b := range from {
		f := store.WorkItemFilter{Boundary: b, Statuses: liveNames}
		rows, err := t.Items(f)
		if err != nil {
			return err
		}
		for _, row := range rows {
			it, err := t.item(row.ID)
			if err != nil {
				return err
			}
			var stale []Related
			keep := []Related{}
			for _, r := range it.Related {
				if moved[r.Item] != "" {
					stale = append(stale, r)
				} else {
					keep = append(keep, r)
				}
			}
			if len(stale) == 0 {
				continue
			}
			it.Related = keep
			t.touch(it)
			for _, r := range stale {
				if other, err := t.current(moved[r.Item]); err == nil {
					t.relate(it, other, r.P, r.Event) // only within the boundary
				} else if !errors.Is(err, ErrNotFound) {
					return err
				}
			}
		}
	}
	return nil
}

// rehomeNotes moves the notes of a boundary that hang on no item. Such a note
// does not say which place it came from, so it moves only when every place
// that ever led to the boundary leads to one other now.
func (t *tx) rehomeNotes(boundary string) error {
	rows, err := t.PlacesIn(boundary)
	if err != nil {
		return err
	}
	to := ""
	for _, r := range rows {
		b, _, err := t.leads(r.Place)
		if err != nil {
			return err
		}
		if b == boundary || to != "" && b != to {
			return nil
		}
		to = b
	}
	if to == "" {
		return nil
	}
	notes, err := t.NotesOf(boundary, "", "", t.now.Unix(), 0)
	if err != nil {
		return err
	}
	for _, n := range notes {
		if n.ItemID == "" {
			if err := t.moveNote(n, to, ""); err != nil {
				return err
			}
		}
	}
	return nil
}

// settleClosed moves the closed items a change of the map left behind.
func (e *Engine) settleClosed(ctx context.Context, ref string) (left bool, err error) {
	for {
		moved := 0
		err = e.change(ctx, func(t *tx) (err error) {
			moved, left, err = t.settle(ref, false, &Remapped{Items: map[string]string{}})
			return
		})
		if err != nil || moved == 0 {
			return left, err
		}
	}
}

// settleAll finishes what a change of the map began: closed items, what a
// crash left, and what another process placed while the map changed.
func (e *Engine) settleAll(ctx context.Context) error {
	var rows []store.WorkMapRow
	if err := e.read(ctx, func(t *tx) (err error) {
		rows, err = t.UnsettledMap()
		return
	}); err != nil {
		return err
	}
	for _, r := range rows {
		if err := e.change(ctx, func(t *tx) error {
			_, _, err := t.settle(r.Ref, true, &Remapped{Items: map[string]string{}})
			return err
		}); err != nil {
			return err
		}
		left, err := e.settleClosed(ctx, r.Ref)
		if err != nil {
			return err
		}
		if left || absent(e.o.Now(), r.SeenAt) < settleFor {
			continue
		}
		if err := e.change(ctx, func(t *tx) error {
			row, ok, err := t.Mapped(r.Hash)
			if err != nil || !ok || row.Rev != r.Rev {
				return err // mapped again since
			}
			row.Rev, row.Unsettled = row.Rev+1, false
			return t.PutMapped(row, r.Rev)
		}); err != nil {
			return err
		}
	}
	return nil
}
