package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// ErrNoRemote means the store has no relationship graph of its own to read.
// The caller builds one instead, which is what the local tier has always done.
var ErrNoRemote = errors.New("memory: GitLoom is not configured for this namespace")

// The read and maintenance views the app and the reviewer need.
//
// These exist because several features read memory in ways Search does not
// cover: the 3D graph wants the relationship structure, the cleanup flow wants
// a batch to ask a question about, the reviewer wants the oldest time-sensitive
// entries. All three used to query SQLite directly, which was the same thing as
// asking the store — until GitLoom became the store and it silently stopped
// being the same thing.
//
// Everything here answers from whichever store is actually holding memories,
// and each method says what it costs, because "list everything" is cheap
// against a table and is not against a hosted memory.

// Graph is the relationship structure between memories.
type Graph struct {
	Nodes []GraphNode `json:"nodes"`
	Links []GraphLink `json:"links"`
	// Total is how many memories exist, which can exceed the nodes rendered.
	Total int `json:"total"`
	// Truncated reports that the store had more than the limit allowed, and
	// LeftOut how many memories that left out.
	Truncated bool `json:"truncated"`
	LeftOut   int  `json:"left_out"`
}

// GraphNode is one memory in the graph.
type GraphNode struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Content  string `json:"content"`
	Category string `json:"category"`
	// At is when it was last told and Subject what it is about: see Filing.
	At      string `json:"at,omitempty"`
	Subject string `json:"subject,omitempty"`
	// Tags are the memory's own tags, when the store's listing gave them.
	Tags []string `json:"tags,omitempty"`
}

// GraphLink is one relationship.
//
// The json names match what the app already reads for a link, so the graph
// changing where it comes from is invisible to the client.
type GraphLink struct {
	FromID   string `json:"from"`
	ToID     string `json:"to"`
	Relation string `json:"relation"`
}

// HasRemote reports whether GitLoom is the store for this namespace.
//
// Callers use it to choose between asking the store for something it answers
// natively and doing the work themselves — the relationship graph being the
// case that matters, since GitLoom has one and SQLite does not.
func (m *Manager) HasRemote() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.remote != nil
}

// graph returns the relationship structure between memories.
//
// From GitLoom when it is the store: it builds the graph during ingestion, from
// the Related links a memory declares and the cross-mentions in its prose. That
// replaces an LLM pass KARMAX used to run every two hours over the local rows —
// a model call, on a timer, to reconstruct something the store already knew.
//
// Without GitLoom there is nothing to read, and the caller falls back to
// generating links itself.
func (m *Manager) graph(ctx context.Context, limit int) (*Graph, error) {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if remote == nil {
		return nil, ErrNoRemote
	}
	g, held, err := remote.graph(ctx, limit)
	if err != nil {
		return nil, err
	}
	m.file(ctx, remote, g.Nodes, held)
	return g, nil
}

// survey returns what the store holds, cheaply: paths and their summaries, in
// ONE call, without the bodies.
//
// The bodies are the expensive part — one request each against a hosted store —
// and every caller here filters before it needs them. Fetch the survivors with
// load rather than asking for everything up front.
func (m *Manager) survey(ctx context.Context, limit int) ([]MemoryEntry, error) {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if remote != nil {
		return remote.survey(ctx, limit)
	}

	entries, err := m.db.ListMemoryEntries(m.namespace, limit)
	if err != nil {
		return nil, err
	}
	return fromStored(entries), nil
}

