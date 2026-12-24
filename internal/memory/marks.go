package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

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
	markSaid    = 10  // sentences shown with the first question
	markTries   = 3   // when other processes write at the same time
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

// keepMarked keeps a note and what it makes of the others in one transaction.
// Notes that another process kept meanwhile are looked at before it is final.
func (m *Manager) keepMarked(ctx context.Context, f *facts, e MemoryEntry) (Saved, error) {
	at := EventTime(e)
	if at.IsZero() || at.After(f.now()) {
		at = f.now()
	}
	for range markTries {
		seen, err := m.db.NotesVersion(m.namespace)
		if err != nil {
			return Saved{}, err
		}
		if out := m.outboxOf(); out != nil && f.moved(m.namespace, seen) {
			out.changed() // another process may have queued something
		}
		c := &store.NoteChange{Namespace: m.namespace, Seen: seen, At: f.now().UnixMilli()}
		j, err := m.judged(ctx, f, e, at, "", false)
		if err != nil {
			return Saved{}, err
		}
		c.Said, c.Marks = j.held, j.marks
		var saved Saved
		if j.same != nil {
			saved = Saved{State: SaveSame, Of: j.same.path, Was: j.same.fact.text()}
			err = m.db.SaveNoteChange(*c)
		} else {
			waiting := int64(0)
			if j.open {
				waiting = c.At
			}
			c.Said = append(c.Said, m.saidRows(m.markPath(e), e.Content, at, endOf(e), waiting)...)
			saved, err = m.addWith(e, c)
			if i := slices.IndexFunc(j.marks, func(r store.MarkRow) bool { return r.Old.At <= r.New.At }); i >= 0 {
				saved.State, saved.Of, saved.Was = SaveReplaced, j.marks[i].Old.Path, j.marks[i].Old.Text
			}
		}
		if errors.Is(err, store.ErrMarksMoved) {
			continue
		}
		if err != nil {
			return Saved{}, err
		}
		f.wrote(m.namespace, seen+1)
		m.tellMarks(j.marks)
		if j.same != nil {
			m.nowSays(j.same.path, j.same.fact.text())
		}
		return saved, nil
	}
	// Whoever writes that much is not waited for: it is compared later.
	c := &store.NoteChange{Namespace: m.namespace, Seen: -1, At: f.now().UnixMilli()}
	c.Said = m.saidRows(m.markPath(e), e.Content, at, endOf(e), c.At)
	return m.addWith(e, c)
}

// moved reports that the notes are not at the version this process left them.
func (f *facts) moved(ns string, seen int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.version[ns] != seen
}

