package memory

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// A mark lives with its two sentences, so an edit of either note must not lose
// it. Before the edit is written, the marks in force on the note are noted for
// its new words too, as store.MarkEdited: which sentence is outdated stays as it
// was. Then the note waits to be compared like a new one. When it is, a mark on
// a sentence that did not change goes on as it was, and one on a sentence that
// did is made again or not. An edit that a crash cut off is found by arrivals.

// besideOthers, as the fact an edit replaces, is the only one there is, or none.
var besideOthers = &docFact{}

// editing notes what an edit of the memory at handle will make of the marks.
// told is when the new words were said; zero is when the old ones were. They
// take the place of the fact one, or without it of all that is there. locked:
// deciding is held. The edit is written then, and done is called with what came
// of it.
func (m *Manager) editing(ctx context.Context, handle, content string, told time.Time, one *docFact, locked bool) (done func(error)) {
	done = func(error) {}
	f := m.rules()
	if !f.on() || f.Mode != FactsMark {
		return done
	}
	path, c, err := m.edited(ctx, f, handle, content, told, one)
	if err == nil && c != nil {
		save := func() (Saved, error) { return Saved{}, m.saveNoted(c) }
		if locked {
			_, err = save()
		} else {
			_, _, err = m.write(content, 0, false, save)
		}
	}
	if err != nil {
		m.log.Warn("memory: could not note what an edit makes of the marks; those on the changed note are lost", zap.String("path", path), zap.Error(err))
		return done
	}
	if c == nil {
		return done
	}
	ids := make([]string, len(c.Said))
	for i, r := range c.Said {
		ids[i] = r.ID
	}
	return func(failed error) {
		if failed != nil {
			err = m.db.DropSaid(ids)
		} else {
			err = m.db.ArrivedSaid(ids, c.At)
		}
		if err != nil { // arrivals does it then
			m.log.Warn("memory: could not note what came of an edit", zap.String("path", path), zap.Error(err))
		}
	}
}

// edited is the change that goes before an edit, nil when no words are new.
func (m *Manager) edited(ctx context.Context, f *facts, handle, content string, told time.Time, one *docFact) (path string, c *store.NoteChange, err error) {
	path, _, _ = strings.Cut(handle, "#")
	if strings.HasPrefix(path, outboxID) {
		rows, err := m.db.MemoryOutboxByID(path)
		if err != nil || len(rows) == 0 {
			return path, nil, err
		}
		path = rows[0].Path
	} else {
		path, _, _ = strings.Cut(m.placeOf(ctx, handle), "#")
	}
	doc, err := m.load(ctx, handle)
	if err != nil || doc == nil {
		return path, nil, err
	}
	was, is := splitFacts(prefixRe.ReplaceAllString(doc.Content, "")), textsOf(prefixRe.ReplaceAllString(content, ""))
	before, after := map[string]bool{}, hashesOf(is)
	for _, x := range was {
		before[factHash(x.text())] = true
	}
	fresh := slices.DeleteFunc(slices.Clone(is), func(t string) bool { return before[factHash(t)] })
	gone := slices.DeleteFunc(slices.Clone(was), func(x docFact) bool { return after[factHash(x.text())] })
	if one != nil && (one != besideOthers || len(was) > 1) {
		gone = slices.DeleteFunc(gone, func(x docFact) bool { return factHash(x.text()) != factHash(one.text()) })
		for _, x := range was {
			after[factHash(x.text())] = after[factHash(x.text())] || factHash(x.text()) != factHash(one.text())
		}
	}
	if len(fresh) == 0 {
		return path, nil, nil
	}
	key := docKey(m.namespace, path)
	known, err := m.db.SaidIn([]string{key})
	if err != nil {
		return path, nil, err
	}
	c = &store.NoteChange{Namespace: m.namespace, Seen: -1, At: max(f.now().UnixMilli(), 1)}
	said := map[string]store.SaidRow{}
	for _, x := range gone {
		said[factHash(x.text())] = m.saidOf(f, known, held{path: path, fact: x, at: EventTime(*doc)})
	}
	for _, t := range fresh {
		r := store.SaidRow{ID: saidID(key, factHash(t)), Namespace: m.namespace, Doc: key, Path: path, Fact: factHash(t), Open: -c.At}
		if endsAsAWhole(path) {
			r.Until = markSomeDay
		}
		if len(gone) > 0 {
			from := slices.MaxFunc(gone, func(a, b docFact) int { return cmp.Compare(likeness(t, a.text()), likeness(t, b.text())) }).text()
			r.At, r.Until = said[factHash(from)].At, said[factHash(from)].Until
			if !told.IsZero() && !shareSentence(t, from) { // all of it was said now
				r.At = told.UnixMilli()
			}
		} else {
			r.At = c.At
			if !told.IsZero() {
				r.At = told.UnixMilli()
			}
		}
		c.Said = append(c.Said, r)
	}
	if len(gone) == 0 {
		return path, c, nil
	}
	in, err := m.inForce([]string{key})
	if err != nil {
		return path, nil, err
	}
	// next is where a sentence of a note that is gone stands now, or the one
	// that took its place.
	next := func(s *store.MarkSide) (still bool) {
		if s.Doc != key || after[s.Fact] || said[s.Fact].ID == "" {
			return true // the edit does not touch it
		}
		var old []string
		for _, x := range gone {
			if factHash(x.text()) == s.Fact {
				old = Sentences(x.text())
			}
		}
		best := 0.0
		to := *s
		for _, t := range fresh {
			for _, n := range Sentences(t) {
				if factHash(n) == factHash(s.Text) {
					s.Fact = factHash(t)
					return true
				}
				if like := likeness(n, s.Text); like > best && akin(n, s.Text) && !slices.Contains(old, n) {
					best, to.Fact, to.Text = like, factHash(t), n
				}
			}
		}
		*s = to
		return best > 0
	}
	for _, r := range in {
		was, is := r.Old, r.New
		if !next(&r.Old) || !next(&r.New) || r.Old == was && r.New == is {
			continue
		}
		if r.Kind != store.MarkEdited {
			r.Entry = r.ID // the mark it goes by
		}
		r.Kind, r.At = store.MarkEdited, c.At
		r.ID = editedID(r)
		c.Marks = append(c.Marks, r)
	}
	return path, c, nil
}