// older returns up to limit memories last updated before cutoff, newest first.
func (m *Manager) older(ctx context.Context, cutoff time.Time, limit int) ([]MemoryEntry, error) {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if limit <= 0 || limit > listCap {
		limit = listCap
	}
	if remote != nil {
		return remote.list(ctx, limit, cutoff)
	}

	entries, err := m.db.ListMemoryEntries(m.namespace, 5000)
	if err != nil {
		return nil, err
	}
	var out []MemoryEntry
	for _, e := range fromStored(entries) {
		if e.CreatedAt.Before(cutoff) {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b MemoryEntry) int { return newestFirst(a.CreatedAt, b.CreatedAt, a.ID, b.ID) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// load returns one memory in full.
func (m *Manager) load(ctx context.Context, handle string) (*MemoryEntry, error) {
	at, only, err := m.stands(ctx, handle)
	if err != nil {
		return nil, err
	}
	e, err := m.loadAt(ctx, at)
	if err != nil || e == nil || only == nil {
		return e, err
	}
	facts := slices.DeleteFunc(splitFacts(e.Content), func(f docFact) bool { return !only[factHash(f.text())] })
	if len(facts) == 0 {
		return nil, nil
	}
	e.Content = joinFacts(facts)
	return e, nil
}

// isOld reports a handle whose facts are in another document, path, since a
// move (see oldTarget). A row of the outbox is in no document by its handle.
func isOld(handle, path string) bool {
	file, _, _ := strings.Cut(handle, "#")
	return path != "" && file != path && !strings.HasPrefix(handle, outboxID)
}

// loadAt is load at the path itself, wherever it may have been moved.
func (m *Manager) loadAt(ctx context.Context, handle string) (*MemoryEntry, error) {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if out := remote.outboxed(); out != nil {
		if r, ok, err := out.byID(handle); err != nil {
			return nil, err
		} else if ok && r.empty() {
			return remote.savedAs(ctx, r)
		} else if ok {
			if held, err := m.stillHeld(ctx, remote, r); err != nil || !held {
				return nil, err
			}
			r.entry.ID, r.entry.Content, r.entry.path = r.ID, r.body(), r.Path
			return &r.entry, nil
		}
	}
	if remote != nil {
		return remote.load(ctx, handle)
	}

	entries, err := m.db.ListMemoryEntries(m.namespace, 5000)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.ID == handle {
			out := fromStored([]store.StoredMemoryEntry{e})
			return &out[0], nil
		}
	}
	return nil, nil
}

// savedAs is what a finished row of the outbox added, read from the store: the
// row has only the hashes. nil when the store does not hold all of it any more.
func (g *gitloomBackend) savedAs(ctx context.Context, r row) (*MemoryEntry, error) {
	if r.Status != store.OutboxSaved || len(r.was) == 0 {
		return nil, nil
	}
	doc, err := g.load(ctx, r.Path)
	if err != nil || doc == nil {
		return nil, err
	}
	mine, found := hashesOf(r.was), map[string]bool{}
	facts := slices.DeleteFunc(splitFacts(doc.Content), func(f docFact) bool {
		h := factHash(f.text())
		found[h] = mine[h]
		return !mine[h]
	})
	for h := range mine {
		if !found[h] {
			return nil, nil
		}
	}
	if doc.Content = joinFacts(facts); len(facts) == 1 {
		doc.Content = facts[0].text()
	}
	doc.ID, doc.Source, doc.path = r.ID, r.entry.Source, r.Path
	return doc, nil
}

// stillHeld reports that memory still says what a row of the outbox added.
func (m *Manager) stillHeld(ctx context.Context, remote *gitloomBackend, r row) (bool, error) {
	switch r.Status {
	case store.OutboxSettled, store.OutboxEnded:
		return false, nil
	case store.OutboxPending, store.OutboxPosted, store.OutboxQuarantined:
		gone := hashesOf(remote.out.removed(m.namespace, r.Path))
		return !slices.ContainsFunc(r.added(), func(t string) bool { return gone[factHash(t)] }), nil
	}
	doc, err := remote.load(ctx, r.Path)
	if err != nil || doc == nil {
		return false, err
	}
	have := hashesOf(textsOf(doc.Content))
	return !slices.ContainsFunc(r.added(), func(t string) bool { return !have[factHash(t)] && !strings.Contains(doc.Content, t) }), nil
}

// Update rewrites a memory's content, preserving everything else about it.
//
// The metadata is carried over deliberately: a GitLoom write replaces the whole
// file, so writing just the corrected text would silently drop the tags, cues
// and relationships that make the memory findable — leaving a memory that is
// accurate and unreachable.
func (m *Manager) Update(ctx context.Context, handle, content string) (err error) {
	if err := m.takesAway(ctx, handle); err != nil {
		return err
	}
	if err := safety.CheckWrite(content); err != nil {
		return err
	}
	defer m.answers.drop()
	if withoutLive(content) == "" && content != "" {
		return errOnlyLive
	}
	content = m.masked(content)
	if f := m.facing(handle); f != nil {
		return m.correctFact(ctx, f, handle, content)
	}
	src := m.sourceOfEdit(ctx, handle)
	done := m.editing(ctx, handle, content, time.Time{}, nil, false)
	defer func() { done(err) }()
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if remote != nil && !strings.HasPrefix(handle, outboxID) {
		path, was, moved, err := m.oldTarget(ctx, remote, handle)
		if err != nil {
			return err
		}
		if moved { // only the notes the old handle stands for
			e := edit(path, content, src, Date{})
			e.Urgency = asked(ctx)
			if out := remote.queueing(); out != nil {
				if _, err = out.queue(m.namespace, m.agentID, rowFact, path, e, was, nil); err == nil {
					m.saidLeft(ctx, path)
				}
				return err
			}
			if err := remote.editDoc(ctx, path, rowFact, e, was); err != nil {
				return err
			}
			m.recordSource(path, content, src)
			m.factsLeft(path)
			return nil
		}
	}
	if out := remote.queueing(); out != nil && !strings.Contains(handle, "#") {
		path, was, err := m.queuedTarget(ctx, remote, out, handle)
		if err == nil && path != "" {
			kind := rowWhole
			if strings.HasPrefix(handle, outboxID) {
				kind = rowFact
			}
			e := edit(handle, content, src, Date{})
			e.Urgency = asked(ctx)
			if _, err = out.queue(m.namespace, m.agentID, kind, path, e, was, nil); err == nil {
				m.saidLeft(ctx, path)
			}
		}
		if err != nil || path != "" {
			return err
		}
	}
	if remote != nil {
		if err := remote.editDoc(ctx, handle, rowWhole, edit(handle, content, src, Date{}), nil); err != nil {
			return err
		}
	} else if err := m.db.UpdateMemoryEntry(handle, content); err != nil {
		return err
	}
	m.recordSource(handle, content, src)
	m.factsLeft(handle)
	return nil
}

// edit is the entry of the fact at a handle when only its words change, and
// its date when one is given: without one it stays about what it was about.
func edit(handle, content string, src Source, about Date) MemoryEntry {
	return MemoryEntry{ID: handle, Role: roleEdit, Content: content, CreatedAt: time.Now(), OccurredAt: about.At, DayOnly: about.Day, Source: src}
}

// sourceOfEdit is where a reworded fact comes from: the fact it replaces and
// whoever is changing it, for the narrower of their audiences. The operator who
// tidies up, with their own token or in a turn of theirs, says nothing new, so
// there it stays. It has the time of the change, unless a loop, a timer or a job
// makes it: that is upkeep, and it keeps the date it had.
func (m *Manager) sourceOfEdit(ctx context.Context, handle string) Source {
	of, _ := m.SourceOfFactsIn(ctx, []string{handle})
	out, by := of, SourceFrom(ctx)
	if !operatorsEdit(ctx) {
		out = Narrowest(of, by.AfterTurn(ctx))
	}
	if out.Unasked = false; by.unasked() {
		out.At, out.Dated = of.At, of.toldAt()
	} else {
		out.Dated = time.Now()
	}
	return out
}

// ErrReplaced is a forget by a handle whose fact has just been replaced: what
// is there now is the newer one. Asked again, it goes too.
var ErrReplaced = errors.New("memory: the fact at that handle was just replaced by a newer one, which is kept; ask again to forget the newer one")

// replacedFor is how long a handle may still be meant for the fact before.
const replacedFor = 10 * time.Minute

type replacement struct {
	fact string
	at   time.Time
}

// nowSays notes the fact that a memory says since a write was compared with
// it. A caller that holds the memory's old handle may be about to forget what
// it said before, and the handle of a document or a row does not tell one from
// the other.
func (m *Manager) nowSays(handle, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(m.replaced, func(_ string, r replacement) bool { return now.Sub(r.at) > replacedFor })
	if m.replaced == nil {
		m.replaced = map[string]replacement{}
	}
	m.replaced[handle] = replacement{factHash(text), now}
}

// wasReplaced reports, once, that the text a handle names holds a fact that
// only just took the place of another there.
func (m *Manager) wasReplaced(handle, says string) bool {
	file, _, _ := strings.Cut(handle, "#")
	have := hashesOf(append(textsOf(says), says))
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.replaced[file]
	if !ok || time.Since(r.at) > replacedFor || !have[r.fact] {
		return false
	}
	delete(m.replaced, file)
	return true
}

// asTheNote gives a correction that waits in the outbox the note's end, tags
// and date, as they are now: the note may end, or the store drop it, before
// the correction goes, and the correction says the same note differently. A
// note that ends while it waits is over, its correction with it.
func asTheNote(ctx context.Context, remote *gitloomBackend, path string, e *MemoryEntry) {
	doc, err := remote.known(ctx, path)
	if err != nil || doc == nil {
		return
	}
	if end := doc.ExpiresAt; endsExactly() && !staysFor(end) && !hasEnded(end) {
		e.ExpiresAt = &end
	}
	e.Tags, e.NoteAt = userTags(doc), doc.OccurredAt
}

// ErrNotThisChats is a change to a memory, or its removal, for a turn whose chat
// did not say it.
var ErrNotThisChats = errors.New("memory: it was not said in this chat alone, so only the operator may have it changed or removed")

// takesAway is ErrNotThisChats where MayTakeAway says no. Everything of Manager
// that changes or removes a memory by its handle asks it, so that no tool or
// route can leave it out.
func (m *Manager) takesAway(ctx context.Context, handle string) error {
	if may, err := m.MayTakeAway(ctx, handle); err != nil {
		return fmt.Errorf("could not tell where memory %s is from, so nothing was changed: %w", handle, err)
	} else if !may {
		return ErrNotThisChats
	}
	return nil
}

// forEverybody is ErrNotThisChats for whoever may not change every memory: what
// goes over many chats' memories at once is for nobody else.
func forEverybody(ctx context.Context) error {
	if !behalfOf(ctx).everybody {
		return ErrNotThisChats
	}
	return nil
}

// MayTakeAway reports whether a call may change the fact at a handle, or have
// it forgotten. The operator and KARMAX's own upkeep may change any
// (WithEveryMemory). A turn that is not the operator's changes what was said in
// its own chat and nowhere else: what a whole company may read is not one chat's
// to remove, and what nobody knows the origin of is no chat's. A how-to is the
// operator's.
func (m *Manager) MayTakeAway(ctx context.Context, handle string) (bool, error) {
	by := behalfOf(ctx)
	if by.everybody {
		return true, nil
	}
	own := by.own
	if own.Conversation == "" || m.HoldsHowto(handle) {
		return false, nil
	}
	if isNote(handle) {
		if m.noteStore() == nil {
			return false, nil
		}
		notes, err := m.liveNotes(ctx)
		i := slices.IndexFunc(notes, func(n work.Note) bool { return n.ID == handle })
		// Of its chat a note keeps only whom it is for.
		return i >= 0 && notes[i].Audience == own.Conversation, err
	}
	of, err := m.SourceOfFactsIn(ctx, []string{handle})
	return err == nil && (own.Conversation == of.Conversation || sameChat(own, of) || sameWhole(own, of)), err
}

// mayForget is ErrReplaced when what a handle names was just replaced.
func (m *Manager) mayForget(ctx context.Context, handle string) error {
	place := handle
	if !isNote(handle) {
		place = m.placeOf(ctx, handle)
	}
	file, _, _ := strings.Cut(place, "#")
	m.mu.Lock()
	_, ok := m.replaced[file]
	m.mu.Unlock()
	if !ok || isNote(handle) {
		return nil
	}
	if e, err := m.load(ctx, handle); err == nil && e != nil && m.wasReplaced(place, e.Content) {
		return ErrReplaced
	}
	return nil
}

// ForgetFact removes a memory only when the handle addresses ONE fact, and
// reports whether it did.
//
// The distinction matters because a GitLoom path is a SUBJECT, not a fact:
// every memory about a subject folds into one file as ## sections, and one file
// here holds 166 of them. A staleness review asks about a single item — "that
// June deadline, still open?" — so answering "it's done" must not be read as
// permission to erase everything KARMAX knows about that subject.
//
// Deleting the wrong thing here is unrecoverable from the operator's side: they
// answered a one-line question and would have no idea what went with it. So the
// coarse case keeps the memory and says so, and the caller tells them.
func (m *Manager) ForgetFact(ctx context.Context, handle string) (bool, error) {
	if err := m.takesAway(ctx, handle); err != nil {
		return false, err
	}
	if isNote(handle) || m.facing(handle) != nil {
		if err := m.keepFor(ctx, handle); err != nil {
			return false, err
		}
	}
	if isNote(handle) {
		return true, m.forgetNote(ctx, handle)
	}
	if f := m.facing(handle); f != nil {
		return true, m.forgetFacts(ctx, f, handle)
	}
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if remote == nil {
		// A local row is one fact, so there is nothing to be coarse about.
		if err := m.mayForget(ctx, handle); err != nil {
			return false, err
		}
		return true, m.forget(ctx, handle)
	}

	stored, err := m.load(ctx, handle)
	if err != nil {
		return false, err
	}
	if stored == nil && waitingFor(ctx) == "" {
		// Hidden by a removal that waits: asked for now, it waits no more.
		if done, err := remote.unwait(ctx, m, handle); done || err != nil {
			return done, err
		}
		// The sender may have given the wait up meanwhile, and the fact is back.
		if stored, err = m.load(ctx, handle); err != nil {
			return false, err
		}
	}
	if stored == nil {
		return false, fmt.Errorf("%w: %s", ErrNotStored, handle)
	}
	if CountFacts(stored.Content) > 1 {
		return false, nil
	}
	if m.wasReplaced(m.placeOf(ctx, handle), stored.Content) {
		return false, ErrReplaced
	}
	return true, m.forget(ctx, handle)
}

// Correct records a correction to a memory, and reports whether it replaced
// the whole thing or was added alongside what was already there.
//
// Replacing is right when the handle names ONE fact and wrong when it names a
// subject: overwriting a 166-section file with a single corrected sentence
// would destroy everything KARMAX knows about that subject, silently, in
// response to the operator fixing one detail. In that case the correction is
// appended as a new section, which is how every other fact reaches the file and
// what makes the newer statement win over the older one it contradicts.
//
// The note stays about the day it was about: see CorrectOn.
func (m *Manager) Correct(ctx context.Context, handle, content string) (replaced bool, err error) {
	return m.CorrectOn(ctx, handle, content, Date{})
}

// CorrectOn is Correct for a note whose date was wrong too: about is the right
// one. Its tags, its standing and where it came from stay in either case.
func (m *Manager) CorrectOn(ctx context.Context, handle, content string, about Date) (replaced bool, err error) {
	if IsHowtoPath(handle) {
		return false, refusedHowto("a how-to changes only by being told again as one")
	}
	if err := m.takesAway(ctx, handle); err != nil {
		return false, err
	}
	if err := safety.CheckWrite(content); err != nil {
		return false, err
	}
	defer m.answers.drop()
	if withoutLive(content) == "" && content != "" {
		return false, errOnlyLive
	}
	content = m.masked(content)
	if f := m.facing(handle); f != nil {
		if !about.At.IsZero() {
			return false, fmt.Errorf("%w: %s is dated by when it was told", ErrNoDates, handle)
		}
		return true, m.correctFact(ctx, f, handle, content)
	}
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if remote == nil && !about.At.IsZero() {
		return false, fmt.Errorf("%w: only GitLoom has one", ErrNoDates)
	}
	src := m.sourceOfEdit(ctx, handle)
	done := m.editing(ctx, handle, content, time.Now(), besideOthers, false)
	defer func() { done(err) }()
	if remote == nil {
		if e, err := m.load(ctx, handle); err != nil || e == nil {
			return false, cmp.Or(err, fmt.Errorf("%w: %s", ErrNotStored, handle)) // a note, or nothing: nothing changes
		}
		if err := m.db.UpdateMemoryEntry(handle, content); err != nil {
			return true, err
		}
		m.recordSource(handle, content, src)
		m.factsLeft(handle)
		return true, nil
	}
	out := remote.queueing()
	path, was, err := m.queuedTarget(ctx, remote, out, handle)
	if err != nil {
		return false, err
	}
	if IsHowtoPath(path) {
		return false, refusedHowto("a how-to changes only by being told again as one")
	}
	if isOld(handle, path) {
		handle = path // was says which of its facts
	}
	e := edit(handle, content, src, about)
	if path != "" && out != nil {
		asTheNote(ctx, remote, path, &e)
		e.Urgency = asked(ctx)
		var hist *store.MemoryHistoryRow
		if len(was) > 1 {
			was = nil // several facts: added beside them
		} else if factHash(was[0]) != factHash(content) {
			hist = historyRow(m.namespace, path, plainFacts(was)[0], content, WhyCorrected, src)
		}
		_, err := out.queue(m.namespace, m.agentID, rowFact, path, e, was, hist)
		if err == nil {
			m.saidLeft(ctx, path)
		}
		return len(was) > 0, err
	}
	defer func() {
		if err == nil {
			m.recordSource(handle, content, src)
			m.factsLeft(handle)
		}
	}()
	file, _, section := splitSectionPath(handle)
	if path != "" && !(section && len(was) > 1) {
		if len(was) > 1 {
			was = nil
		}
		return len(was) > 0, remote.editDoc(ctx, path, rowFact, e, was)
	}

	// One fact inside a document, which its words do not find alone there: the
	// corrected statement joins the document and the old section leaves it.
	// Writing the correction AT the section handle would name a file
	// "x.md#slug", which the store refuses.
	if !section {
		return false, fmt.Errorf("%w: %s", ErrNotStored, handle)
	}
	if err := remote.editDoc(ctx, file, rowFact, e, nil); err != nil {
		return false, err
	}
	if err := remote.forget(ctx, handle); err != nil && !errors.Is(err, ErrNotStored) {
		return false, fmt.Errorf("memory: the correction was added to %s but the old fact is still there: %w", file, err)
	}
	return true, nil
}

// CountFacts reports how many separate facts a memory's markdown holds.
//
// Sections are what KARMAX writes one fact into, so counting the ## headers is
// counting the facts — plus the opening paragraph, which is how a document's
// FIRST fact is written: with no header. A file with no headers is one fact.
func CountFacts(content string) int {
	n, lead := 0, false
	for _, line := range strings.Split(content, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "## "):
			n++
		case n == 0 && t != "" && !strings.HasPrefix(t, "#"):
			lead = true
		}
	}
	if lead || n == 0 {
		n++
	}
	return n
}

