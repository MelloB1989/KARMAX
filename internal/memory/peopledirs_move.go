package memory

import (
	"context"
	"errors"
	"strings"
	"time"
)

// MoveStep is how far a move of one document or section has gone.
type MoveStep string

const (
	// MoveQueued: its facts are queued for the new place, which does not
	// show them yet. Move again once the outbox has sent them.
	MoveQueued MoveStep = "queued"
	// MoveDone: the new place holds every fact, the old place none, and the
	// old path reads the new one.
	MoveDone MoveStep = "done"
)

// ErrNothingToMove: neither place holds what a move names.
var ErrNothingToMove = errors.New("memory: nothing to move there, and nothing moved")

// Move takes a document, or one section of it ("file.md#section"), to a
// person's folder: slug and part (a kind or a part's name). It goes through
// the outbox, the new place first: the old one is removed only once the new
// one shows every fact, so a move that stops half-way loses nothing and a
// second call goes on from where the first stopped. A moved document keeps
// being read at its old path (and links to it follow), until moved back.
func (m *Manager) Move(ctx context.Context, from, slug, part string) (MoveStep, string, error) {
	to := PersonPath(slug, part)
	if !m.HasRemote() {
		return "", to, errors.New("memory: a move needs GitLoom")
	}
	m.mu.Lock()
	out := m.remote.outboxed()
	m.mu.Unlock()
	if out == nil {
		return "", to, errors.New("memory: a move needs the outbox (KARMAX_MEMORY_OUTBOX)")
	}
	file, _, _ := strings.Cut(from, "#")
	if file == to {
		return MoveDone, to, nil
	}
	src, err := m.loadAt(ctx, from)
	if err != nil {
		return "", to, err
	}
	dst, err := m.loadAt(ctx, to)
	if err != nil {
		return "", to, err
	}
	if src == nil {
		// Moved already, all but its alias; or never there.
		if dst == nil {
			return "", to, ErrNothingToMove
		}
		return MoveDone, to, m.aliasMove(from, file, to)
	}
	facts := splitFacts(WithoutFactMeta(src.Content))
	held := map[string]bool{}
	if dst != nil {
		for _, f := range splitFacts(dst.Content) {
			held[factHash(f.text())] = true
		}
	}
	var missing []docFact
	for _, f := range facts {
		if !held[factHash(f.text())] {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		for _, f := range missing {
			e := MemoryEntry{
				Content: f.text(), Tags: unionTags(src.Tags, []string{PersonTag(slug)}), Category: "relationship",
				Person: slug, Part: part, OccurredAt: dayOf(f.header), Importance: 2,
				Source: Internal("memory-move"), Namespace: m.namespace, AgentID: m.agentID,
			}
			e.ID = to
			if _, err := out.queue(m.namespace, m.agentID, rowFact, to, e, nil, nil); err != nil {
				return "", to, err
			}
		}
		return MoveQueued, to, nil
	}
	if err := m.forget(ctx, from); err != nil {
		return "", to, err
	}
	return MoveDone, to, m.aliasMove(from, file, to)
}

// aliasMove has the old path read the new one: the file when it was moved
// whole, or the section by itself.
func (m *Manager) aliasMove(from, file, to string) error {
	if from == file {
		return m.db.AliasMemoryPath(file, to, time.Now())
	}
	return m.db.AliasMemoryPath(from, to, time.Now())
}

// dayOf is the day a section's header starts with, at noon: a day, the same
// everywhere.
func dayOf(header string) time.Time {
	if d := headerDay(header, time.UTC); !d.IsZero() {
		return noon(d)
	}
	return time.Time{}
}
