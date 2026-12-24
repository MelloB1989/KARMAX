package memory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// Facts that expire.
//
// GitLoom expires only what is filed under incidents/, so a plan for this week
// kept as a memory was still being recalled in the next: 482 of the 504
// memories given an expiry in two weeks lost it. A note is the record of live
// work's own kind of fact, and it does end. While notes are on, a memory with
// an expiry is one; reads and forgets here cover them.

// Notes is the part of the record of live work that memory uses. work.Service
// is one.
type Notes interface {
	work.Notes
	work.Boundaries
}

// noteID starts a note's handle.
const noteID = "n_"

func isNote(handle string) bool { return strings.HasPrefix(handle, noteID) }

// ErrNotesOff means facts that expire have nowhere to go.
var ErrNotesOff = errors.New("memory: notes are off")

func (m *Manager) noteStore() Notes {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.notes
}

// AddNote keeps a fact until entry.ExpiresAt. ErrNotesOff when notes are off.
// The same fact from the same message is one note, so that a write that was
// cut off can be made again.
func (m *Manager) AddNote(ctx context.Context, entry MemoryEntry) (work.Note, error) {
	n := m.noteStore()
	if n == nil {
		return work.Note{}, ErrNotesOff
	}
	if entry.ExpiresAt == nil {
		return work.Note{}, errors.New("memory: a note needs an expiry")
	}
	if err := m.checkText(&entry); err != nil {
		return work.Note{}, err
	}
	s := entry.Source
	boundary := s.Boundary
	if boundary == "" && s.Item == "" {
		var err error
		if boundary, err = n.Boundary(ctx, arrivalOf(s)); err != nil {
			return work.Note{}, err
		}
	}
	note := work.Note{Boundary: boundary, Audience: s.audience(), Item: s.Item, Event: s.MessageID,
		Text: strings.TrimSpace(prefixRe.ReplaceAllString(entry.Content, "")), By: firstNonEmpty(s.Person, s.Channel, entry.AgentID),
		ExpiresAt: entry.ExpiresAt.Unix()}
	if s.MessageID != "" {
		held, err := n.Notes(ctx, work.NoteQuery{Item: note.Item, Boundary: note.Boundary, Limit: 200})
		if err != nil {
			return work.Note{}, err
		}
		for _, h := range held {
			if h.Event == note.Event && h.Text == note.Text && h.ExpiresAt == note.ExpiresAt {
				return h, nil
			}
		}
	}
	kept, err := n.AddNote(ctx, note)
	if err != nil {
		return kept, err
	}
	// The map lists only boundaries that events were placed in, so remember
	// this one: a search has to know where to look.
	s.Boundary = kept.Boundary
	m.recordSource(notesDoc, kept.Boundary, s)
	return kept, nil
}

// notesDoc is where memory_sources lists the boundaries that hold notes.
const notesDoc = "notes"

// arrivalOf is where a source's message came in, for the boundary map. What
// came from nowhere known shares one island.
func arrivalOf(s Source) work.Arrival {
	var a work.Arrival
	if s.Conversation != "" {
		a.Chats = []string{work.ChatKey(s.Conversation)}
	}
	if s.Account != "" {
		a.Accounts = []string{work.AccountKey(s.Channel, s.Account)}
	}
	if len(a.Chats)+len(a.Accounts) == 0 {
		a.Accounts = []string{work.AccountKey("karmax", "unattributed")}
	}
	return a
}

// KeepsExpiry reports whether the store would honour this memory's expiry as
// a plain memory.
func (m *Manager) KeepsExpiry(e MemoryEntry) bool {
	return !m.HasRemote() || endsAsAWhole(PathFor(e, nil))
}

// endsAsAWhole reports a document of the only kind GitLoom expires, and then
// with everything in it.
func endsAsAWhole(path string) bool { return strings.HasPrefix(path, "incidents/") }

func (m *Manager) forgetNote(ctx context.Context, id string) error {
	n := m.noteStore()
	if n == nil {
		return fmt.Errorf("%w: %s (notes are off)", ErrNotStored, id)
	}
	if err := n.ForgetNote(ctx, id); errors.Is(err, work.ErrNotFound) {
		return fmt.Errorf("%w: %s", ErrNotStored, id)
	} else if err != nil {
		return err
	}
	return nil
}

// maxNotes bounds the notes one search shows.
const maxNotes = 5

// withNotes leads results with the live notes that answer the query.
func (m *Manager) withNotes(ctx context.Context, query string, topK int, res []SearchResult, opts SearchOpts) []SearchResult {
	if m.notes == nil || len(opts.Tags) > 0 || len(opts.TagsAll) > 0 {
		return res
	}
	notes, err := m.liveNotes(ctx)
	if err != nil {
		m.log.Warn("memory: could not read notes; showing memories only", zap.Error(err))
	}
	var found []SearchResult
	for _, n := range notes {
		if score := matchScore(query, n.Text); score >= minMatch {
			e := noteEntry(n)
			found = append(found, SearchResult{Entry: e, Score: score, Excerpt: truncate(e.Content, 200)})
		}
	}
	slices.SortFunc(found, byScore)
	if found = opts.within(found); len(found) > maxNotes {
		found = found[:maxNotes]
	}
	out := append(found, res...)
	if topK > 0 && len(out) > topK {
		out = out[:topK]
	}
	return out
}

func noteEntry(n work.Note) MemoryEntry {
	until := time.Unix(n.ExpiresAt, 0)
	return MemoryEntry{ID: n.ID, Role: RoleGitLoom, Category: "note", CreatedAt: time.Unix(n.CreatedAt, 0), ExpiresAt: &until,
		Content: n.Text + " (temporary, until " + until.In(OperatorLocation()).Format("2006-01-02 15:04") + ")",
		Source:  Source{Audience: n.Audience, Boundary: n.Boundary, Item: n.Item, MessageID: n.Event, Person: n.By}}
}

// liveNotes are the live notes of every boundary, newest first.
func (m *Manager) liveNotes(ctx context.Context) ([]work.Note, error) {
	mapped, err := m.notes.Mappings(ctx)
	if err != nil {
		return nil, err
	}
	unmapped, err := m.notes.Unmapped(ctx)
	if err != nil {
		return nil, err
	}
	held, err := m.db.MemorySources([]string{docKey(m.namespace, notesDoc)})
	if err != nil {
		return nil, err
	}
	var in []string
	for _, r := range append(mapped, unmapped...) {
		in = append(in, r.Boundary, r.Island)
	}
	for _, r := range held {
		in = append(in, r.Boundary)
	}
	slices.Sort(in)
	var out []work.Note
	for _, b := range slices.Compact(in) {
		if b == "" {
			continue
		}
		got, err := m.notes.Notes(ctx, work.NoteQuery{Boundary: b, Limit: 200})
		if err != nil {
			return out, err
		}
		out = append(out, got...)
	}
	slices.SortFunc(out, func(a, b work.Note) int {
		return newestFirst(time.Unix(a.CreatedAt, 0), time.Unix(b.CreatedAt, 0), a.ID, b.ID)
	})
	return out, nil
}