func (f *facts) wrote(ns string, version int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.version == nil {
		f.version = map[string]int64{}
	}
	f.version[ns] = version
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

// judged sets a note against those held near it. self is its document when it
// is one of them already.
func (m *Manager) judged(ctx context.Context, f *facts, e MemoryEntry, at time.Time, self string, probe bool) (j judgement, err error) {
	m.mu.Lock()
	judge, _ := m.reconcile.(Judge)
	cfg := m.reconcileCfg.withDefaults()
	m.mu.Unlock()
	text := prefixRe.ReplaceAllString(e.Content, "")
	near := m.nearby(ctx, f, e, 2*cfg.Candidates, func(of []Source) bool { return sameReach(of, e.Source) })
	near = slices.DeleteFunc(near, func(h held) bool { return self != "" && h.path == self && factHash(h.fact.text()) == factHash(text) })
	if len(near) == 0 {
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
	known := map[string]store.SaidRow{}
	for _, r := range rows {
		known[r.ID] = r
	}
	// A note from before the marks is dated by its heading, or its document.
	said := func(h held) store.SaidRow {
		doc, fact := docKey(m.namespace, h.path), factHash(h.fact.text())
		if r, ok := known[saidID(doc, fact)]; ok {
			return r
		}
		r := store.SaidRow{ID: saidID(doc, fact), Namespace: m.namespace, Doc: doc, Path: h.path, Fact: fact, At: h.at.UnixMilli()}
		day, _, _ := strings.Cut(h.fact.header, " — ")
		if d, err := time.ParseInLocation(time.DateOnly, day, f.loc()); err == nil {
			r.At = d.UnixMilli()
		}
		if h.at.IsZero() && day == "" {
			r.At = 0
		}
		if endsAsAWhole(h.path) {
			r.Until = markSomeDay
		}
		return r
	}
	ends := endOf(e)
	stays := func(h held) bool { return said(h).Until == 0 || ends != 0 } // it is there as long as the new one would be
	if self == "" {
		for i := range near {
			if saysAgain(text, near[i].fact.text()) && stays(near[i]) {
				r := said(near[i])
				r.At = max(r.At, at.UnixMilli())
				j.same, j.held = &near[i], []store.SaidRow{r}
				return j, nil
			}
		}
	}
	if judge == nil {
		return j, nil
	}
	of, shown := sentencesOf(near, text, func(h held) time.Time { return time.UnixMilli(said(h).At) })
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
		return store.MarkSide{Doc: r.Doc, Path: r.Path, Fact: r.Fact, Text: s, At: r.At}
	}
	// What says the new thing: the note itself, or the one that said it before.
	mine := store.MarkSide{Path: cmp.Or(self, m.markPath(e)), Fact: factHash(text), Text: text, At: at.UnixMilli()}
	mine.Doc = docKey(m.namespace, mine.Path)
	for _, d := range got {
		i := find(d)
		if i < 0 || d.Verdict != VerdictSame || self != "" || !stays(near[of[i]]) || addsAnything(text, near[of[i]].fact.text()) {
			continue
		}
		h := near[of[i]]
		r := store.MarkRow{Namespace: m.namespace, Kind: store.MarkSame, Old: side(h, shown[i].Text), New: mine, P: d.P, Question: string(d.Verdict), At: f.now().UnixMilli()}
		r.ID = markID(r)
		if was, err := m.db.MarksByID([]string{r.ID}); err != nil {
			return judgement{}, err
		} else if len(was) > 0 {
			continue // undone: this one is to be kept
		}
		entry, err := json.Marshal(e)
		if err != nil {
			return judgement{}, err
		}
		r.Entry = string(entry)
		j.same, j.held, j.marks = &near[of[i]], []store.SaidRow{said(h)}, []store.MarkRow{r}
		mine = side(h, h.fact.text())
		mine.At = max(mine.At, at.UnixMilli())
		ends = said(h).Until
		break
	}
	asked := 0
	for _, d := range got {
		i := find(d)
		if i < 0 || d.Verdict != VerdictUpdates && d.Verdict != VerdictContradicts || asked == markMost || f.outsider(e.Source) {
			continue
		}
		h := near[of[i]]
		if j.same != nil && mine.Path == h.path && mine.Fact == factHash(h.fact.text()) {
			continue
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
		if was, err := m.db.MarksByID([]string{r.ID}); err != nil {
			return judgement{}, err
		} else if len(was) > 0 {
			continue // made before, and undone maybe
		}
		asked++
		both := true
		if ok, err := m.consult(ctx, f, probe, func(ctx context.Context) (err error) {
			both, r.Sure, err = judge.BothTrue(ctx, Candidate{Text: r.Old.Text, OccurredAt: time.UnixMilli(r.Old.At)}, Candidate{Text: r.New.Text, OccurredAt: time.UnixMilli(r.New.At)})
			return err
		}); err != nil || !ok {
			return judgement{open: true}, err
		}
		if both || r.Sure < markSure {
			continue
		}
		j.marks, j.held = append(j.marks, r), append(j.held, said(h))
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
	return shortHash(r.Namespace, r.Kind, a, b)[:16]
}

// sentencesOf are the sentences of the notes held that are closest to a text,
// and which note each is of. Every note has one at least, while there is room.
func sentencesOf(near []held, text string, at func(held) time.Time) (of []int, out []Candidate) {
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
		c := Candidate{ID: fmt.Sprint(i + 1), Text: s.text, OccurredAt: at(near[s.note])}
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

// saysAgain reports that every sentence of a note stands in another already,
// word for word: no word of it is lost if it is not kept.
func saysAgain(note, held string) bool {
	ss, have := Sentences(note), Sentences(held)
	return len(ss) > 0 && !slices.ContainsFunc(ss, func(s string) bool {
		words := plainWords(s)
		return !slices.ContainsFunc(have, func(h string) bool { return slices.Equal(words, plainWords(h)) })
	})
}

var (
	denials = strings.Fields("no not never none nobody nothing neither nor without cannot")
	openers = strings.Fields("a an the as at by for from in on of to and but or so if when while we you our your it its this that these there they please note reminder remember also just now put tell use ask let you'll we'll it's that's")
	amounts = strings.Fields("one two three four five six seven eight nine ten eleven twelve twenty thirty forty fifty sixty hundred thousand million half third quarter dozen double twice first second last both all every each only")
)

// addsAnything reports that a note has a number, a name, a date or an amount
// that another lacks, or says no where it says yes. Sentence by sentence for
// the last, as a long note has a "not" about something else.
func addsAnything(note, held string) bool {
	if addsNumber(note, held) {
		return true
	}
	one := func(w string) string { return strings.TrimSuffix(strings.TrimSuffix(w, "'s"), "s") } // Friday, Fridays
	have := map[string]bool{}
	for _, w := range plainWords(held) {
		have[one(w)] = true
	}
	for _, s := range Sentences(note) {
		for i, w := range strings.Fields(s) {
			w = strings.Trim(w, ".,;:!?\"'()[]…“”‘’")
			low := strings.ToLower(w)
			name := strings.ContainsFunc(w, unicode.IsUpper) && (i > 0 || !slices.Contains(openers, low))
			if (name || slices.Contains(amounts, low)) && !have[one(low)] {
				return true
			}
		}
		if denies(s) != denies(likest(held, s)) {
			return true
		}
	}
	return false
}

func denies(s string) bool {
	n := 0
	for _, w := range plainWords(s) {
		n += b2i(slices.Contains(denials, w) || strings.HasSuffix(w, "n't") || strings.HasSuffix(w, "n’t"))
	}
	return n%2 == 1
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
	rows, said := map[string]store.MarkRow{}, map[string]store.SaidRow{}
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
	var docs, handles []string
	for _, r := range rows {
		docs, handles = append(docs, r.Old.Doc, r.New.Doc), append(handles, r.Old.Path, r.New.Path)
	}
	slices.Sort(docs)
	got, err := m.db.SaidIn(slices.Compact(docs))
	if err != nil {
		return nil, err
	}
	for _, r := range got {
		said[r.ID] = r
	}
	from := factSources{}
	if !who.Operator {
		if from, err = m.factSources(handles); err != nil {
			return nil, err
		}
	}
	for _, r := range rows { // said again in a note that was not kept
		if s, ok := said[saidID(r.Old.Doc, r.Old.Fact)]; ok && r.Kind == store.MarkSame {
			s.At = max(s.At, r.New.At)
			said[s.ID] = s
		}
	}
	now := m.rules().now().UnixMilli()
	out := map[sentence]ending{}
	for _, r := range rows {
		a, ok := said[saidID(r.Old.Doc, r.Old.Fact)]
		b, ok2 := said[saidID(r.New.Doc, r.New.Fact)]
		if r.Kind != store.MarkOutdated || !ok || !ok2 || a.Until > 0 && a.Until <= now || b.Until > 0 && b.Until <= now || !over(a.At, a.Until, b.At, b.Until) {
			continue
		}
		was, is := r.Old, r.New
		if was.At, is.At = a.At, b.At; is.At < was.At {
			was, is = is, was
		}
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
	ended, err := m.endings(paths, who)
	if err != nil || len(ended) == 0 {
		return err
	}
	by := make([]string, len(results)) // the document that took a result's place
	for i := range results {
		by[i] = m.markOne(&results[i], docKey(m.namespace, paths[i]), ended, query)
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
			lines = append(lines, earlierUntil+e.until.In(m.rules().loc()).Format(time.DateOnly)+earlierNow+clipText(oneLine(e.now.Text), markText)+earlierWas+oneLine(words))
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
				if !held[r.Fact] {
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
	m.deciding.Lock()
	defer m.deciding.Unlock()
	seen, err := m.db.NotesVersion(m.namespace)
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
	j, err := m.judged(ctx, f, e, e.OccurredAt, n.Path, true)
	if err != nil || j.open {
		return false, err
	}
	err = m.db.SaveNoteChange(store.NoteChange{Namespace: m.namespace, Seen: seen, Said: j.held, Marks: j.marks, Settled: []string{n.ID}, At: f.now().UnixMilli()})
	if errors.Is(err, store.ErrMarksMoved) {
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
	m.deciding.Lock()
	defer m.deciding.Unlock()
	for _, r := range rows {
		if r.Undone != 0 {
			continue
		}
		c := &store.NoteChange{Namespace: m.namespace, Seen: -1, Undo: []string{r.ID}, At: time.Now().UnixMilli()}
		if r.Kind == store.MarkSame {
			var e MemoryEntry
			if err := json.Unmarshal([]byte(r.Entry), &e); err != nil {
				return n, err
			}
			c.Said = m.saidRows(m.markPath(e), e.Content, time.UnixMilli(r.New.At), endOf(e), 0)
			_, err = m.addWith(e, c)
		} else {
			err = m.db.SaveNoteChange(*c)
		}
		if err != nil {
			return n, err
		}
		m.log.Info("memory: a mark was undone", zap.String("mark", r.ID), zap.String("kind", r.Kind))
		n++
	}
	return n, nil
}

// MarksLine is the condition of the marks as one line, empty without any.
func MarksLine(db *store.Store) string {
	outdated, same, undone, open, err := db.CountMarks()
	if err != nil {
		return "could not be read: " + err.Error()
	}
	if outdated+same+undone+open == 0 {
		return ""
	}
	return fmt.Sprintf("%d outdated, %d said again and not kept, %d undone, %d notes still to be compared", outdated, same, undone, open)
}
