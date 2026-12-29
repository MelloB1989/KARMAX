package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// KARMAX_MEMORY_FACTS=mark. Every note is kept as it was written, and beside
// the notes stands what the decision model thinks of them: a mark says that two
// sentences cannot both be so. It changes neither. Which of the two is outdated
// is worked out when they are read, from when each was last said, and only while
// both notes are there. So a note that arrives late is itself the outdated one,
// a value that comes back is current again, and forgetting a note takes with it
// what it said of others.
//
// A note that says nothing new is not kept: its words and its date are, in a
// mark of its own kind, and undoing that keeps the note after all.

// Judge is a Reconciler that says of every candidate what the fact makes of
// it, and can be asked about two sentences alone.
type Judge interface {
	Reconciler
	// Judge answers for each candidate it has something to say of. How sure it
	// is of one answer says nothing of the others.
	Judge(ctx context.Context, fact MemoryEntry, held []Candidate) ([]Decision, error)
	// BothTrue reports whether both sentences can be true at the same time.
	BothTrue(ctx context.Context, one, other Candidate) (both bool, p float64, err error)
}

const (
	markSure    = 0.9 // what either question must be answered with
	markMost    = 3   // marks one note may make
	markAlikes  = 8   // sentences that say the same, asked of when one is over
	markSaid    = 10  // sentences shown with the first question
	markDepth   = 8   // how far a chain of changes is followed
	markText    = 220 // of a sentence in another's line
	markSomeDay = -1  // it ends, on a day not known
)

const (
	earlierUntil = "Earlier (until "
	earlierNow   = "), now: "
	earlierWas   = " Before: "
)

func saidID(doc, fact string) string { return shortHash("said", doc, fact) }

// saidRows are the notes a text is kept as in a document: one, but for a text
// with headings of its own.
func (m *Manager) saidRows(path, text string, at time.Time, ends, waiting int64) []store.SaidRow {
	doc := docKey(m.namespace, path)
	var out []store.SaidRow
	for fact := range hashesOf(textsOf(prefixRe.ReplaceAllString(text, ""))) {
		out = append(out, store.SaidRow{ID: saidID(doc, fact), Namespace: m.namespace, Doc: doc, Path: path, Fact: fact, At: at.UnixMilli(), Until: ends, Open: waiting})
	}
	return out
}

// markPath is the document an entry is filed in.
func (m *Manager) markPath(e MemoryEntry) string {
	if m.HasRemote() {
		return PathFor(e, nil)
	}
	return e.ID
}

func endOf(e MemoryEntry) int64 {
	if e.ExpiresAt == nil {
		return 0
	}
	return e.ExpiresAt.UnixMilli()
}

// saidAt is when what a note says was said.
func (f *facts) saidAt(e MemoryEntry) time.Time {
	if at := EventTime(e); !at.IsZero() && !at.After(f.now()) {
		return at
	}
	return f.now()
}

// marked is what a note makes of those held, near being those: it is kept with
// its marks, or is not when it says nothing new.
func (m *Manager) marked(ctx context.Context, f *facts, e MemoryEntry, near []held) (v verdict, err error) {
	at := f.saidAt(e)
	others, err := m.othersNoted()
	if err != nil {
		return v, err
	}
	j, err := m.opinion(ctx, f, e, near, at, "", false)
	if err != nil {
		return v, err
	}
	v.do = func() (saved Saved, err error) {
		c, err := m.change(f, others)
		if err != nil {
			return saved, err
		}
		c.Said, c.Marks, c.Free = j.held, j.marks, e.frees
		if j.same != nil {
			saved = Saved{State: SaveSame, Of: j.same.path, Was: j.same.fact.text()}
			if err = m.saveNoted(c); err == nil {
				m.nowSays(j.same.path, j.same.fact.text())
			}
		} else {
			waiting := int64(0)
			if j.open {
				waiting = c.At
			}
			c.Said = append(c.Said, m.saidRows(m.markPath(e), e.Content, at, endOf(e), waiting)...)
			saved, err = m.addWith(e, c)
			if i := slices.IndexFunc(j.marks, func(r store.MarkRow) bool { return r.Kind == store.MarkOutdated && r.Old.At <= r.New.At }); i >= 0 {
				saved.State, saved.Of, saved.Was = SaveReplaced, j.marks[i].Old.Path, j.marks[i].Old.Text
			}
		}
		if err != nil {
			return Saved{}, err
		}
		m.tellMarks(j.marks)
		return saved, nil
	}
	// Whoever writes that much is not waited for: it is compared later.
	v.last = func() (Saved, error) { return m.addWith(e, m.unjudged(f, e)) }
	return v, nil
}

// unjudged is the change of a note that is kept before it is compared.
func (m *Manager) unjudged(f *facts, e MemoryEntry) *store.NoteChange {
	c := &store.NoteChange{Namespace: m.namespace, Seen: -1, At: f.now().UnixMilli(), Free: e.frees}
	c.Said = m.saidRows(m.markPath(e), e.Content, f.saidAt(e), endOf(e), c.At)
	return c
}