func editedID(r store.MarkRow) string {
	return shortHash(r.Namespace, r.Kind, r.Old.Doc, r.Old.Fact, factHash(r.Old.Text), r.New.Doc, r.New.Fact, factHash(r.New.Text))[:16]
}

func likeness(a, b string) float64 { return matchScore(a, b) + matchScore(b, a) }

func shareSentence(a, b string) bool {
	have := Sentences(b)
	return slices.ContainsFunc(Sentences(a), func(s string) bool { return slices.Contains(have, s) })
}

// inForce are the marks on these documents that say a sentence is outdated, the
// outdated one as Old.
func (m *Manager) inForce(docs []string) ([]store.MarkRow, error) {
	rows, err := m.db.MarksOn(docs)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	said, again, err := m.saidFor(rows)
	if err != nil {
		return nil, err
	}
	now := m.rules().now().UnixMilli()
	var out []store.MarkRow
	for _, r := range rows {
		if r, ok := inOrder(r, said, again, now); ok {
			out = append(out, r)
		}
	}
	return out, nil
}

// saidFor are the notes these marks are on, and when a sentence of one was said
// again in a note that was not kept.
func (m *Manager) saidFor(rows []store.MarkRow) (said map[string]store.SaidRow, again map[sentence]int64, err error) {
	var docs []string
	for _, r := range rows {
		docs = append(docs, r.Old.Doc, r.New.Doc)
	}
	slices.Sort(docs)
	got, err := m.db.SaidIn(slices.Compact(docs))
	if err != nil {
		return nil, nil, err
	}
	said = map[string]store.SaidRow{}
	for _, r := range got {
		said[r.ID] = r
	}
	return said, saidAgain(rows), nil
}

func saidAgain(rows []store.MarkRow) map[sentence]int64 {
	again := map[sentence]int64{}
	for _, r := range rows {
		if r.Kind == store.MarkSame && r.Undone == 0 {
			k := sentence{r.Old.Doc, r.Old.Fact, factHash(r.Old.Text)}
			again[k] = max(again[k], r.New.At)
		}
	}
	return again
}

