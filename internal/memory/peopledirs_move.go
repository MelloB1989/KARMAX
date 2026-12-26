package memory

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// MoveStep is how far a move has gone.
type MoveStep string

const (
	// MoveQueued: every fact that moves is queued for the new place, by this
	// call or one before, and the store does not show them all yet. Move again
	// once the outbox has sent them.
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
// stopped. A fact keeps where it came from, and so who may read it, and
// GitLoom's metadata line; a move back brings both back. Once all has moved,
// the old path is a handle of the facts that moved, and of nothing else at the
// new place (see stands); new notes are never filed by it.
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
	if err := m.db.DropMemoryPathAlias(to, factHashes(only)...); err != nil {
		return Moved{}, err
	}
	src, facts, err := moving(ctx, remote, from, only)
	if err != nil {
		return Moved{}, err
	}
	dst, err := remote.load(ctx, to)
	if err != nil {
		return Moved{}, err
	}
	held, err := remote.shows(ctx, to)
	if err != nil {
		return Moved{}, err
	}
	if dst != nil { // without what a queued removal takes out
		still := hashesOf(textsOf(dst.Content))
		maps.DeleteFunc(held, func(h, _ string) bool { return !still[h] })
	}
	texts := factTexts(facts)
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
	sources, err := m.moveSources(file, to, texts)
	if err != nil {
		return Moved{}, err
	}
	missing := slices.DeleteFunc(slices.Clone(facts), func(f docFact) bool { _, ok := held[factHash(f.text())]; return ok })
	if len(missing) > 0 {
		rows, err := out.unsavedOf(m.namespace, to)
		if err != nil {
			return Moved{}, err
		}
		onTheWay := map[string]bool{} // queued before, not sent yet
		for _, r := range rows {
			for _, t := range r.was {
				delete(onTheWay, factHash(t))
			}
			for _, t := range r.added() {
				onTheWay[factHash(t)] = true
			}
		}
		stored, err := remote.shows(ctx, file)
		if err != nil {
			return Moved{}, err
		}
		slug, part, isFolder := PersonOfPath(to)
		for _, f := range missing {
			if onTheWay[factHash(f.text())] {
				continue
			}
			origin := Internal("memory-move")
			if got := sources[factHash(f.text())]; len(got) > 0 {
				origin = Narrowest(got...)
			}
			e := MemoryEntry{
				ID: to, Content: f.text(), Tags: slices.Clone(src.Tags), Category: src.Category, Importance: src.Importance,
				OccurredAt: dayOf(f.header), ExpiresAt: src.ExpiresAt, EndsApart: src.EndsApart,
				Source: origin, Meta: firstNonEmpty(f.meta, stored[factHash(f.text())]), Namespace: m.namespace, AgentID: m.agentID,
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
	if len(only) == 0 {
		if err := m.db.RecordMovedFacts(from, to, factHashes(texts)); err != nil {
			return Moved{}, err
		}
	}
	if _, err := out.queue(m.namespace, m.agentID, rowFact, file, MemoryEntry{ID: file}, texts, nil); err != nil {
		return Moved{}, err
	}
	m.log.Info("memory: moved", zap.String("from", from), zap.String("to", to), zap.Int("facts", len(texts)))
	return Moved{Step: MoveRemoving, Facts: texts}, nil
}

// shows is what the store itself has at a path, by hash, with GitLoom's
// metadata line of each: a load also shows what waits in the outbox, which may
// never get there, and KARMAX's own copy of a new write, which has no such line.
func (g *gitloomBackend) shows(ctx context.Context, path string) (map[string]string, error) {
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()
	out := map[string]string{}
	raw, err := g.client.Get(cctx, path, &gitloom.RecallOptions{Namespace: g.cfg.Namespace})
	if isAbsent(err) || err == nil && raw == nil {
		return out, nil
	} else if err != nil {
		return nil, err
	}
	for _, f := range splitFacts(raw.Content) {
		out[factHash(f.text())] = f.meta
	}
	return out, nil
}

// Holds are the facts a Move of these would take now. It changes nothing.
func (m *Manager) Holds(ctx context.Context, from string, only []string) ([]string, error) {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if remote == nil {
		return nil, errors.New("memory: a move needs GitLoom")
	}
	_, facts, err := moving(ctx, remote, from, only)
	return factTexts(facts), err
}

// moving is the document (or section) at from, nil for none, and which of its
// facts move: those named in only, or all.
func moving(ctx context.Context, remote *gitloomBackend, from string, only []string) (*MemoryEntry, []docFact, error) {
	src, err := remote.load(ctx, from)
	if err != nil || src == nil {
		return nil, nil, err
	}
	facts := splitFacts(src.Content)
	if len(only) > 0 {
		wanted := hashesOf(only)
		facts = slices.DeleteFunc(facts, func(f docFact) bool { return !wanted[factHash(f.text())] })
	}
	return src, facts, nil
}

// moveSources records for a new place where each fact came from as the old one
// has it, and returns that by the fact's hash.
func (m *Manager) moveSources(file, to string, texts []string) (map[string][]Source, error) {
	known, err := m.factSources([]string{file})
	if err != nil {
		return nil, err
	}
	of := known[docKey(m.namespace, file)]
	var rows []store.MemorySourceRow
	for _, t := range texts {
		for _, s := range of[factHash(t)] {
			rows = append(rows, sourceRows(m.namespace, to, t, s, time.Now())...)
		}
	}
	return of, m.db.AddMemorySources(rows)
}

func factTexts(facts []docFact) []string {
	out := make([]string, len(facts))
	for i, f := range facts {
		out[i] = f.text()
	}
	return out
}

func factHashes(texts []string) []string {
	out := make([]string, len(texts))
	for i, t := range texts {
		out[i] = factHash(t)
	}
	return out
}

// stands is what a handle names after the moves of `karmax memory people
// move`: a place, and which of the facts there, by hash. only is nil when it
// names all there is at the place: a handle that was never moved, or an old
// path where notes were filed again since, which are what it names now.
func (m *Manager) stands(ctx context.Context, handle string) (at string, only map[string]bool, err error) {
	to := m.moved(handle)
	if to == handle {
		return handle, nil, nil
	}
	if e, err := m.loadAt(ctx, handle); err != nil {
		return "", nil, err
	} else if e != nil && strings.TrimSpace(e.Content) != "" {
		return handle, nil, nil
	}
	only, err = m.db.MovedFacts(handle)
	return to, only, err
}

// placeOf is the place a handle names (see stands), itself when that cannot be
// told.
func (m *Manager) placeOf(ctx context.Context, handle string) string {
	at, _, err := m.stands(ctx, handle)
	if err != nil {
		return handle
	}
	return at
}

// oldTarget is the document an old handle's facts are in now, and those facts,
// each named by its section. moved is false for a handle that is not an old one.
func (m *Manager) oldTarget(ctx context.Context, g *gitloomBackend, handle string) (path string, was []string, moved bool, err error) {
	at, only, err := m.stands(ctx, handle)
	if err != nil || only == nil {
		return "", nil, false, err
	}
	gone := fmt.Errorf("%w: %s", ErrNotStored, handle)
	path, _, section := strings.Cut(at, "#")
	if section {
		sec, err := g.load(ctx, at)
		if err != nil {
			return "", nil, true, err
		} else if sec == nil {
			return "", nil, true, gone
		}
		in := hashesOf(textsOf(sec.Content))
		maps.DeleteFunc(only, func(h string, _ bool) bool { return !in[h] })
	}
	doc, err := g.load(ctx, path)
	if err != nil {
		return "", nil, true, err
	} else if doc == nil {
		return "", nil, true, gone
	}
	for _, f := range splitFacts(doc.Content) {
		if only[factHash(f.text())] {
			was = append(was, sectionFact(f.header, f.text()))
		}
	}
	if len(was) == 0 {
		return "", nil, true, gone
	}
	return path, was, true, nil
}

// removeAt takes facts out of a document without the outbox.
func (g *gitloomBackend) removeAt(ctx context.Context, path string, was []string) error {
	doc, err := g.load(ctx, path)
	if err != nil {
		return err
	}
	if doc != nil {
		if left, _ := removeFacts(doc.Content, was); strings.TrimSpace(left) == "" {
			return g.forget(ctx, path)
		}
	}
	return g.editDoc(ctx, path, rowFact, MemoryEntry{ID: path}, was)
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
