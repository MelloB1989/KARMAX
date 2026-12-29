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
// cut off can be made again. With endsExactly the same fact is one note
// whoever says it, with the end last told.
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
	note, err := noteOf(ctx, n, entry)
	if err != nil {
		return work.Note{}, err
	}
	if !endsExactly() {
		if note.Event != "" {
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
		return m.keepNote(ctx, n, note, entry)
	}
	var kept work.Note
	_, err = m.judged(entry.Content, func() (v verdict, err error) {
		same, newer, err := m.sameNotes(ctx, n, note, EventTime(entry))
		if err != nil {
			return v, err
		}
		if newer != nil {
			kept = *newer
			return says(newer.ID, newer.Text, entry), nil
		}
		// What memory holds in these words now ends with the note, unless it
		// was told after it.
		old := inTheWords(m.near(ctx, entry, ReconcileConfig{}.withDefaults().Candidates, reachOf(entry)), entry)
		old = slices.DeleteFunc(old, func(h held) bool { return h.newer(EventTime(entry)) })
		v.do = func() (_ Saved, err error) {
			if at := slices.IndexFunc(same, func(h work.Note) bool { return oneEnd(time.Unix(h.ExpiresAt, 0), *entry.ExpiresAt) }); at >= 0 {
				kept, same = same[at], slices.Delete(same, at, at+1)
			} else if kept, err = m.keepNote(ctx, n, note, entry); err != nil {
				return Saved{}, err
			}
			for _, h := range old {
				if err := m.retire(ctx, h, entry, WhyUpdated); err != nil {
					return Saved{}, err
				}
			}
			return Saved{}, forgetNotes(ctx, n, same)
		}
		return v, nil
	})
	if f := m.rules(); err == nil && f.on() && f.Mode.Learns() {
		err = m.answersEnd(ctx, f, entry)
	}
	return kept, err
}

// answersEnd tells the memory rules that what they hold in the words of a note
// ends with it. One that was told after the note, or ends then, is left.
func (m *Manager) answersEnd(ctx context.Context, f *facts, entry MemoryEntry) error {
	hash := factHash(strings.TrimSpace(prefixRe.ReplaceAllString(entry.Content, "")))
	at := EventTime(entry)
	var claims []Claim
	f.mu.Lock()
	sp, err := f.space(m.namespace)
	if err == nil {
		for _, id := range sp.ids() {
			for _, v := range sp.questions[id].values {
				if !v.live() || len(v.said) == 0 || oneEnd(v.until, *entry.ExpiresAt) {
					continue
				}
				t := v.said[len(v.said)-1]
				if factHash(t.Text) != hash && factHash(t.Words) != hash || at.Before(t.At) {
					continue
				}
				claims = append(claims, Claim{About: t.About, Handle: t.Handle, What: t.What, Value: t.Value, Text: t.Text, Asked: t.Asked,
					Kind: KindStated, Until: *entry.ExpiresAt, of: id})
			}
		}
	}
	f.mu.Unlock()
	if err != nil || len(claims) == 0 {
		return err
	}
	s := entry.Source
	s.MessageID, s.At, s.Dated = s.MessageID+":ends:"+hash, at, firstTime(s.toldAt(), f.now())
	return m.Learn(ctx, Said{Source: s, Claims: claims})
}

// keepNote adds a note and remembers where it is and when it was told.
func (m *Manager) keepNote(ctx context.Context, n Notes, note work.Note, entry MemoryEntry) (work.Note, error) {
	kept, err := n.AddNote(ctx, note)
	if err != nil {
		return kept, err
	}
	// The map lists only boundaries that events were placed in, so remember
	// this one: a search has to know where to look.
	s := entry.Source
	s.Boundary = kept.Boundary
	m.recordSource(notesDoc, kept.Boundary, s)
	if endsExactly() {
		s.At, s.Dated = EventTime(entry), firstTime(s.toldAt(), time.Now())
		m.recordSource(kept.ID, kept.Text, s) // for sameNotes
	}
	return kept, nil
}

// notesSaying are the notes in the words of a fact that is for good, or that is
// over: they go once it is saved. newer is one that was told after it. A fact
// with an end to come leaves them: another note takes their place, not a memory.
func (m *Manager) notesSaying(ctx context.Context, entry MemoryEntry) (same []work.Note, newer *work.Note, err error) {
	n := m.noteStore()
	if n == nil || !endsExactly() || entry.ExpiresAt != nil && !entry.over() {
		return nil, nil, nil
	}
	note, err := noteOf(ctx, n, entry)
	if err == nil {
		same, newer, err = m.sameNotes(ctx, n, note, EventTime(entry))
	}
	if err != nil && !entry.over() {
		m.log.Warn("memory: could not look for notes that say a fact", zap.Error(err))
		return nil, nil, nil
	}
	return same, newer, err
}

func noteOf(ctx context.Context, n Notes, entry MemoryEntry) (work.Note, error) {
	s := entry.Source
	boundary := s.Boundary
	if boundary == "" && s.Item == "" {
		var err error
		if boundary, err = n.Boundary(ctx, arrivalOf(s)); err != nil {
			return work.Note{}, err
		}
	}
	var ends int64
	if entry.ExpiresAt != nil {
		ends = entry.ExpiresAt.Unix()
	}
	return work.Note{Boundary: boundary, Audience: s.audience(), Item: s.Item, Event: s.MessageID,
		Text: strings.TrimSpace(prefixRe.ReplaceAllString(entry.Content, "")), By: firstNonEmpty(s.Person, s.Channel, entry.AgentID),
		ExpiresAt: ends}, nil
}

// sameNotes are the live notes that say what note does to the same people, or
// newer, one of them that was told after at.
func (m *Manager) sameNotes(ctx context.Context, n Notes, note work.Note, at time.Time) (same []work.Note, newer *work.Note, err error) {
	held, err := n.Notes(ctx, work.NoteQuery{Item: note.Item, Boundary: note.Boundary, Limit: 200})
	if err != nil {
		return nil, nil, err
	}
	for _, h := range held {
		if factHash(h.Text) != factHash(note.Text) || h.Audience != note.Audience || h.Item != note.Item {
			continue
		}
		known, err := m.factSources([]string{h.ID})
		if err != nil {
			return nil, nil, err
		}
		told := time.Unix(h.CreatedAt, 0)
		for _, s := range known[docKey(m.namespace, h.ID)][factHash(h.Text)] {
			told = s.At
		}
		if at.Before(told) {
			return nil, &h, nil
		}
		same = append(same, h)
	}
	return same, nil, nil
}

func forgetNotes(ctx context.Context, n Notes, old []work.Note) error {
	for _, h := range old {
		if err := n.ForgetNote(ctx, h.ID); err != nil && !errors.Is(err, work.ErrNotFound) {
			return err
		}
	}
	return nil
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
