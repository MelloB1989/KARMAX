package memory

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// A copy that was opened follows its original: when that says something of it
// no more, for it was forgotten, corrected, took an end or was outdated by
// another note, the copy is taken back. What it says now is opened by a new list
// alone. What is only added to the original leaves the copy as it is.
//
// The copy is taken back where the change is made (follow). A change that comes
// another way, such as one in the store itself, is seen when the copy is read,
// which is not told then, and at the next upkeep or proposal.

// factsIn are the hashes of the facts of a text, without what KARMAX adds to it
// for a reader.
func factsIn(text string) []string {
	var out []string
	for _, t := range textsOf(prefixRe.ReplaceAllString(withoutLive(text), "")) {
		if h := factHash(t); !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// A copy's Facts are those of factsIn, each with the header it stood under after
// a colon (headerKey): a header is told too, and is in no fact. An older row has
// the facts alone.
func factsUnder(text string) []string {
	var out []string
	for _, f := range splitFacts(prefixRe.ReplaceAllString(withoutLive(text), "")) {
		key, _ := headerKey(f)
		if k := factHash(f.text()) + ":" + key; !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// copied are the facts of a copy without their headers.
func copied(c store.MemoryCopy) []string {
	out := strings.Fields(c.Facts)
	for i, f := range out {
		out[i], _, _ = strings.Cut(f, ":")
	}
	return out
}

var headerDate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} — `)

// headerKey tells the header of a section from another, "" for none. One that
// KARMAX made of the first words of the section (sectionHeader) says no more than
// its date, and made is true.
func headerKey(f docFact) (key string, made bool) {
	plain := func(s string) string { return strings.Trim(oneLine(prefixRe.ReplaceAllString(s, "")), "#>.… ") }
	date := headerDate.FindString(f.header)
	title := plain(strings.TrimPrefix(f.header, date))
	if f.header == "" || f.body == "" { // without a body the header is the fact
		return "", true
	}
	if body := plain(f.body); strings.HasPrefix(body, title) {
		title, made = "", true
	}
	if title == "" && date == "" {
		return "", true
	}
	return shortHash(date, title), made
}

// outdated reports that another note says that something in one of these facts
// at a place is so no more.
func (m *Manager) outdated(ctx context.Context, handle string, facts []string) (bool, error) {
	if m.Facts() != FactsMark {
		return false, nil
	}
	at, _, _ := strings.Cut(m.placeOf(ctx, handle), "#")
	ended, err := m.endings([]string{at}, TheOperator)
	if err != nil {
		return false, err
	}
	for x := range ended {
		if x.doc == docKey(m.namespace, at) && slices.Contains(facts, x.fact) {
			return true, nil
		}
	}
	return false, nil
}

// stillStands is the original of a copy, in this namespace, as long as it says
// what the copy says and nothing forbids to tell that: closedToAll is asked
// again, for the note may have been moved to a person's page, or be known by now
// to be from a direct chat. nil is for a copy that has to go.
func (m *Manager) stillStands(ctx context.Context, c store.MemoryCopy) (*MemoryEntry, error) {
	facts := copied(c)
	e, err := m.load(ctx, c.Origin)
	switch {
	case isAbsent(err), errors.Is(err, ErrNotStored), err == nil && (e == nil || e.over()), len(facts) == 0:
		return nil, nil
	case err != nil:
		return nil, err
	}
	now := append(factsIn(e.Content), factsUnder(e.Content)...)
	if slices.ContainsFunc(strings.Fields(c.Facts), func(f string) bool { return !slices.Contains(now, f) }) {
		return nil, nil
	}
	as := *e
	as.ID, as.Content = c.Origin, m.asWritten(e.Content)
	if why, _, err := m.closedToAll(withGroups(ctx, basisGroups(c.Basis)), as, facts, byReading(c.Basis)); err != nil || why != "" {
		return nil, err
	}
	return e, nil
}

// saysOnly reports that a text says nothing but these facts of an original, under
// the headers they were copied with, or none, or one that KARMAX made for the
// copy. A store may have cut the text.
func saysOnly(text, original string, c store.MemoryCopy) bool {
	facts, under, older := copied(c), map[string]bool{}, false // older: a row without headers
	for _, f := range strings.Fields(c.Facts) {
		_, key, has := strings.Cut(f, ":")
		under[key], older = true, older || !has
	}
	for _, f := range splitFacts(prefixRe.ReplaceAllString(withoutLive(text), "")) {
		if key, made := headerKey(f); key != "" && !under[key] && !older && !(made && under[""]) {
			return false
		}
	}
	plain := func(s string) string { return prefixRe.ReplaceAllString(withoutLive(s), "") }
	words := func(t string) string {
		_, t = sectionOf(t)
		return strings.Trim(oneLine(prefixRe.ReplaceAllString(WithoutFactMeta(t), "")), ".… ")
	}
	var said []string
	for _, t := range textsOf(plain(original)) {
		if slices.Contains(facts, factHash(t)) {
			said = append(said, words(t))
		}
	}
	return !slices.ContainsFunc(textsOf(plain(text)), func(t string) bool {
		w := words(t)
		return !slices.Contains(facts, factHash(t)) && !slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, w) })
	})
}

func isOpening(c store.MemoryCopy) bool { return strings.HasPrefix(c.Trail, openPrefix) }

// fileOf is the document a handle is of, or the row of the local store.
func (m *Manager) fileOf(handle string) string {
	if r, queued, err := m.queuedRow(handle); err == nil && queued {
		handle = r.Path
	}
	file, _, _ := strings.Cut(handle, "#")
	return file
}

// follow takes back the open copies of a note that just changed, unless it
// still says what they say. m.mu is not held.
func (m *Manager) follow(ctx context.Context, handle string) {
	if m.factory == nil || handle == "" {
		return
	}
	copies, err := m.db.MemoryCopiesOf(m.namespace, m.fileOf(handle))
	if err != nil {
		m.log.Warn("memory: could not look for the open copies of a note; they are not told once it changed", zap.Error(err))
		return
	}
	// The change is made, so whoever asked for it going away stops nothing.
	if err := m.followed(context.WithoutCancel(ctx), copies); err != nil {
		m.log.Warn("memory: could not take back the copy of a note that changed; it is not told", zap.String("path", handle), zap.Error(err))
	}
}

// followMarks is follow for the notes that a change says are outdated.
func (m *Manager) followMarks(c *store.NoteChange) {
	if c == nil {
		return
	}
	for _, r := range c.Marks {
		if r.Kind == store.MarkOutdated {
			m.follow(context.Background(), r.Old.Path)
		}
	}
}

// followed takes back those of these copies whose original in this namespace
// says them no more.
func (m *Manager) followed(ctx context.Context, copies []store.MemoryCopy) error {
	var errs []error
	for _, c := range copies {
		if c.State == store.CopyTaken || c.From != m.namespace || !isOpening(c) {
			continue
		}
		e, err := m.stillStands(ctx, c)
		if err == nil && e == nil {
			_, err = m.factory.takeBack(ctx, m.agentID, c.Trail)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// followAll is followed for every copy there is.
func (m *Manager) followAll(ctx context.Context) error {
	if m.factory == nil {
		return nil
	}
	all, err := m.db.MemoryCopies("")
	if err != nil {
		return err
	}
	return m.followed(ctx, all)
}

// recallKept is Recall without the copies that were taken back, which a store
// may still find for a while, and without those whose original does not say
// them any more. One whose original cannot be read is left out too, and the
// answer says that there may be more.
func (m *Manager) recallKept(ctx context.Context, q Query, who Asker) (Recalled, error) {
	got, err := m.Recall(ctx, q, who)
	if err != nil || m.factory == nil {
		return got, err
	}
	keep, errs := make([]bool, len(got.Results)), make([]error, len(got.Results))
	var wg sync.WaitGroup
	for i, r := range got.Results {
		wg.Go(func() { keep[i], errs[i] = m.standing(ctx, r.Entry) })
	}
	wg.Wait()
	var out []SearchResult
	for i, r := range got.Results {
		if keep[i] && errs[i] == nil {
			out = append(out, r)
		}
	}
	got.Results = out
	if err := errors.Join(errs...); err != nil {
		m.log.Warn("memory: could not see whether what is shared is still so; it is not told", zap.Error(err))
		if got.DegradedSince.IsZero() {
			got.DegradedSince = wallNow()
		}
	}
	return got, nil
}

// standing reports that what was found is no copy, or one to be told: its
// original stands, and the text found is of that. A store may still give what an
// earlier copy at the same place said.
func (m *Manager) standing(ctx context.Context, found MemoryEntry) (bool, error) {
	handle := found.ID
	if handle == "" {
		return true, nil
	}
	copies, err := m.db.MemoryCopiesAt(m.namespace, m.fileOf(handle))
	if err != nil || len(copies) == 0 {
		return err == nil, err
	}
	for _, c := range copies {
		if c.State == store.CopyTaken {
			continue
		}
		if !isOpening(c) {
			return true, nil
		}
		from := m.factory.For(m.agentID, c.From)
		e, err := from.stillStands(ctx, c)
		if err != nil {
			return false, err
		}
		if e != nil {
			if saysOnly(m.asWritten(found.Content), from.asWritten(e.Content), c) {
				return true, nil
			}
			continue
		}
		if err := from.followed(context.WithoutCancel(ctx), []store.MemoryCopy{c}); err != nil {
			m.log.Warn("memory: could not take back the copy of a note that changed; it is not told", zap.Error(err))
		}
	}
	return false, nil
}