// othersNoted is how many changes were not this manager's. When there are new
// ones another process may have queued something, too.
func (m *Manager) othersNoted() (int64, error) {
	m.deciding.Lock()
	seen, err := m.db.NotesVersion(m.namespace)
	n := seen - m.noted
	moved := n != m.others
	m.others = n
	m.deciding.Unlock()
	if out := m.outboxOf(); out != nil && moved {
		out.changed()
	}
	return n, err
}

// change is one worked out when others had made that many: if they made more
// since, it is store.ErrMarksMoved, and the notes are looked at again. What this
// manager wrote itself is known to judged, which knows what it was about.
// deciding is held.
func (m *Manager) change(f *facts, others int64) (*store.NoteChange, error) {
	seen, err := m.db.NotesVersion(m.namespace)
	if err != nil {
		return nil, err
	}
	if seen-m.noted != others {
		return nil, store.ErrMarksMoved
	}
	return &store.NoteChange{Namespace: m.namespace, Seen: seen, At: f.now().UnixMilli()}, nil
}

// saveNoted stores a change without a note. deciding is held.
func (m *Manager) saveNoted(c *store.NoteChange) error {
	err := m.db.SaveNoteChange(*c)
	if err == nil {
		m.noted++
		m.followMarks(c)
	}
	return err
}

// toldAgain dates a note that is told again in its own words, so that it is so
// from then on. deciding is held.
func (m *Manager) toldAgain(h held, e MemoryEntry) error {
	f := m.rules()
	if !f.on() || f.Mode != FactsMark {
		return nil
	}
	known, err := m.db.SaidIn([]string{docKey(m.namespace, h.path)})
	if err != nil {
		return err
	}
	r := m.saidOf(f, known, h)
	h.at = time.UnixMilli(r.At)
	why, err := m.heldBack(f, store.MarkRow{Kind: store.MarkSame, Old: store.MarkSide{Text: h.fact.text()}, New: store.MarkSide{Text: prefixRe.ReplaceAllString(e.Content, "")}}, h, e, f.saidAt(e))
	if err != nil {
		return err
	}
	r.At = max(r.At, f.saidAt(e).UnixMilli())
	return m.saveNoted(&store.NoteChange{Namespace: m.namespace, Seen: -1, At: f.now().UnixMilli(), Said: []store.SaidRow{r}, Marks: []store.MarkRow{why}, Free: e.frees})
}

// saidOf is the row of a held note. One from before the marks is dated by its
// heading, or its document.
func (m *Manager) saidOf(f *facts, known []store.SaidRow, h held) store.SaidRow {
	doc, fact := docKey(m.namespace, h.path), factHash(h.fact.text())
	if i := slices.IndexFunc(known, func(r store.SaidRow) bool { return r.ID == saidID(doc, fact) }); i >= 0 {
		return known[i]
	}
	r := store.SaidRow{ID: saidID(doc, fact), Namespace: m.namespace, Doc: doc, Path: h.path, Fact: fact, At: h.at.UnixMilli()}
	day, _, _ := strings.Cut(h.fact.header, " — ")
	if d, err := time.ParseInLocation(time.DateOnly, day, f.loc()); err == nil {
		r.At = d.UnixMilli()
	} else if h.at.IsZero() {
		r.At = 0
	}
	if endsAsAWhole(h.path) {
		r.Until = markSomeDay
	}
	return r
}

// filedIn has a change name the document its note goes to, when that is not the
// one it was worked out for. It is for GitLoom; m.mu may be held.
func (m *Manager) filedIn(c *store.NoteChange, e MemoryEntry, path string) {
	if c == nil {
		return
	}
	own, from, to := hashesOf(textsOf(prefixRe.ReplaceAllString(e.Content, ""))), docKey(m.namespace, PathFor(e, nil)), docKey(m.namespace, path)
	if from == to {
		return
	}
	for i, r := range c.Said {
		if r.Doc == from && own[r.Fact] {
			c.Said[i].ID, c.Said[i].Doc, c.Said[i].Path = saidID(to, r.Fact), to, path
		}
	}
	for i, r := range c.Marks {
		if r.New.Doc == from && own[r.New.Fact] {
			c.Marks[i].New.Doc, c.Marks[i].New.Path = to, path
		}
	}
}

// onItsWay marks the rows of a note that is sent without a transaction, and
// returns them with what they are to be once it arrived.
func onItsWay(c *store.NoteChange, doc string, e MemoryEntry) (ids []string, waiting int64) {
	own := hashesOf(textsOf(prefixRe.ReplaceAllString(e.Content, "")))
	for i, r := range c.Said {
		if r.Doc == doc && own[r.Fact] {
			ids, waiting = append(ids, r.ID), r.Open
			c.Said[i].Open = -max(c.At, 1)
		}
	}
	return ids, waiting
}

