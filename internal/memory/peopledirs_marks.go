package memory

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// What memory keeps beside a fact, by the document it is in: that it is no
// longer so, or still to be compared (KARMAX_MEMORY_FACTS), when it was said,
// and what it used to say. A move copies all of it in the transaction that
// queues the fact for its new place, and drops it from the old place only when
// the fact has left it. So between the two it is on both, never on neither. It
// goes with the fact whether the switch is on or not: without rows there is
// nothing to do, and with some from before it was turned off they stay true.

// MoveOf says on a move's own writes which document is at the other end, and
// which facts they are about, by hash.
type MoveOf struct {
	Other string   `json:"other"`
	Facts []string `json:"facts"`
}

// Dated is when a fact was said, and when it ends, as store.SaidRow has it.
type Dated struct {
	At    int64 `json:"at"`
	Until int64 `json:"until,omitempty"`
}

// ErrEnds: a move would change when what it moves ends.
var ErrEnds = errors.New("memory: the move would change when it ends")

// sameEnds is ErrEnds for a move between a place that ends and one that does
// not, or that ends another day: the store ends a document as a whole, and only
// under incidents/.
func sameEnds(file, to string, src, dst *MemoryEntry) error {
	end := func(path string, e *MemoryEntry) time.Time {
		if e == nil || !endsAsAWhole(path) || staysFor(e.ends) {
			return time.Time{}
		}
		return e.ends
	}
	one := func(a, b time.Time) bool {
		if a.IsZero() || b.IsZero() || endsExactly() {
			return a.IsZero() && b.IsZero() || oneEnd(a, b)
		}
		return a.Sub(b).Abs() < 25*time.Hour // written as whole days
	}
	has := end(file, src)
	if !has.IsZero() && !endsAsAWhole(to) {
		return fmt.Errorf("%w: %s ends on %s, and %s stays", ErrEnds, file, has.Format(time.DateOnly), to)
	}
	if dst != nil && !one(has, end(to, dst)) {
		return fmt.Errorf("%w: %s and %s do not end on one day", ErrEnds, file, to)
	}
	return nil
}

func markIDs(r store.MarkRow) string {
	if r.Kind == store.MarkEdited {
		return editedID(r)
	}
	return markID(r)
}

// carried is what goes with these facts from one document to another, nil for
// nothing. With was, of an undo, it leaves out what the place had of its own.
func (m *Manager) carried(file, to string, texts []string, was *Standing) (*store.NoteChange, error) {
	from, dst, moving := docKey(m.namespace, file), docKey(m.namespace, to), hashesOf(texts)
	own := map[string]bool{}
	if was != nil {
		for _, id := range was.Own {
			own[id] = true
		}
	}
	c := &store.NoteChange{Namespace: m.namespace, Seen: -1, At: max(m.nowFor().UnixMilli(), 1)}
	said, err := m.db.SaidIn([]string{from})
	if err != nil {
		return nil, err
	}
	for _, r := range said {
		if !moving[r.Fact] {
			continue
		}
		if was != nil {
			// The later of two dates stands where both places had the fact;
			// each gets its own back unless it was told again since.
			had, ok := was.Dated[r.Fact]
			at, held := was.HeldDated[r.Fact]
			if ok && r.At == max(had.At, at.At) {
				r.At, r.Until = had.At, had.Until
			} else if !ok && held && r.At == at.At {
				continue
			}
		}
		if r.Open < 0 {
			r.Open = c.At // an edit under way: compared at the new place
		}
		r.ID, r.Doc, r.Path = saidID(dst, r.Fact), dst, to
		c.Said = append(c.Said, r)
	}
	marks, err := m.db.MarksOn([]string{from})
	if err != nil {
		return nil, err
	}
	for _, r := range marks {
		older, newer := r.Old.Doc == from && moving[r.Old.Fact], r.New.Doc == from && moving[r.New.Fact]
		if own[r.ID] {
			continue
		}
		// The sentence it is set against may stay, or go at another time.
		for _, v := range [][2]bool{{older, false}, {false, newer}, {older, newer}} {
			if x := r; v[0] || v[1] {
				if v[0] {
					x.Old.Doc, x.Old.Path = dst, to
				}
				if v[1] {
					x.New.Doc, x.New.Path = dst, to
				}
				x.ID = markIDs(x)
				if slices.ContainsFunc(c.Marks, func(y store.MarkRow) bool { return y.ID == x.ID }) {
					continue
				}
				c.Marks = append(c.Marks, x)
				if x.Undone != 0 {
					c.Undo = append(c.Undo, x.ID)
				}
			}
		}
	}
	names, err := m.db.FactNames(m.namespace)
	if err != nil {
		return nil, err
	}
	if was != nil { // as they were, where both places had them
		names = append(slices.Clone(was.Names), names...)
	}
	for _, n := range names {
		if n.Kind != nameEnded && n.Kind != nameOpen || n.Name != from || own[n.ID] ||
			slices.ContainsFunc(c.Names, func(x store.NameRow) bool { return x.ID == nameAt(n, dst, to).ID }) || !slices.ContainsFunc(texts, func(t string) bool { return namesText(n, t) }) {
			continue
		}
		c.Names = append(c.Names, nameAt(n, dst, to))
	}
	if c.History, err = m.historyFor(from, dst, moving, own); err != nil {
		return nil, err
	}
	if len(c.Said)+len(c.Marks)+len(c.Names)+len(c.History) == 0 {
		return nil, nil
	}
	return c, nil
}

