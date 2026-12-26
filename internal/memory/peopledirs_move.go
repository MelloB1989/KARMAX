package memory

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"go.uber.org/zap"
)

// MoveStep is how far a move has gone.
type MoveStep string

const (
	// MoveQueued: what moves is queued for the new place, which the store
	// does not show yet. Move again once the outbox has sent it.
	MoveQueued MoveStep = "queued"
	// MoveRemoving: the store shows the new place; the old one's removal is
	// queued.
	MoveRemoving MoveStep = "removing"
	// MoveDone: the new place holds every fact that moved, the old place
	// none, and the old path reads the new one.
	MoveDone MoveStep = "done"
)

// ErrNothingToMove: neither place holds what a move names.
var ErrNothingToMove = errors.New("memory: nothing to move there, and nothing moved")

// Moved is what a move did: how far it went, and the facts it moved.
type Moved struct {
	Step  MoveStep
	Facts []string
}

// Move takes a document, or one section of it ("file.md#section"), or only
// the facts of it named in only, to the document at to. It goes through the
// outbox, the new place first: the old facts are removed only once the store
// itself (not the outbox) shows every one at the new place, so a move that
// stops half-way loses nothing, and calling it again goes on from where it
// stopped. Once all has moved, the old path reads the new one: loads,
// forgets, queued writes and links (store.MovedMemoryPath).
//
// queueOnly is a manager of a command, whose outbox queues and never sends:
// the running KARMAX sends what it queues.
func (m *Manager) Move(ctx context.Context, from, to string, only []string) (Moved, error) {
	file, _, _ := strings.Cut(from, "#")
	if file == to || !strings.HasSuffix(to, ".md") || strings.Contains(to, "#") {
		return Moved{}, errors.New("memory: no move from " + from + " to " + to)
	}
	m.mu.Lock()
	remote := m.remote
	var out *outbox
	if remote != nil {
		out = remote.outboxed()
	}
	m.mu.Unlock()
	if remote == nil || out == nil {
		return Moved{}, errors.New("memory: a move needs GitLoom and the outbox (KARMAX_MEMORY_OUTBOX)")
	}
	// A move to a path makes it a place of its own again, whatever it was
	// moved to before: an undo writes to it, not to where it pointed.
	if err := m.db.DropMemoryPathAlias(to); err != nil {
		return Moved{}, err
	}
	src, err := remote.load(ctx, from)
	if err != nil {
		return Moved{}, err
	}
	dst, err := remote.load(ctx, to)
	if err != nil {
		return Moved{}, err
	}
	held := map[string]bool{}
	if dst != nil {
		for _, f := range splitFacts(WithoutFactMeta(dst.Content)) {
			held[factHash(f.text())] = true
		}
	}
	var facts []docFact
	if src != nil {
		wanted := map[string]bool{}
		for _, t := range only {
			wanted[factHash(t)] = true
		}
		for _, f := range splitFacts(WithoutFactMeta(src.Content)) {
			if len(only) == 0 || wanted[factHash(f.text())] {
				facts = append(facts, f)
			}
		}
	}
	texts := make([]string, len(facts))
	for i, f := range facts {
		texts[i] = f.text()
	}
	if len(facts) == 0 {
		if dst == nil {
			return Moved{}, ErrNothingToMove
		}
		if len(only) == 0 {
			// All moved: the old path reads the new one from now on.
			return Moved{Step: MoveDone}, m.aliasMove(from, file, to)
		}
		return Moved{Step: MoveDone}, nil
	}
	missing := slices.DeleteFunc(slices.Clone(facts), func(f docFact) bool { return held[factHash(f.text())] })
	if len(missing) > 0 {
		if pending, err := m.db.PendingMemoryOutbox(m.namespace, to); err != nil {
			return Moved{}, err
		} else if pending > 0 {
			return Moved{Step: MoveQueued, Facts: texts}, nil // queued before, not sent yet
		}
		slug, part, isFolder := PersonOfPath(to)
		for _, f := range missing {
			e := MemoryEntry{
				ID: to, Content: f.text(), Tags: slices.Clone(src.Tags), Category: src.Category, Importance: src.Importance,
				OccurredAt: dayOf(f.header), ExpiresAt: src.ExpiresAt, EndsApart: src.EndsApart,
				Source: Internal("memory-move"), Namespace: m.namespace, AgentID: m.agentID,
			}
			if isFolder {
				e.Person, e.Part, e.Tags = slug, part, unionTags(e.Tags, []string{PersonTag(slug)})
			}
			if _, err := out.queue(m.namespace, m.agentID, rowFact, to, e, nil, nil); err != nil {
				return Moved{}, err
			}
		}
		return Moved{Step: MoveQueued, Facts: texts}, nil
	}
	// The store shows every fact at the new place: the old ones go.
	if _, err := out.queue(m.namespace, m.agentID, rowFact, file, MemoryEntry{ID: file}, texts, nil); err != nil {
		return Moved{}, err
	}
	m.log.Info("memory: moved", zap.String("from", from), zap.String("to", to), zap.Int("facts", len(texts)))
	return Moved{Step: MoveRemoving, Facts: texts}, nil
}

// aliasMove has the old path read the new one: the file when it was moved
// whole, or the section by itself.
func (m *Manager) aliasMove(from, file, to string) error {
	if from == file {
		return m.db.AliasMemoryPath(file, to, time.Now())
	}
	return m.db.AliasMemoryPath(from, to, time.Now())
}

// QueueOnly gives a manager an outbox that queues and never sends: a command
// beside a running KARMAX, whose sender sends what it queues.
func (m *Manager) QueueOnly() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.remote == nil {
		return errors.New("memory: no GitLoom")
	}
	out, err := newOutbox(m.db, m.log, true, func(string, string) *gitloomBackend { return nil })
	if err != nil {
		return err
	}
	m.remote.out = out
	return nil
}

// dayOf is the day a section's header starts with, at noon: a day, the same
// everywhere.
func dayOf(header string) time.Time {
	if d := headerDay(header, time.UTC); !d.IsZero() {
		return noon(d)
	}
	return time.Time{}
}