// graphTiesWait bounds the wait for the store's graph, which is asked at the
// same time as the list. Without it in time the nodes come without ties.
var graphTiesWait = 10 * time.Second

// graph reads the memory for its graph: the nodes are the whole tree, the one
// full list of the store, and the store's own graph gives only the ties between
// them; a tie to a node the tree does not have is dropped. The store's graph
// can hold a part of the memory only, so its nodes are not the picture. When
// the tree cannot be read they are all there is. held are the documents the
// tree has, without the forgotten ones; nil when it could not be read.
func (g *gitloomBackend) graph(ctx context.Context, limit int) (*Graph, map[string]bool, error) {
	type answer struct {
		res *gitloom.GraphResult
		err error
	}
	asked := make(chan answer, 1)
	go func() {
		cctx, cancel := context.WithTimeout(ctx, min(g.cfg.Timeout, graphTiesWait))
		defer cancel()
		res, err := g.client.Graph(cctx, &gitloom.RecallOptions{Namespace: g.cfg.Namespace, Limit: limit})
		asked <- answer{res, err}
	}()
	surveyed, listErr := g.survey(ctx, 0)
	ties := <-asked
	if ties.err != nil {
		g.log.Warn("memory: the store's graph could not be read; the nodes come without ties", zap.Error(ties.err))
		ties.res = &gitloom.GraphResult{}
		if listErr != nil {
			return nil, nil, listErr
		}
	}
	storeTitles := map[string]string{}
	for _, n := range ties.res.Nodes {
		if n.Kind != "dir" {
			storeTitles[n.Path] = n.Title
		}
	}

	out := &Graph{}
	files := map[string]bool{}
	var held map[string]bool
	if listErr == nil && len(surveyed) > 0 {
		// A document may come as its sections; it is one node all the same,
		// with its own summary only, as the store's graph had it.
		held = map[string]bool{}
		summaries := map[string]string{}
		for _, s := range surveyed {
			doc, section, _ := strings.Cut(s.ID, "#")
			if _, had := summaries[doc]; section == "" || !had {
				summaries[doc] = s.Content
			}
			if held[doc] {
				continue
			}
			held[doc] = true
			out.Nodes = append(out.Nodes, GraphNode{ID: doc, Category: s.Category})
		}
		for i := range out.Nodes {
			n := &out.Nodes[i]
			summary := summaries[n.ID]
			n.Title = firstNonEmpty(storeTitles[n.ID], summaryTitle(summary), graphTitleFor("", n.ID))
			n.Content = firstNonEmpty(summary, n.Title)
			files[n.ID] = true
		}
	} else {
		// Without the tree, the store's graph is all there is, as it always was.
		out.Truncated = ties.res.Truncated
		for _, n := range ties.res.Nodes {
			// Directories are structure, not memories. Rendering them as nodes puts
			// "facts" and "facts/context" in the graph as though they were things
			// the operator was told.
			if n.Kind == "dir" || files[n.Path] {
				continue
			}
			files[n.Path] = true
			out.Nodes = append(out.Nodes, GraphNode{
				ID:       n.Path,
				Title:    firstNonEmpty(n.Title, graphTitleFor("", n.Path)),
				Content:  n.Title,
				Category: firstNonEmpty(n.Tier, "facts"),
			})
		}
	}
	for _, e := range ties.res.Edges {
		// An edge to a node that is not drawn would render as a link into nothing.
		if !files[e.Src] || !files[e.Dst] {
			continue
		}
		out.Links = append(out.Links, GraphLink{
			FromID: e.Src, ToID: e.Dst, Relation: firstNonEmpty(e.Label, "related"),
		})
	}
	out.Total = len(out.Nodes)
	return out, held, nil
}