func (m *Manager) nowFor() time.Time {
	if f := m.rules(); f != nil {
		return f.now()
	}
	return time.Now()
}

func namesText(n store.NameRow, text string) bool {
	return !said([]store.NameRow{{Means: n.Means, At: 1}}, text).IsZero()
}

// nameAt is a row on a plain memory, for the same words in another document.
func nameAt(n store.NameRow, doc, path string) store.NameRow {
	n.Name, n.ID = doc, shortHash(nameEnded, doc, factHash(n.Means))
	if n.Kind == nameOpen {
		n.ID, n.Boundary = shortHash(nameOpen, n.ID), path
	}
	return n
}

// historyFor is what these facts used to say, for a document that does not have
// it yet.
func (m *Manager) historyFor(from, to string, facts, own map[string]bool) (out []store.MemoryHistoryRow, err error) {
	rows, err := m.db.MemoryHistory(from, 1000)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	there, err := m.db.MemoryHistory(to, 1000)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for h := range facts {
		want[h] = true
	}
	for _, r := range rows { // the newest first
		if own[r.ID] || !want[factHash(r.New)] && !want[factHash(r.Old)] {
			continue
		}
		want[factHash(r.Old)] = true
		if slices.ContainsFunc(there, func(x store.MemoryHistoryRow) bool { return sameHistory(x, r) }) {
			continue
		}
		r.ID, r.Doc = shortHash("history", to, r.ID), to
		out = append(out, r)
	}
	return out, nil
}

func sameHistory(a, b store.MemoryHistoryRow) bool {
	return a.At == b.At && a.Old == b.Old && a.New == b.New && a.Why == b.Why
}

// findsMarks notes in a Standing what the move will add to its new place, and
// what that has of its own on the facts it holds already.
func (m *Manager) findsMarks(out *Standing, file, to string, facts []string) error {
	c, err := m.carried(file, to, facts, nil)
	if err != nil {
		return err
	}
	from, dst, moving := docKey(m.namespace, file), docKey(m.namespace, to), hashesOf(facts)
	said, err := m.db.SaidIn([]string{from, dst})
	if err != nil {
		return err
	}
	out.Dated, out.HeldDated = map[string]Dated{}, map[string]Dated{}
	for _, r := range said {
		if moving[r.Fact] && r.Doc == from {
			out.Dated[r.Fact] = Dated{r.At, r.Until}
		} else if moving[r.Fact] {
			out.HeldDated[r.Fact] = Dated{r.At, r.Until}
		}
	}
	marks, err := m.db.MarksOn([]string{dst})
	if err != nil {
		return err
	}
	for _, r := range marks {
		out.Own = append(out.Own, r.ID)
	}
	names, err := m.db.FactNames(m.namespace)
	if err != nil {
		return err
	}
	for _, n := range names {
		if (n.Kind == nameEnded || n.Kind == nameOpen) && n.Name == dst {
			out.Own = append(out.Own, n.ID)
		}
	}
	past, err := m.db.MemoryHistory(dst, 1000)
	if err != nil {
		return err
	}
	for _, r := range past {
		out.Own = append(out.Own, r.ID)
	}
	if c != nil {
		for _, r := range c.Marks {
			out.Brought = append(out.Brought, r.ID)
		}
		for _, n := range c.Names {
			out.Brought = append(out.Brought, n.ID)
		}
		both := func(id string) bool { return slices.Contains(out.Own, id) && slices.Contains(out.Brought, id) }
		for _, n := range c.Names {
			if both(n.ID) {
				out.Names = append(out.Names, n)
			}
		}
		// What both had is neither's alone: the undo leaves it here and takes
		// it back too.
		own := slices.DeleteFunc(slices.Clone(out.Own), both)
		out.Brought = slices.DeleteFunc(out.Brought, both)
		out.Own = own
	}
	slices.Sort(out.Own)
	slices.Sort(out.Brought)
	return nil
}

