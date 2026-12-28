package memory

import (
	"context"
	"errors"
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

// stillSays reports that a note says all these facts, and that they are so.
func (m *Manager) stillSays(ctx context.Context, handle string, facts []string) (bool, error) {
	e, err := m.load(ctx, handle)
	switch {
	case isAbsent(err), errors.Is(err, ErrNotStored), err == nil && (e == nil || e.over()), len(facts) == 0:
		return false, nil
	case err != nil:
		return false, err
	}
	now := factsIn(e.Content)
	if slices.ContainsFunc(facts, func(f string) bool { return !slices.Contains(now, f) }) {
		return false, nil
	}
	old, err := m.outdated(ctx, handle, facts)
	return !old && err == nil, err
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
		ok, err := m.stillSays(ctx, c.Origin, strings.Fields(c.Facts))
		if err == nil && !ok {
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
		wg.Go(func() { keep[i], errs[i] = m.standing(ctx, r.Entry.ID) })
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

// standing reports that what is at a handle is no copy, or one to be told.
func (m *Manager) standing(ctx context.Context, handle string) (bool, error) {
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
		ok, err := from.stillSays(ctx, c.Origin, strings.Fields(c.Facts))
		if err != nil || ok {
			return ok, err
		}
		if err := from.followed(context.WithoutCancel(ctx), []store.MemoryCopy{c}); err != nil {
			m.log.Warn("memory: could not take back the copy of a note that changed; it is not told", zap.Error(err))
		}
	}
	return false, nil
}