// survey lists memories: the newest-updated for a limit one call serves, else the whole tree.
func (g *gitloomBackend) survey(ctx context.Context, limit int) ([]MemoryEntry, error) {
	if limit > 0 && limit <= listCap {
		return g.list(ctx, limit, time.Time{})
	}
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()

	res, err := g.client.Tree(cctx, &gitloom.TreeOptions{Namespace: g.cfg.Namespace, Depth: 8})
	if err != nil {
		if isNamespaceMissing(err) {
			return nil, nil
		}
		g.setHealth(false, err)
		return nil, err
	}
	g.setHealth(true, nil)

	leaves := leafNodes(&res.Tree, nil)
	if limit > 0 && len(leaves) > limit {
		leaves = leaves[:limit]
	}
	out := make([]MemoryEntry, 0, len(leaves))
	for _, l := range leaves {
		content := strings.TrimSpace(l.Summary)
		if content == "" {
			content = graphTitleFor(l.Title, l.Path)
		}
		if _, ok := g.asKnown(l.Path, content, time.Time{}); !ok {
			continue // forgotten, though this reader may not have caught up
		}
		out = append(out, MemoryEntry{
			ID: l.Path, Namespace: g.cfg.Namespace, Role: RoleGitLoom,
			Content: content, Category: firstNonEmpty(l.Tier, "facts"),
		})
	}
	return out, nil
}