// unmarked takes off the facts that a place had before a move, and keeps when
// that is undone, what the move put on them.
func (m *Manager) unmarked(file string, stay []string, was Standing) error {
	stay = slices.DeleteFunc(slices.Clone(stay), func(t string) bool { return !was.held(t) })
	if len(stay) == 0 || len(was.Brought)+len(was.HeldDated)+len(was.Dated) == 0 {
		return nil
	}
	doc, on := docKey(m.namespace, file), hashesOf(stay)
	c := store.NoteChange{Namespace: m.namespace, Seen: -1, At: max(m.nowFor().UnixMilli(), 1)}
	marks, err := m.db.MarksByID(was.Brought)
	if err != nil {
		return err
	}
	for _, r := range marks {
		if r.Old.Doc == doc && on[r.Old.Fact] || r.New.Doc == doc && on[r.New.Fact] {
			c.Drop = append(c.Drop, r.ID)
		}
	}
	names, err := m.db.FactNames(m.namespace)
	if err != nil {
		return err
	}
	for _, n := range names {
		if n.Name == doc && slices.Contains(was.Brought, n.ID) && slices.ContainsFunc(stay, func(t string) bool { return namesText(n, t) }) {
			c.Free = append(c.Free, n.ID)
		}
	}
	var undated []store.SaidRow
	said, err := m.db.SaidIn([]string{doc})
	if err != nil {
		return err
	}
	for _, r := range said {
		if had, ok := was.HeldDated[r.Fact]; ok && on[r.Fact] && r.At == max(had.At, was.Dated[r.Fact].At) && (r.At != had.At || r.Until != had.Until) {
			r.At, r.Until = had.At, had.Until
			c.Redate = append(c.Redate, r)
		} else if had, moved := was.Dated[r.Fact]; !ok && moved && on[r.Fact] && r.At == had.At {
			undated = append(undated, r) // it had no date before the move
		}
	}
	if len(c.Drop)+len(c.Free)+len(c.Redate) > 0 {
		if err := m.db.SaveNoteChange(c); err != nil {
			return err
		}
	}
	// A mark made since holds by that date.
	marks, err = m.db.MarksOn([]string{doc})
	if err != nil {
		return err
	}
	var gone []string
	for _, r := range undated {
		if !slices.ContainsFunc(marks, func(x store.MarkRow) bool {
			return x.Undone == 0 && !slices.Contains(c.Drop, x.ID) && (x.Old.Doc == doc && x.Old.Fact == r.Fact || x.New.Doc == doc && x.New.Fact == r.Fact)
		}) {
			gone = append(gone, r.ID)
		}
	}
	return m.db.DropSaid(gone)
}