// inOrder is a mark with the outdated sentence as Old, both dated by when they
// were last said. ok is false when it does not hold: a note is gone, or over.
func inOrder(r store.MarkRow, said map[string]store.SaidRow, again map[sentence]int64, now int64) (_ store.MarkRow, ok bool) {
	a, ok := said[saidID(r.Old.Doc, r.Old.Fact)]
	b, ok2 := said[saidID(r.New.Doc, r.New.Fact)]
	if r.Undone != 0 || r.Kind == store.MarkSame || r.Kind == store.MarkAlike || !ok || !ok2 || a.Until > 0 && a.Until <= now || b.Until > 0 && b.Until <= now {
		return r, false
	}
	r.Old.At = max(a.At, again[sentence{r.Old.Doc, r.Old.Fact, factHash(r.Old.Text)}])
	r.New.At = max(b.At, again[sentence{r.New.Doc, r.New.Fact, factHash(r.New.Text)}])
	if r.Kind != store.MarkEdited { // of that one the order is known
		if !over(r.Old.At, a.Until, r.New.At, b.Until) {
			return r, false
		}
		if r.New.At < r.Old.At {
			r.Old, r.New, a, b = r.New, r.Old, b, a
		}
	}
	// Nobody knows yet that a note on its way is there. What is shown is.
	return r, b.Open >= 0
}

// andHeld are the notes of both, each once.
func andHeld(near, with []held) []held {
	for _, h := range with {
		if !slices.ContainsFunc(near, func(x held) bool { return x.path == h.path && factHash(x.fact.text()) == factHash(h.fact.text()) }) {
			near = append(near, h)
		}
	}
	return near
}

// alikeTo are the other notes' sentences that say what this one does, as far as
// the model said so when they were kept, and that this note may speak for.
func (m *Manager) alikeTo(f *facts, s store.MarkSide, by MemoryEntry) (out []store.MarkSide, err error) {
	seen := []store.MarkSide{s}
	is := func(a store.MarkSide) func(store.MarkSide) bool {
		return func(b store.MarkSide) bool { return a.Doc == b.Doc && factHash(a.Text) == factHash(b.Text) }
	}
	for i := 0; i < len(seen) && len(seen) <= markAlikes; i++ {
		rows, err := m.db.MarksOn([]string{seen[i].Doc})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.Kind != store.MarkAlike {
				continue
			}
			other := r.New
			if is(seen[i])(r.New) {
				other = r.Old
			} else if !is(seen[i])(r.Old) {
				continue
			}
			if !slices.ContainsFunc(seen, is(other)) {
				seen = append(seen, other)
			}
		}
	}
	if len(seen) == 1 {
		return nil, nil
	}
	var docs, paths []string
	for _, x := range seen[1:] {
		docs, paths = append(docs, x.Doc), append(paths, x.Path)
	}
	said, err := m.db.SaidIn(docs)
	if err != nil {
		return nil, err
	}
	from, err := m.factSources(paths)
	if err != nil {
		return nil, err
	}
	for _, x := range seen[1:] {
		i := slices.IndexFunc(said, func(r store.SaidRow) bool { return r.Doc == x.Doc && r.Fact == x.Fact })
		if i >= 0 && f.replaces(by.Source)(from[x.Doc][x.Fact]) { // it is still there
			x.At = max(x.At, said[i].At)
			out = append(out, x)
		}
	}
	return out, nil
}

// samePair reports two marks on the same two sentences, whichever came first.
func samePair(a, b store.MarkRow) bool {
	is := func(x, y store.MarkSide) bool { return x.Doc == y.Doc && factHash(x.Text) == factHash(y.Text) }
	return is(a.Old, b.Old) && is(a.New, b.New) || is(a.Old, b.New) && is(a.New, b.Old)
}

// onNow is a mark of a pair, on the notes that another of the pair is on.
func onNow(r, at store.MarkRow) store.MarkRow {
	for _, s := range []*store.MarkSide{&r.Old, &r.New} {
		for _, to := range []store.MarkSide{at.Old, at.New} {
			if s.Doc == to.Doc && factHash(s.Text) == factHash(to.Text) {
				s.Path, s.Fact, s.At = to.Path, to.Fact, to.At
			}
		}
	}
	return r
}