// arrivals finishes what a crash, or a store that did not answer, left between
// a note and its marks. A note that is there is compared again, which finds the
// marks that were made; of one that never came nothing is left.
func (m *Manager) arrivals(ctx context.Context, f *facts) error {
	rows, err := m.db.SaidOnTheirWay(m.namespace)
	if err != nil {
		return err
	}
	for _, r := range rows {
		doc, err := m.load(ctx, r.Path)
		if err != nil && !isAbsent(err) && !errors.Is(err, ErrNotStored) {
			return err
		}
		switch {
		case err == nil && doc != nil && hashesOf(textsOf(prefixRe.ReplaceAllString(doc.Content, "")))[r.Fact]:
			if err = m.db.ArrivedSaid([]string{r.ID}, -r.Open); err == nil {
				m.saidLeft(ctx, r.Path) // it may be an edit that was cut off
			}
		case f.now().Sub(time.UnixMilli(-r.Open)) > pendingCap: // the store may show it late
			err = m.db.DropSaid([]string{r.ID})
		default:
			err = nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) tellMarks(rows []store.MarkRow) {
	for _, r := range rows {
		m.log.Info("memory: a mark was made", zap.String("mark", r.ID), zap.String("kind", r.Kind), zap.String("on", r.Old.Path),
			zap.String("by", r.New.Path), zap.Float64("p", r.P), zap.Float64("sure", r.Sure))
	}
}

// judgement is what a note makes of those held. open: the model did not answer.
type judgement struct {
	same  *held
	marks []store.MarkRow
	held  []store.SaidRow // the notes it marks, from before the marks
	open  bool
}

// opinion sets a note against those held near it, and those that a mark set
// against it before it was edited. self is its document when it
// is one of them already. It changes nothing.
func (m *Manager) opinion(ctx context.Context, f *facts, e MemoryEntry, near []held, at time.Time, self string, probe bool, edited ...held) (j judgement, err error) {
	m.mu.Lock()
	judge, _ := m.reconcile.(Judge)
	m.mu.Unlock()
	text := prefixRe.ReplaceAllString(e.Content, "")
	near = m.nearby(ctx, f, e, near, f.replaces(e.Source))
	near = slices.DeleteFunc(near, func(h held) bool { return self != "" && h.path == self && factHash(h.fact.text()) == factHash(text) })
	blind := m.storeAway()
	if len(near) == 0 {
		j.open = blind
		return j, nil
	}
	docs := make([]string, len(near))
	for i, h := range near {
		docs[i] = docKey(m.namespace, h.path)
	}
	rows, err := m.db.SaidIn(docs)
	if err != nil {
		return j, err
	}
	known, err := m.db.MarksOn(append(slices.Clone(docs), docKey(m.namespace, cmp.Or(self, m.markPath(e)))))
	if err != nil {
		return j, err
	}
	again := saidAgain(known)
	said := func(h held) store.SaidRow { return m.saidOf(f, rows, h) }
	saidAt := func(h held, s string) int64 {
		r := said(h)
		return max(r.At, again[sentence{r.Doc, r.Fact, factHash(s)}])
	}
	ends := endOf(e)
	stays := func(h held) bool { return said(h).Until == 0 || ends != 0 } // it is there as long as the new one would be
	if self == "" {
		if of, by := repeats(text, near, stays); len(of) > 0 {
			j.same = &of[0]
			for i, h := range of {
				h.at = time.UnixMilli(said(h).At)
				r, err := m.heldBack(f, by[i], h, e, at)
				if err != nil {
					return judgement{}, err
				}
				j.marks, j.held = append(j.marks, r), append(j.held, said(h))
			}
			return j, nil
		}
	}
	if blind {
		return judgement{open: true}, nil // what it might be set against was not seen
	}
	if judge == nil {
		return j, nil
	}
	of, shown := sentencesOf(near, text, func(h held, s string) time.Time { return time.UnixMilli(saidAt(h, s)) })
	fact := e
	fact.Content, fact.OccurredAt = text, at
	var got []Decision
	if ok, err := m.consult(ctx, f, probe, func(ctx context.Context) (err error) { got, err = judge.Judge(ctx, fact, shown); return err }); err != nil || !ok {
		return judgement{open: true}, err
	}
	slices.SortStableFunc(got, func(a, b Decision) int { return cmp.Compare(b.P, a.P) })
	find := func(d Decision) int {
		if d.P < markSure {
			return -1
		}
		return slices.IndexFunc(shown, func(c Candidate) bool { return c.ID == d.Of })
	}
	side := func(h held, s string) store.MarkSide {
		r := said(h)
		return store.MarkSide{Doc: r.Doc, Path: r.Path, Fact: r.Fact, Text: s, At: saidAt(h, s)}
	}
	mine := store.MarkSide{Path: cmp.Or(self, m.markPath(e)), Fact: factHash(text), Text: text, At: at.UnixMilli()}
	mine.Doc = docKey(m.namespace, mine.Path)
	asked := 0
	// pair asks whether both can be so. It is less than sure of nothing when
	// nobody answered.
	pair := func(ctx context.Context, r store.MarkRow) (both bool, sure float64, err error) {
		ok, err := m.consult(ctx, f, probe, func(ctx context.Context) (err error) {
			both, sure, err = judge.BothTrue(ctx, Candidate{Text: r.Old.Text, OccurredAt: time.UnixMilli(r.Old.At)}, Candidate{Text: r.New.Text, OccurredAt: time.UnixMilli(r.New.At)})
			return err
		})
		if err != nil || !ok {
			return true, -1, err
		}
		return both, sure, nil
	}
	both, ended := true, []store.MarkRow(nil)
	for _, d := range got {
		i := find(d)
		if i >= 0 && d.Verdict == VerdictSame { // both stay
			h := near[of[i]]
			r := store.MarkRow{Namespace: m.namespace, Kind: store.MarkAlike, Old: side(h, shown[i].Text), New: mine, P: d.P, Question: string(d.Verdict), At: f.now().UnixMilli()}
			r.New.Text = likest(mine.Text, r.Old.Text)
			r.ID = markID(r)
			j.marks, j.held = append(j.marks, r), append(j.held, said(h))
			continue
		}
		if i < 0 || d.Verdict != VerdictUpdates && d.Verdict != VerdictContradicts || asked == markMost {
			continue
		}
		h := near[of[i]]
		if f.outsider(e.Source) && !slices.ContainsFunc(edited, func(x held) bool { return x.path == h.path && factHash(x.fact.text()) == factHash(h.fact.text()) }) {
			continue // but who edits a note need not be known for what it was marked for
		}
		r := store.MarkRow{Namespace: m.namespace, Kind: store.MarkOutdated, Old: side(h, shown[i].Text), New: mine, P: d.P, Question: string(d.Verdict), At: f.now().UnixMilli()}
		r.New.Text = likest(mine.Text, r.Old.Text)
		for _, t := range textsOf(mine.Text) { // a text with headings of its own is several notes
			if strings.Contains(t, r.New.Text) {
				r.New.Fact = factHash(t)
			}
		}
		if !over(r.Old.At, said(h).Until, r.New.At, ends) || !akin(r.Old.Text, r.New.Text) {
			continue // what is for a while ends nothing that is not
		}
		r.ID = markID(r)
		if i := slices.IndexFunc(known, func(x store.MarkRow) bool { return x.Kind == store.MarkOutdated && samePair(x, r) }); i >= 0 {
			// Made before, and undone maybe. It may be on what a note was
			// before the rest of it changed.
			if x := onNow(known[i], r); x.Undone == 0 && (x.Old.Fact != known[i].Old.Fact || x.New.Fact != known[i].New.Fact) {
				j.marks, j.held = append(j.marks, x), append(j.held, said(h))
			}
			continue
		}
		asked++
		if both, r.Sure, err = pair(ctx, r); err != nil || r.Sure < 0 {
			return judgement{open: true}, err
		}
		if both || r.Sure < markSure {
			continue
		}
		j.marks, j.held = append(j.marks, r), append(j.held, said(h))
		ended = append(ended, r)
	}
	for _, r := range ended { // what else says the same is over too, if it cannot be so either
		alike, err := m.alikeTo(f, r.Old, e)
		if err != nil {
			return judgement{}, err
		}
		for _, x := range alike {
			r := r
			if r.Old = x; r.New.Doc == x.Doc && r.New.Fact == x.Fact || slices.ContainsFunc(append(slices.Clone(known), j.marks...), func(k store.MarkRow) bool { return k.Kind == store.MarkOutdated && samePair(k, r) }) {
				continue
			}
			r.ID = markID(r)
			if both, r.Sure, err = pair(ctx, r); err != nil || r.Sure < 0 {
				return judgement{open: true}, err
			}
			if !both && r.Sure >= markSure {
				j.marks = append(j.marks, r)
			}
		}
	}
	return j, nil
}

// over reports that one of two sentences that cannot both be so may take the
// other's place: what ends some day only stands beside what does not.
func over(aAt, aEnds, bAt, bEnds int64) bool {
	if bAt < aAt {
		aEnds, bEnds = bEnds, aEnds
	}
	return bEnds == 0 || aEnds != 0
}

// akin reports two sentences that may be about one thing: they have a name or a
// word that says something in common. Whatever the model says, no others are
// marked.
func akin(a, b string) bool {
	return shareName(namedIn("", a), namedIn("", b)) || matchScore(a, b) > 0
}

// markID names a pair of sentences, whichever came first.
func markID(r store.MarkRow) string {
	a, b := r.Old.Doc+factHash(r.Old.Text), r.New.Doc+factHash(r.New.Text)
	if r.Kind == store.MarkOutdated && b < a {
		a, b = b, a
	}
	if r.Kind == store.MarkSame { // two notes may repeat one sentence
		b += r.New.Fact
	}
	return shortHash(r.Namespace, r.Kind, a, b)[:16]
}

// sentencesOf are the sentences of the notes held that are closest to a text,
// and which note each is of. Every note has one at least, while there is room.
func sentencesOf(near []held, text string, at func(held, string) time.Time) (of []int, out []Candidate) {
	type one struct {
		note, rank int
		text       string
	}
	var all []one
	names := namedIn("", text)
	named := func(h held) bool { return shareName(names, namedIn("", h.fact.text())) }
	order := make([]int, len(near))
	for i := range order {
		order[i] = i
	}
	// Notes on many things in the same words are told apart by their names.
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(b2i(named(near[b])), b2i(named(near[a]))), cmp.Compare(matchScore(text, near[b].fact.text()), matchScore(text, near[a].fact.text())))
	})
	for _, i := range order {
		h := near[i]
		ss := Sentences(h.fact.text())
		slices.SortStableFunc(ss, func(a, b string) int { return cmp.Compare(matchScore(text, b), matchScore(text, a)) })
		for k, s := range ss[:min(len(ss), 3)] {
			all = append(all, one{i, k, s})
		}
	}
	slices.SortStableFunc(all, func(a, b one) int { return cmp.Compare(a.rank, b.rank) })
	for i, s := range all[:min(len(all), markSaid)] {
		c := Candidate{ID: fmt.Sprint(i + 1), Text: s.text, OccurredAt: at(near[s.note], s.text)}
		if whole := near[s.note].fact.text(); factHash(whole) != factHash(s.text) {
			c.Note = clipText(oneLine(whole), 400)
		}
		of, out = append(of, s.note), append(out, c)
	}
	return of, out
}