// load fetches one memory in full, with the date it was last written.
func (g *gitloomBackend) load(ctx context.Context, path string) (*MemoryEntry, error) {
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()

	m, err := g.with(cctx, path, true)
	if err != nil {
		if isAbsent(err) {
			return nil, nil
		}
		g.setHealth(false, err)
		return nil, err
	}
	if m == nil {
		return nil, nil
	}
	g.setHealth(true, nil)
	// A section KARMAX has forgotten is not there, whatever the store says yet.
	unhidden := waitingFor(ctx) != ""
	content, ok := g.asKnownBut(path, m.Title, m.Content, updatedAt(m), unhidden)
	if !ok {
		return nil, nil
	}
	if file, _, section := strings.Cut(path, "#"); section && m.Title != "" {
		// The store answers a section without its header, which is what a
		// queued removal of one section names it by.
		if out := g.outboxed(); out != nil {
			named := factsNamed(out.removedBut(g.local, file, unhidden))
			fs := splitFacts(content)
			if len(fs) > 0 && !slices.ContainsFunc(fs, func(f docFact) bool { return !named(docFact{header: m.Title, body: f.text()}) }) {
				return nil, nil
			}
		}
	}

	return &MemoryEntry{
		ID: m.Path, Namespace: g.cfg.Namespace, Role: RoleGitLoom,
		Content: strings.TrimSpace(content), Tags: userTags(m),
		Category: firstNonEmpty(m.Tier, "facts"),
		// Updated over Created: staleness is about when a fact was last
		// confirmed, not when it was first written down.
		CreatedAt: firstTime(stamp(m.UpdatedAt, m.Updated), stamp(m.CreatedAt, m.Created)), OccurredAt: m.OccurredAt,
		ends: m.ExpiresAt,
	}, nil
}