// moveDone drops from a document what was kept there of facts that have left
// it, once their new place has it. An old handle still tells what a moved fact
// used to say, but after an undo the page does not.
func (m *Manager) moveDone(ctx context.Context, remote *gitloomBackend, file, to string, undo bool) error {
	doc, err := remote.load(ctx, file)
	if err != nil {
		return err
	}
	var texts []string
	if doc != nil {
		texts = textsOf(doc.Content)
	}
	held, from, dst := hashesOf(texts), docKey(m.namespace, file), docKey(m.namespace, to)
	c := store.NoteChange{Namespace: m.namespace, Seen: -1, At: max(m.nowFor().UnixMilli(), 1)}
	marks, err := m.db.MarksOn([]string{from})
	if err != nil {
		return err
	}
	twins := map[string][]string{} // by id
	for _, r := range marks {
		x := r
		if r.Old.Doc == from && !held[r.Old.Fact] {
			x.Old.Doc = dst
		}
		if r.New.Doc == from && !held[r.New.Fact] {
			x.New.Doc = dst
		}
		if x != r {
			twins[markIDs(x)] = append(twins[markIDs(x)], r.ID)
		}
	}
	ids := make([]string, 0, len(twins))
	for id := range twins {
		ids = append(ids, id)
	}
	there, err := m.db.MarksByID(ids)
	if err != nil {
		return err
	}
	for _, r := range there {
		c.Drop = append(c.Drop, twins[r.ID]...)
	}
	names, err := m.db.FactNames(m.namespace)
	if err != nil {
		return err
	}
	has := map[string]bool{}
	for _, n := range names {
		has[n.ID] = true
	}
	for _, n := range names {
		if (n.Kind == nameEnded || n.Kind == nameOpen) && n.Name == from && has[nameAt(n, dst, to).ID] &&
			!slices.ContainsFunc(texts, func(t string) bool { return namesText(n, t) }) {
			c.Free = append(c.Free, n.ID)
		}
	}
	if len(c.Drop)+len(c.Free) > 0 {
		if err := m.db.SaveNoteChange(c); err != nil {
			return err
		}
	}
	said, err := m.db.SaidIn([]string{from})
	if err != nil {
		return err
	}
	var gone []string
	for _, r := range said {
		if !held[r.Fact] && r.Open >= 0 {
			gone = append(gone, r.ID)
		}
	}
	if err := m.db.DropSaid(gone); err != nil || !undo {
		return err
	}
	past, err := m.db.MemoryHistory(from, 1000)
	if err != nil {
		return err
	}
	kept, err := m.db.MemoryHistory(dst, 1000)
	if err != nil {
		return err
	}
	for _, r := range past {
		if held[factHash(r.New)] || held[factHash(r.Old)] || !slices.ContainsFunc(kept, func(x store.MemoryHistoryRow) bool { return sameHistory(x, r) }) {
			continue
		}
		if err := m.db.DropMemoryHistory(r.ID); err != nil {
			return err
		}
	}
	return nil
}

// strays are the facts a move brought to its new place that were corrected or
// forgotten at the old one since, before they left it. Without this the old
// words would stay at the new place. One that somebody else told the new place
// too is theirs.
func (m *Manager) strays(ctx context.Context, remote *gitloomBackend, file, to string, dst *MemoryEntry) ([]string, error) {
	if dst == nil {
		return nil, nil
	}
	since := time.Now().Add(-keepDone).UnixMilli()
	at, err := m.db.MemoryOutboxSince(m.namespace, to, since)
	if err != nil {
		return nil, err
	}
	left, err := m.db.MemoryOutboxSince(m.namespace, file, since)
	if err != nil {
		return nil, err
	}
	rows, brought := readRows(append(at, left...)), map[string]bool{}
	slices.SortFunc(rows, bySeq)
	for _, r := range rows {
		of := r.entry.MoveOf
		switch {
		case r.Path == to && of != nil && of.Other == docKey(m.namespace, file) && r.entry.Moved:
			for _, h := range of.Facts {
				brought[h] = true
			}
		case of != nil && (r.Path == to || of.Other == docKey(m.namespace, to)):
			for _, h := range of.Facts {
				delete(brought, h)
			}
		case r.Path == to:
			told := r.added()
			if r.DoneAt != 0 {
				told = r.was // its words are gone
			}
			for h := range hashesOf(told) {
				delete(brought, h)
			}
		}
	}
	if len(brought) == 0 {
		return nil, nil
	}
	src, err := remote.load(ctx, file)
	if err != nil {
		return nil, err
	}
	if src != nil {
		for _, t := range textsOf(src.Content) {
			delete(brought, factHash(t))
		}
	}
	return slices.DeleteFunc(textsOf(dst.Content), func(t string) bool { return !brought[factHash(t)] }), nil
}