// likest is the sentence of a note that is most like another.
func likest(note, to string) string {
	best, at := note, -1.0
	for _, s := range Sentences(note) {
		if n := matchScore(to, s) + matchScore(s, to); n > at {
			best, at = s, n
		}
	}
	return best
}

// plainWords are the words of a sentence without its punctuation and capitals.
func plainWords(s string) []string {
	var out []string
	for _, w := range strings.Fields(s) {
		if w = strings.ToLower(strings.Trim(w, ".,;:!?\"'()[]…“”‘’")); w != "" {
			out = append(out, w)
		}
	}
	return out
}

// wordForWord reports two notes that are the same but for punctuation and capitals.
func wordForWord(a, b string) bool {
	return slices.Equal(plainWords(prefixRe.ReplaceAllString(a, "")), plainWords(prefixRe.ReplaceAllString(b, "")))
}

func jsonOf(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// ---- reading ----

// sentence names one: its document, its note and its words.
type sentence struct{ doc, fact, text string }

// ending is how a sentence is no longer so: since when, and what is instead.
type ending struct {
	until time.Time
	now   store.MarkSide
	was   string
}

// endings are the outdated sentences of these documents for one asker.
func (m *Manager) endings(paths []string, who Asker) (map[sentence]ending, error) {
	loaded, more := map[string]bool{}, []string{}
	for _, p := range paths {
		if d := docKey(m.namespace, p); !loaded[d] {
			loaded[d] = true
			more = append(more, d)
		}
	}
	rows := map[string]store.MarkRow{}
	for range markDepth { // what took a sentence's place may be outdated itself
		if len(more) == 0 {
			break
		}
		got, err := m.db.MarksOn(more)
		if err != nil {
			return nil, err
		}
		more = nil
		for _, r := range got {
			if r.Undone != 0 {
				continue
			}
			rows[r.ID] = r
			for _, d := range []string{r.Old.Doc, r.New.Doc} {
				if !loaded[d] {
					loaded[d] = true
					more = append(more, d)
				}
			}
		}
	}
	if len(rows) == 0 {
		return nil, nil
	}
	var handles []string
	for _, r := range rows {
		handles = append(handles, r.Old.Path, r.New.Path)
	}
	said, again, err := m.saidFor(slices.Collect(maps.Values(rows)))
	if err != nil {
		return nil, err
	}
	from := factSources{}
	if !who.Operator {
		if from, err = m.factSources(handles); err != nil {
			return nil, err
		}
	}
	now := m.rules().now().UnixMilli()
	out := map[sentence]ending{}
	for _, r := range rows {
		r, ok := inOrder(r, said, again, now)
		if !ok {
			continue
		}
		was, is := r.Old, r.New
		// One who may not read what is said now is not told that it changed.
		if !who.Operator && !slices.ContainsFunc(from[is.Doc][is.Fact], who.may) {
			continue
		}
		key := sentence{was.Doc, was.Fact, factHash(was.Text)}
		e := ending{time.UnixMilli(is.At), is, was.Text}
		if x, ok := out[key]; ok {
			e.until = earliest(e.until, x.until)
			if x.now.At > is.At || x.now.At == is.At && x.now.Text > is.Text {
				e.now = x.now
			}
		}
		out[key] = e
	}
	for key, e := range out {
		for range markDepth {
			next, ok := out[sentence{e.now.Doc, e.now.Fact, factHash(e.now.Text)}]
			if !ok || next.now.At < e.now.At {
				break
			}
			e.now = next.now
		}
		out[key] = e
	}
	return out, nil
}

// mark shows the outdated sentences of results as what was, each with what is
// so now. The rest of a note stays as it is. A note of which nothing is so any
// more comes right after the one that took its place if that is among the first
// top, and else keeps its own: it says itself what is so now.
func (m *Manager) mark(results []SearchResult, who Asker, query string, top int) error {
	paths := make([]string, len(results))
	for i, r := range results {
		if paths[i], _, _ = strings.Cut(r.Entry.ID, "#"); strings.HasPrefix(r.Entry.ID, outboxID) {
			paths[i] = PathFor(r.Entry, nil) // on its way
		}
	}
	near := slices.Clone(paths)
	for _, r := range results {
		near = append(near, r.related...)
	}
	ended, err := m.endings(near, who)
	if err != nil || len(ended) == 0 {
		return err
	}
	by := make([]string, len(results)) // the document that took a result's place
	for i := range results {
		by[i] = m.markOne(&results[i], docKey(m.namespace, paths[i]), ended, query)
		m.markRelated(&results[i], ended)
	}
	if top <= 0 || top > len(results) {
		top = len(results)
	}
	for i := 0; i < top; i++ {
		for k := i + 1; by[i] != "" && k < top; k++ {
			if docKey(m.namespace, paths[k]) == by[i] {
				move(results, k, i)
				move(paths, k, i)
				move(by, k, i)
				break
			}
		}
	}
	return nil
}

// move puts the item at from before the one at to.
func move[T any](s []T, from, to int) {
	x := s[from]
	copy(s[to+1:from+1], s[to:from])
	s[to] = x
}

func (m *Manager) markOne(r *SearchResult, doc string, ended map[sentence]ending, query string) (by string) {
	text, more, related := strings.Cut(r.Entry.Content, relationMark)
	text = prefixRe.ReplaceAllString(text, "")
	facts, changed, left := splitFacts(text), false, false
	for i, x := range facts {
		full := x.text()
		rest, lines, best := full, []string{}, 0.0
		for _, s := range Sentences(strings.TrimPrefix(full, "… ")) {
			e, words, ok := endingOf(ended, doc, factHash(full), s)
			if !ok {
				continue
			}
			rest = strings.Replace(rest, s, "", 1)
			lines = append(lines, m.earlier(e, words))
			best, by = max(best, matchScore(query, s)), e.now.Doc
		}
		if len(lines) == 0 {
			left = true
			continue
		}
		changed = true
		rest = strings.TrimSpace(strings.ReplaceAll(strings.TrimPrefix(rest, "… "), "  ", " "))
		parts := append([]string{rest}, lines...)
		if rest == "" {
			parts = lines
		} else if left = true; best > matchScore(query, rest) {
			parts = append(lines, rest) // callers show the first part of a long one
		}
		x.body = strings.Join(parts, "\n")
		if day, _, ok := strings.Cut(x.header, " — "); ok || full == x.header {
			x.header = day // the heading repeats the old words
			if !ok {
				x.header = ""
			}
		}
		facts[i] = x
	}
	if changed {
		r.set(joinFacts(facts), more, related)
	}
	if left {
		return ""
	}
	return by
}

// earlier is a sentence that is no longer so, with what is so now.
func (m *Manager) earlier(e ending, words string) string {
	return earlierUntil + e.until.In(m.rules().loc()).Format(time.DateOnly) + earlierNow + clipText(oneLine(e.now.Text), markText) + earlierWas + oneLine(words)
}

// markRelated shows what a result quotes of its related memories in the same
// way.
func (m *Manager) markRelated(r *SearchResult, ended map[sentence]ending) {
	text, more, ok := strings.Cut(r.Entry.Content, relationMark)
	quotes := strings.Split(more, relationMark)
	if !ok || len(quotes) != len(r.related) {
		return
	}
	changed := false
	for i, q := range quotes {
		for _, s := range Sentences(q) {
			doc := docKey(m.namespace, r.related[i])
			e, _, ok := endingOf(ended, doc, "", s)
			if _, rest, labelled := strings.Cut(s, ": "); !ok && labelled { // "about: The shop …"
				s = rest
				e, _, ok = endingOf(ended, doc, "", s)
			}
			if ok {
				quotes[i], changed = strings.Replace(quotes[i], s, m.earlier(e, s), 1), true
			}
		}
	}
	if changed {
		r.set(text, strings.Join(quotes, relationMark), true)
	}
}

// markEntries is mark for a list, which keeps its order.
func (m *Manager) markEntries(all []MemoryEntry, who Asker) []MemoryEntry {
	if m.Facts() != FactsMark || len(all) == 0 {
		return all
	}
	results := make([]SearchResult, len(all))
	for i, e := range all {
		results[i].Entry = e
	}
	if err := m.mark(results, who, "", 1); err != nil {
		m.log.Warn("memory: could not read the marks", zap.Error(err))
		return all
	}
	out := make([]MemoryEntry, len(all))
	for i, r := range results {
		out[i] = r.Entry
	}
	return out
}

// markTexts is markEntries for other things that quote a memory: ids are the
// memories, and texts what is shown of each.
func (m *Manager) markTexts(ids, texts []string, who Asker) []string {
	all := make([]MemoryEntry, len(ids))
	for i := range ids {
		all[i] = MemoryEntry{ID: ids[i], Content: texts[i]}
	}
	out := make([]string, len(ids))
	for i, e := range m.markEntries(all, who) {
		out[i] = e.Content
	}
	return out
}

// restsOnOld reports an answer of the store's own agent, which knows no marks,
// that may be made of what is outdated.
func (m *Manager) restsOnOld(a Answered, who Asker) (bool, error) {
	if m.Facts() != FactsMark {
		return false, nil
	}
	if len(a.Sources) == 0 { // it does not say
		return m.db.AnyOutdated(m.namespace)
	}
	paths, docs := make([]string, len(a.Sources)), map[string]bool{}
	for i, s := range a.Sources {
		paths[i], _, _ = strings.Cut(s.Entry.ID, "#")
		docs[docKey(m.namespace, paths[i])] = true
	}
	ended, err := m.endings(paths, who)
	for k := range ended { // some are of the notes that took a place, not of these
		if docs[k.doc] {
			return true, nil
		}
	}
	return false, err
}

var earlierRe = regexp.MustCompile(`Earlier \(until \d{4}-\d{2}-\d{2}\), now: .*? Before: `)

// asWritten takes out of a text what mark put in: a caller that read a memory
// and writes it back would else make an opinion part of the note.
func (m *Manager) asWritten(text string) string {
	if !strings.Contains(text, earlierUntil) || m.Facts() != FactsMark {
		return text
	}
	return earlierRe.ReplaceAllString(text, "")
}

// endingOf finds a sentence as a result shows it: the store and focus may have
// cut the note, and so the hash of the whole, or the sentence itself.
func endingOf(ended map[sentence]ending, doc, fact, s string) (e ending, words string, ok bool) {
	hash, start := factHash(s), strings.TrimRight(s, ".… ")
	if e, ok = ended[sentence{doc, fact, hash}]; ok {
		return e, s, true
	}
	for k, x := range ended {
		if k.doc == doc && (k.text == hash || len(start) >= minCut && strings.HasPrefix(oneLine(x.was), oneLine(start))) {
			return x, s, true
		}
	}
	return e, "", false
}

// ---- keeping them right ----

// saidLeft drops the notes that a document holds no more, so that what they
// marked holds no more either.
func (m *Manager) saidLeft(ctx context.Context, handle string) {
	m.follow(ctx, handle)
	f := m.rules()
	if !f.on() || f.Mode != FactsMark {
		return
	}
	path, _, _ := strings.Cut(handle, "#")
	if strings.HasPrefix(path, outboxID) {
		rows, err := m.db.MemoryOutboxByID(path)
		if err != nil || len(rows) == 0 {
			return
		}
		path = rows[0].Path
	}
	rows, err := m.db.SaidIn([]string{docKey(m.namespace, path)})
	if err == nil && len(rows) > 0 {
		var doc *MemoryEntry
		if doc, err = m.load(ctx, path); err == nil || isAbsent(err) || errors.Is(err, ErrNotStored) {
			held := map[string]bool{}
			if err == nil && doc != nil {
				held = hashesOf(textsOf(prefixRe.ReplaceAllString(doc.Content, "")))
			}
			var gone []string
			for _, r := range rows {
				if !held[r.Fact] && r.Open >= 0 { // else an edit is under way
					gone = append(gone, r.ID)
				}
			}
			err = m.db.DropSaid(gone)
		}
	}
	if err != nil {
		m.log.Warn("memory: could not note that a note is gone; what it marked stays marked", zap.String("path", path), zap.Error(err))
	}
}

// settleMarked compares the note that waits longest, by the day it was said
// and not by today's.
func (m *Manager) settleMarked(ctx context.Context, f *facts) (more bool, err error) {
	if err := m.arrivals(ctx, f); err != nil {
		return false, err
	}
	from := m.writes()
	others, err := m.othersNoted()
	if err != nil {
		return false, err
	}
	rows, err := m.db.OpenSaid(m.namespace)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	n := rows[0]
	doc, err := m.load(ctx, n.Path)
	if err != nil && !isAbsent(err) {
		return false, err
	}
	i, held := -1, []docFact(nil)
	if err == nil && doc != nil {
		held = splitFacts(prefixRe.ReplaceAllString(doc.Content, ""))
		i = slices.IndexFunc(held, func(x docFact) bool { return factHash(x.text()) == n.Fact })
	}
	if i < 0 {
		return true, m.db.DropSaid([]string{n.ID})
	}
	known, err := m.factSources([]string{n.Path})
	if err != nil {
		return false, err
	}
	e := MemoryEntry{ID: doc.ID, Content: held[i].text(), Category: doc.Category, OccurredAt: time.UnixMilli(n.At)}
	if of := known[n.Doc][n.Fact]; len(of) > 0 {
		e.Source = of[0]
	}
	if n.Until != 0 {
		t := time.UnixMilli(n.Until)
		e.ExpiresAt, e.EndsApart = &t, true
	}
	m.mu.Lock()
	cfg := m.reconcileCfg.withDefaults()
	_, able := m.reconcile.(Judge)
	m.mu.Unlock()
	edits, stay, with, err := m.editsOf(ctx, f, n)
	if err != nil {
		return false, err
	}
	near := andHeld(m.near(ctx, e, 2*cfg.Candidates, f.replaces(e.Source)), with)
	j, err := m.opinion(ctx, f, e, near, e.OccurredAt, n.Path, true, with...)
	if err != nil || j.open {
		return false, err
	}
	if !able {
		edits, stay = nil, nil // nobody to ask: what was known holds
	}
	_, stale, err := m.write(e.Content, from, true, func() (Saved, error) {
		c, err := m.change(f, others)
		if err != nil {
			return Saved{}, err
		}
		c.Said, c.Marks, c.Settled, c.Drop = j.held, append(stay, j.marks...), []string{n.ID}, edits
		return Saved{}, m.saveNoted(c)
	})
	if stale || errors.Is(err, store.ErrMarksMoved) {
		m.rejudged.Add(1)
		return true, nil // once more
	}
	if err == nil {
		m.tellMarks(j.marks)
	}
	return err == nil, err
}

// Mark is a mark as its reader sees it.
type Mark struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	At       time.Time `json:"at"`
	Undone   bool      `json:"undone,omitempty"`
	Older    string    `json:"older"`
	OlderAt  time.Time `json:"older_at"`
	Newer    string    `json:"newer"`
	NewerAt  time.Time `json:"newer_at"`
	P        float64   `json:"p"`
	Sure     float64   `json:"sure,omitempty"`
	Question string    `json:"question"`
}