// fromStored converts local rows to the shared entry shape.
func fromStored(entries []store.StoredMemoryEntry) []MemoryEntry {
	out := make([]MemoryEntry, 0, len(entries))
	for _, e := range entries {
		var tags []string
		_ = json.Unmarshal([]byte(e.Tags), &tags)
		out = append(out, MemoryEntry{
			ID: e.ID, AgentID: e.AgentID, Namespace: e.Namespace, Role: e.Role,
			Content: e.Content, Tags: tags, Category: e.Category,
			Importance: e.Importance, Pinned: e.Pinned, CreatedAt: e.CreatedAt,
		})
		if e.ExpiresAt != nil {
			out[len(out)-1].ends = *e.ExpiresAt
		}
	}
	return out
}

// summaryTitle takes the first clause of a summary as a node label.
func summaryTitle(summary string) string {
	s := strings.TrimSpace(summary)
	if s == "" {
		return ""
	}
	if i := strings.IndexAny(s, ".\n"); i > 12 {
		s = s[:i]
	}
	if len(s) > 70 {
		s = s[:70] + "…"
	}
	return s
}

// graphTitleFor names a node, falling back to its filename.
func graphTitleFor(title, path string) string {
	if t := strings.TrimSpace(title); t != "" {
		return t
	}
	if slug, part, ok := PersonOfPath(path); ok {
		// Every person's folder has a profile.md: the folder says whose.
		return strings.ReplaceAll(slug, "-", " ") + " (" + part + ")"
	}
	name := path
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSuffix(name, ".md")
	return strings.ReplaceAll(name, "-", " ")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// SortByOldest orders entries stalest-first, which is what a review wants.
func SortByOldest(entries []MemoryEntry) {
	slices.SortFunc(entries, func(a, b MemoryEntry) int { return newestFirst(b.CreatedAt, a.CreatedAt, a.ID, b.ID) })
}