// HeldFromMerge reports which memories, given as they are stored, may not be
// merged: a merge rewrites the words, and what is no longer so, or still to be
// compared, would read as so in the new ones. Without the outbox the originals
// go first, so one that something else is outdated by stays too.
func (m *Manager) HeldFromMerge(handles, texts []string) ([]bool, error) {
	out := make([]bool, len(handles))
	f := m.rules()
	if !f.on() || len(handles) == 0 {
		return out, nil
	}
	docs := make([]string, len(handles))
	for i, h := range handles {
		path, _, _ := strings.Cut(h, "#")
		docs[i] = docKey(m.namespace, path)
	}
	if f.Mode != FactsMark {
		p, err := f.plain(m, TheOperator)
		if err != nil {
			return nil, err
		}
		for i, doc := range docs {
			for _, t := range textsOf(prefixRe.ReplaceAllString(texts[i], "")) {
				out[i] = out[i] || !p.since(doc, t).IsZero() || !said(p.open[doc], t).IsZero()
			}
		}
		return out, nil
	}
	rows, err := m.inForce(slices.Compact(slices.Sorted(slices.Values(docs))))
	if err != nil {
		return nil, err
	}
	waits := m.Waits()
	for i, doc := range docs {
		text := prefixRe.ReplaceAllString(texts[i], "")
		has, cut := hashesOf(textsOf(text)), strings.HasSuffix(strings.TrimSpace(text), "…")
		out[i] = slices.ContainsFunc(rows, func(r store.MarkRow) bool {
			return r.Old.Doc == doc && (cut || has[r.Old.Fact]) || !waits && r.New.Doc == doc && (cut || has[r.New.Fact])
		})
	}
	return out, nil
}

// succeeds has what these memories outdate be outdated by the one saved in
// their place, before they go: with them their marks would hold no more, and
// what they had outdated would read as so again.
func (m *Manager) succeeds(ctx context.Context, entry MemoryEntry, saved Saved, handles []string) error {
	f := m.rules()
	if !f.on() || f.Mode != FactsMark {
		return nil
	}
	going, docs := map[[2]string]bool{}, []string{}
	for _, h := range handles {
		path, _, _ := strings.Cut(h, "#")
		if r, ok, err := m.queuedRow(h); err != nil {
			return err
		} else if ok {
			path = r.Path
		}
		e, err := m.load(ctx, h)
		if isAbsent(err) || errors.Is(err, ErrNotStored) || err == nil && e == nil {
			continue
		} else if err != nil {
			return err
		}
		doc := docKey(m.namespace, path)
		docs = append(docs, doc)
		for _, t := range textsOf(prefixRe.ReplaceAllString(e.Content, "")) {
			going[[2]string{doc, factHash(t)}] = true
		}
	}
	rows, err := m.inForce(docs)
	if err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(r store.MarkRow) bool {
		return !going[[2]string{r.New.Doc, r.New.Fact}] || going[[2]string{r.Old.Doc, r.Old.Fact}]
	})
	if len(rows) == 0 {
		return nil
	}
	path, text := cmp.Or(saved.ID, saved.Of), strings.TrimSpace(prefixRe.ReplaceAllString(entry.Content, ""))
	if saved.State == SaveSame {
		path, text = saved.Of, saved.Was
	}
	if strings.HasPrefix(path, outboxID) {
		r, ok, err := m.queuedRow(path)
		if err != nil {
			return err
		}
		if ok {
			path = r.Path
		}
	}
	path, _, _ = strings.Cut(path, "#")
	doc := docKey(m.namespace, path)
	known, err := m.db.SaidIn([]string{doc})
	if err != nil {
		return err
	}
	c := &store.NoteChange{Namespace: m.namespace, Seen: -1, At: f.now().UnixMilli()}
	now := m.saidOf(f, known, held{path: path, fact: docFact{body: text}, at: f.now()})
	c.Said = []store.SaidRow{now}
	for _, r := range rows {
		if doc == r.Old.Doc && now.Fact == r.Old.Fact {
			continue
		}
		r.Kind, r.At, r.Entry = store.MarkOutdated, c.At, ""
		r.New = store.MarkSide{Doc: doc, Path: path, Fact: now.Fact, Text: text, At: now.At}
		r.ID = markID(r)
		c.Marks = append(c.Marks, r)
	}
	_, _, err = m.write(text, 0, false, func() (Saved, error) { return Saved{}, m.saveNoted(c) })
	return err
}