// Marks are the marks made since a time, the last first.
func (m *Manager) Marks(since time.Time, limit int) ([]Mark, error) {
	from := int64(0)
	if !since.IsZero() {
		from = since.UnixMilli()
	}
	rows, err := m.db.MarksSince(m.namespace, from, limit)
	out := make([]Mark, 0, len(rows))
	for _, r := range rows {
		a, b := r.Old, r.New
		if r.Kind == store.MarkOutdated && b.At < a.At {
			a, b = b, a
		}
		out = append(out, Mark{ID: r.ID, Kind: r.Kind, At: time.UnixMilli(r.At), Undone: r.Undone != 0, Older: a.Text, OlderAt: time.UnixMilli(a.At),
			Newer: b.Text, NewerAt: time.UnixMilli(b.At), P: r.P, Sure: r.Sure, Question: r.Question})
	}
	return out, err
}

// ErrNoMark is an id that no mark has.
var ErrNoMark = errors.New("memory: there is no such mark")

// UndoMarks takes back one mark, or with no id all that were made since a time,
// and returns how many. A note that was not kept is kept now. The same two
// sentences are not marked again.
func (m *Manager) UndoMarks(ctx context.Context, id string, since time.Time) (n int, err error) {
	if err := forEverybody(ctx); err != nil {
		return 0, err
	}
	var rows []store.MarkRow
	switch {
	case id != "":
		if rows, err = m.db.MarksByID([]string{id}); err == nil && (len(rows) == 0 || rows[0].Namespace != m.namespace) {
			err = fmt.Errorf("%w: %s", ErrNoMark, id)
		}
	case since.IsZero():
		err = errors.New("memory: undo needs an id or a time")
	default:
		rows, err = m.db.MarksSince(m.namespace, since.UnixMilli(), 1<<30)
	}
	if err != nil {
		return 0, err
	}
	done := map[string]bool{}
	for _, r := range rows {
		if r.Undone != 0 || done[r.ID] {
			continue
		}
		ids := []string{r.ID}
		if r.Kind == store.MarkSame {
			var e MemoryEntry
			if err = json.Unmarshal([]byte(r.Entry), &e); err == nil {
				ids, err = m.keptBack(ctx, r, e)
			}
		} else {
			with := ids
			var on []store.MarkRow // what an edit made of it
			if on, err = m.db.MarksOn([]string{r.Old.Doc, r.New.Doc}); err != nil {
				return n, err
			}
			for _, x := range on {
				if x.Kind == store.MarkEdited && x.Entry == r.ID {
					with = append(with, x.ID)
				}
			}
			_, _, err = m.write(r.New.Text, 0, false, func() (Saved, error) {
				return Saved{}, m.saveNoted(&store.NoteChange{Namespace: m.namespace, Seen: -1, Undo: with, At: time.Now().UnixMilli()})
			})
		}
		if err != nil {
			return n, err
		}
		for _, id := range ids {
			done[id] = true
			m.log.Info("memory: a mark was undone", zap.String("mark", id), zap.String("kind", r.Kind))
			n++
		}
	}
	return n, nil
}

// MarksLine is the condition of the marks of a namespace as one line, empty without any.
func MarksLine(db *store.Store, namespace string) string {
	outdated, same, undone, open, err := db.CountMarks(namespace)
	if err != nil {
		return "could not be read: " + err.Error()
	}
	if outdated+same+undone+open == 0 {
		return ""
	}
	return fmt.Sprintf("%d outdated, %d said again and not kept, %d undone, %d notes still to be compared", outdated, same, undone, open)
}
