package memory

import (
	"context"
	"errors"
	"slices"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// Judging and writing.
//
// What a new fact makes of those that are held is judged first and written
// after. Judging asks the store and a model and may take a minute, so it is
// done without a lock. Writing takes deciding, which every path that judges
// takes for this and nothing else, and first looks whether something like it
// was written meanwhile: then it is judged again, or two at once would each be
// new.
//
// Order: facts.learning before deciding, never the other way round.

const (
	judgeMost   = 3    // times one fact is judged; then the last judgement holds
	writesKept  = 256  // the latest writes that are looked through
	writtenLike = 0.25 // the share of words that makes a write matter to a judgement
)

// wrote is one write, by its place among all of them.
type wrote struct {
	n    int
	text string
}

// verdict is a judgement ready to be written. do holds deciding, so it only
// writes; after runs without it, and may take facts.learning.
type verdict struct {
	do    func() (Saved, error)
	after func() error
	// last is done instead when other processes go on writing: do then says
	// store.ErrMarksMoved. Nil where nothing of theirs matters.
	last func() (Saved, error)
}

// judged writes what judge comes to. judge may run more than once and must
// change nothing.
func (m *Manager) judged(text string, judge func() (verdict, error)) (Saved, error) {
	for try := 1; ; try++ {
		from := m.writes()
		v, err := judge()
		if err != nil {
			return Saved{}, err
		}
		saved, stale, err := m.write(text, from, try < judgeMost, v.do)
		if errors.Is(err, store.ErrMarksMoved) {
			if stale = try < judgeMost; !stale {
				saved, _, err = m.write(text, from, false, v.last)
			}
		}
		if stale {
			m.log.Info("memory: judged again, as something was written meanwhile", zap.Int64("times", m.rejudged.Add(1)))
			continue
		}
		if err == nil && v.after != nil {
			err = v.after()
		}
		return saved, err
	}
}

// writes is how many writes there were.
func (m *Manager) writes() int {
	m.deciding.Lock()
	defer m.deciding.Unlock()
	return m.wroteN
}

// write runs do under the lock, unless it may still be judged again and
// something like text was written since from.
func (m *Manager) write(text string, from int, again bool, do func() (Saved, error)) (saved Saved, stale bool, err error) {
	m.deciding.Lock()
	defer m.deciding.Unlock()
	if again && m.wroteLike(text, from) {
		return Saved{}, true, nil
	}
	saved, err = do()
	m.wroteN++ // also when it failed: part of it may be there
	m.lately = append(m.lately, wrote{m.wroteN, text})
	if n := len(m.lately) - writesKept; n > 0 {
		m.lately = slices.Delete(m.lately, 0, n)
	}
	return saved, false, err
}

// wroteLike reports a write since from that a judgement of text may depend on.
// deciding is held.
func (m *Manager) wroteLike(text string, from int) bool {
	if m.wroteN == from {
		return false
	}
	if len(m.lately) == 0 || m.lately[0].n > from+1 {
		return true // too many to know
	}
	return slices.ContainsFunc(m.lately, func(w wrote) bool {
		return w.n > from && (matchScore(text, w.text) >= writtenLike || matchScore(w.text, text) >= writtenLike)
	})
}

// saveJudged saves a fact as what it makes of those that are held says. It is
// for a fact that is compared: by the memory rules, by a Reconciler, or, with
// neither, by its words and its end only.
func (m *Manager) saveJudged(ctx context.Context, rules *facts, entry MemoryEntry) (Saved, error) {
	m.mu.Lock()
	decider, cfg := m.reconcile, m.reconcileCfg.withDefaults()
	m.mu.Unlock()
	return m.judged(entry.Content, func() (v verdict, err error) {
		e := entry
		notes, newer, err := m.notesSaying(ctx, e)
		if err != nil {
			return v, err
		}
		if newer != nil {
			return says(newer.ID, newer.Text, e), nil
		}
		switch {
		case rules.on():
			v, err = m.besides(ctx, rules, e)
		case decider != nil:
			v, err = m.reconciled(ctx, decider, cfg, &e)
		default:
			v, err = m.otherwise(ctx, e)
		}
		if err != nil {
			return v, err
		}
		do := v.do
		if do == nil && e.over() {
			do = func() (Saved, error) { return Saved{State: SaveOver}, nil }
		} else if do == nil {
			do = func() (Saved, error) { return m.add(e) }
		}
		andNotes := func(do func() (Saved, error)) func() (Saved, error) {
			return func() (Saved, error) {
				saved, err := do()
				if err == nil {
					err = forgetNotes(ctx, m.noteStore(), notes) // the fact is held, or over
				}
				return saved, err
			}
		}
		if v.do = andNotes(do); v.last != nil {
			v.last = andNotes(v.last)
		}
		return v, nil
	})
}

// overNotes forgets the notes in the words of a fact that is kept as claims.
func (m *Manager) overNotes(ctx context.Context, entry MemoryEntry) error {
	notes, newer, err := m.notesSaying(ctx, entry)
	if err != nil || newer != nil || len(notes) == 0 {
		return err
	}
	_, _, err = m.write(entry.Content, 0, false, func() (Saved, error) { return Saved{}, forgetNotes(ctx, m.noteStore(), notes) })
	return err
}

// says is the verdict on a fact that is held as it is told, or was told later
// than now: nothing is written.
func says(handle, text string, e MemoryEntry) verdict {
	return verdict{do: func() (Saved, error) {
		if e.over() {
			return Saved{State: SaveOver}, nil
		}
		return Saved{State: SaveSame, Of: handle, Was: text}, nil
	}}
}