// editsOf are the marks that wait for this note to be compared: those that go on
// as they were, as no word of theirs changed, and the notes the others are on,
// which it is to be compared with. ids are all of them.
func (m *Manager) editsOf(ctx context.Context, f *facts, n store.SaidRow) (ids []string, stay []store.MarkRow, with []held, err error) {
	rows, err := m.db.MarksOn([]string{n.Doc})
	if err != nil {
		return nil, nil, nil, err
	}
	for _, r := range rows {
		mine := func(s store.MarkSide) bool { return s.Doc == n.Doc && s.Fact == n.Fact }
		if r.Kind != store.MarkEdited || !mine(r.Old) && !mine(r.New) {
			continue
		}
		ids = append(ids, r.ID)
		if i := slices.IndexFunc(rows, func(x store.MarkRow) bool { return x.Kind == store.MarkOutdated && x.Undone == 0 && samePair(x, r) }); i >= 0 {
			stay = append(stay, onNow(rows[i], r))
			continue
		}
		other := r.New
		if mine(r.New) {
			other = r.Old
		}
		doc, err := m.load(ctx, other.Path)
		if err != nil && !isAbsent(err) && !errors.Is(err, ErrNotStored) {
			return nil, nil, nil, err
		}
		if err != nil || doc == nil {
			continue
		}
		for _, x := range splitFacts(prefixRe.ReplaceAllString(doc.Content, "")) {
			if factHash(x.text()) == other.Fact {
				with = append(with, held{path: other.Path, fact: x, at: EventTime(*doc)})
			}
		}
	}
	return ids, stay, with, nil
}

// repeats are the held notes that say every sentence of a text already, each
// word for word. None, if one sentence is said nowhere: then the whole text is
// kept, whatever the model says of it.
func repeats(text string, near []held, stays func(held) bool) (of []held, by []store.MarkRow) {
	for _, s := range Sentences(text) {
		words, found := plainWords(s), false
		for _, h := range near {
			if len(words) == 0 || !stays(h) {
				continue
			}
			have := Sentences(h.fact.text())
			if i := slices.IndexFunc(have, func(x string) bool { return slices.Equal(words, plainWords(x)) }); i >= 0 {
				of, found = append(of, h), true
				by = append(by, store.MarkRow{Kind: store.MarkSame, Old: store.MarkSide{Text: have[i]}, New: store.MarkSide{Text: s}})
				break
			}
		}
		if !found {
			return nil, nil
		}
	}
	return of, by
}

// heldBack completes the mark that says why a note was not kept.
func (m *Manager) heldBack(f *facts, r store.MarkRow, h held, e MemoryEntry, at time.Time) (store.MarkRow, error) {
	entry, err := jsonOf(e)
	if err != nil {
		return r, err
	}
	path, text := m.markPath(e), prefixRe.ReplaceAllString(e.Content, "")
	r.Namespace, r.P, r.Question, r.Entry, r.At = m.namespace, 1, "word for word", entry, f.now().UnixMilli()
	r.Old.Doc, r.Old.Path, r.Old.Fact, r.Old.At = docKey(m.namespace, h.path), h.path, factHash(h.fact.text()), h.at.UnixMilli()
	r.New.Doc, r.New.Path, r.New.Fact, r.New.At = docKey(m.namespace, path), path, factHash(text), at.UnixMilli()
	r.ID = markID(r)
	return r, nil
}

// keptBack takes the mark r of a note that was not kept back, with the others
// of the same note, and keeps the note, unless it is held in these words as it
// is. It returns the ids.
func (m *Manager) keptBack(ctx context.Context, r store.MarkRow, e MemoryEntry) (ids []string, err error) {
	rows, err := m.db.MarksOn([]string{r.New.Doc})
	if err != nil {
		return nil, err
	}
	for _, x := range rows {
		if x.Kind == store.MarkSame && x.Undone == 0 && x.New.Doc == r.New.Doc && x.New.Fact == r.New.Fact {
			ids = append(ids, x.ID)
		}
	}
	known, err := m.db.SaidIn([]string{r.Old.Doc})
	if err != nil {
		return nil, err
	}
	there := slices.ContainsFunc(known, func(s store.SaidRow) bool { return s.Fact == r.Old.Fact })
	whole := r.Old.Fact == factHash(r.Old.Text) && wordForWord(e.Content, r.Old.Text)
	_, _, err = m.write(cmp.Or(e.Content, r.New.Text), 0, false, func() (Saved, error) {
		c := &store.NoteChange{Namespace: m.namespace, Seen: -1, Undo: ids, At: time.Now().UnixMilli()}
		if there && whole {
			return Saved{}, m.saveNoted(c)
		}
		c.Said = m.saidRows(m.markPath(e), e.Content, time.UnixMilli(r.New.At), endOf(e), 0)
		return m.addWith(e, c)
	})
	if err != nil {
		return nil, fmt.Errorf("memory: undo: %w", err)
	}
	return ids, nil
}
