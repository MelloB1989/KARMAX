package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// What the memory merge (internal/memmerge, KARMAX_MEMORY_MERGE_SWEEP=on) does
// to memory. A merge is written down whole in memory_merge_undo before
// anything changes. One that a crash cut off is taken back by the next run.

// longestMerged is the longest note a merge may rewrite.
const longestMerged = 1500

// MergeNote is one note as a merge finds it, with what it takes to put it back.
type MergeNote struct {
	Handle string `json:"handle"`
	// Key names the note and its words in the merge's ledger.
	Key        string                   `json:"key,omitempty"`
	File       string                   `json:"file"`
	Text       string                   `json:"text"`
	Stood      *Stood                   `json:"stood,omitempty"`
	Meta       string                   `json:"meta,omitempty"`
	Tags       []string                 `json:"tags,omitempty"`
	Category   string                   `json:"category,omitempty"`
	Importance int                      `json:"importance,omitempty"`
	OccurredAt time.Time                `json:"occurred_at,omitzero"`
	Source     Source                   `json:"source,omitzero"`
	Sources    []store.MemorySourceRow  `json:"sources,omitempty"`
	Said       []store.SaidRow          `json:"said,omitempty"`
	Row        *store.StoredMemoryEntry `json:"row,omitempty"` // of the local store
	// Hold is why it may not be merged, empty when it may. Passing says that
	// this is so only for now.
	Hold    string `json:"-"`
	Passing bool   `json:"-"`
}

// mergedInto is what took the place of a merge's notes: a new note, or the one
// of them that said the same already.
type mergedInto struct {
	Keep string `json:"keep,omitempty"`
	ID   string `json:"id,omitempty"`   // of the local store
	Path string `json:"path,omitempty"` // of GitLoom
	Text string `json:"text"`
}

// NeverMerged says why a memory at this handle is never merged, whatever it
// says; empty when it may be.
func NeverMerged(handle string) string {
	file, _, _ := strings.Cut(handle, "#")
	switch {
	case isRulesPath(file) || strings.HasPrefix(file, "rules/") || strings.Contains(file, "/rules/") || strings.HasSuffix("/"+file, "/rules.md"):
		return "a rule"
	case IsLoopLogPath(file):
		return "a loop's log"
	case IsFactPath(file):
		return "a structured fact"
	case IsHowtoPath(file) || strings.HasPrefix(file, skillsTier+"/"):
		return "a how-to"
	case strings.HasPrefix(file, "incidents/"):
		return "it ends"
	}
	return ""
}

// MergeNotes reads notes in full, and says of each whether it may be merged.
func (m *Manager) MergeNotes(ctx context.Context, handles []string) ([]MergeNote, error) {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	local := map[string]store.StoredMemoryEntry{}
	if remote == nil {
		all, err := m.db.ListMemoryEntries(m.namespace, 1<<30)
		if err != nil {
			return nil, err
		}
		for _, e := range all {
			local[e.ID] = e
		}
	}
	out := make([]MergeNote, len(handles))
	texts := make([]string, len(handles))
	for i, h := range handles {
		n := MergeNote{Handle: h, Hold: NeverMerged(h)}
		if n.Hold == "" {
			var err error
			if remote != nil {
				err = m.remoteMergeNote(ctx, remote, &n)
			} else {
				localMergeNote(local, &n)
			}
			if err != nil {
				return nil, err
			}
		}
		if n.Hold == "" && len(n.Text) > longestMerged {
			n.Hold = "too long to rewrite"
		}
		if n.Hold == "" {
			if err := m.mergeRecords(&n); err != nil {
				return nil, err
			}
		}
		out[i], texts[i] = n, n.Text
	}
	held, err := m.HeldFromMerge(handles, texts)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if held[i] && out[i].Hold == "" {
			out[i].Hold, out[i].Passing = "ended or unsettled", true
		}
	}
	return out, nil
}

func localMergeNote(rows map[string]store.StoredMemoryEntry, n *MergeNote) {
	e, ok := rows[n.Handle]
	switch {
	case !ok:
		n.Hold, n.Passing = "it is gone", true
		return
	case e.Pinned:
		n.Hold = "pinned"
	case e.ExpiresAt != nil:
		n.Hold = "it ends"
	case CountFacts(e.Content) > 1:
		n.Hold = "it holds several facts"
	}
	n.File, n.Text = e.ID, strings.TrimSpace(prefixRe.ReplaceAllString(e.Content, ""))
	n.Category, n.Importance, n.OccurredAt, n.Row = e.Category, e.Importance, e.CreatedAt, &e
	_ = json.Unmarshal([]byte(e.Tags), &n.Tags)
}

func (m *Manager) remoteMergeNote(ctx context.Context, g *gitloomBackend, n *MergeNote) error {
	n.File, _, _ = strings.Cut(n.Handle, "#")
	if on, err := m.db.PendingMemoryOutbox(m.namespace, n.File); err != nil {
		return err
	} else if on > 0 {
		n.Hold, n.Passing = "a write to its file is on its way", true
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()
	doc, err := g.current(cctx, n.File)
	if err != nil && !isAbsent(err) {
		return err
	}
	one, err2 := g.load(ctx, n.Handle)
	if err2 != nil {
		return err2
	}
	if err != nil || doc == nil || one == nil {
		n.Hold, n.Passing = "it is gone", true
		return nil
	}
	said := splitFacts(one.Content)
	if len(said) != 1 {
		n.Hold = "it holds several facts"
		return nil
	}
	h, at := factHash(said[0].text()), []int{}
	facts := splitFacts(doc.Content)
	was := Standing{}
	for i, f := range facts {
		was.Order = append(was.Order, Section{Header: f.header, Fact: factHash(f.text())})
		if factHash(f.text()) == h {
			at = append(at, i)
		}
	}
	if len(at) != 1 { // two could not be told apart when one is put back
		n.Hold = "its file does not say it exactly once"
		return nil
	}
	f := facts[at[0]]
	n.Text, n.Meta, n.Stood = f.text(), f.meta, was.of(f.text())
	n.Tags, n.Category, n.OccurredAt = slices.Clone(userTags(doc)), firstNonEmpty(doc.Tier, "facts"), doc.OccurredAt
	switch c := doc.Confidence; { // the way back from confidenceFor
	case c >= 0.99 || slices.Contains(n.Tags, TagPinned):
		// The store tells a pinned note from a critical one by nothing else.
		n.Hold = "pinned or critical"
	case c >= 0.8:
		n.Importance = 3
	case c > 0 && c < 0.5:
		n.Importance = 1
	default:
		n.Importance = 2
	}
	if !staysFor(doc.ExpiresAt) {
		n.Hold = "it ends"
	}
	return nil
}

// mergeRecords adds where a note came from, and holds one that a mark says is
// outdated, or outdates another by, and one still to be compared.
func (m *Manager) mergeRecords(n *MergeNote) error {
	doc, h := docKey(m.namespace, n.File), factHash(n.Text)
	rows, err := m.db.MemorySources([]string{doc})
	if err != nil {
		return err
	}
	var of []Source
	for _, r := range rows {
		var s Source
		if r.Fact == h && json.Unmarshal([]byte(r.Source), &s) == nil {
			n.Sources, of = append(n.Sources, r), append(of, s)
		}
	}
	n.Source = Source{Audience: AudienceOperator}
	if len(of) > 0 {
		n.Source = Narrowest(of...)
	} else if slices.ContainsFunc(rows, isDirect) {
		n.Source.Apart = true // it may be what a direct chat said, reworded in the store
	}
	marked, err := m.db.MarksOn([]string{doc})
	if err != nil {
		return err
	}
	for _, r := range marked {
		if r.Undone == 0 && (r.Kind == store.MarkOutdated || r.Kind == store.MarkEdited) &&
			(r.Old.Doc == doc && r.Old.Fact == h || r.New.Doc == doc && r.New.Fact == h) {
			n.Hold = "a mark says what is out of date in it or by it"
		}
	}
	said, err := m.db.SaidIn([]string{doc})
	if err != nil {
		return err
	}
	for _, r := range said {
		if r.Fact != h {
			continue
		}
		if n.Said = append(n.Said, r); r.Open != 0 && n.Hold == "" {
			n.Hold, n.Passing = "still to be compared", true
		}
	}
	return nil
}

// SameReaders reports notes that the same people may read.
func SameReaders(a, b MergeNote) bool {
	set := func(s []string) []string { return slices.Compact(slices.Sorted(slices.Values(s))) }
	x, y := a.Source, b.Source
	return x.audience() == y.audience() && x.Boundary == y.Boundary && x.OpenTo == y.OpenTo && slices.Equal(set(x.Told), set(y.Told))
}

// MergesSafely reports whether a merge can be made so that a crash loses
// nothing: in the local store, and with GitLoom only through the outbox.
func (m *Manager) MergesSafely() bool { return !m.HasRemote() || m.Waits() }

// MergeNow puts entry in the place of notes, all of them or none. When one of
// them has the words of entry it stays, and only the others go.
func (m *Manager) MergeNow(ctx context.Context, run string, notes []MergeNote, entry MemoryEntry) (gone int, err error) {
	if !m.MergesSafely() {
		return 0, errors.New("memory: a merge in GitLoom needs the outbox (KARMAX_MEMORY_OUTBOX)")
	}
	defer m.answers.drop()
	if err := m.checkText(&entry); err != nil {
		return 0, err
	}
	entry.ID, entry.CreatedAt = uuid.New().String(), time.Now()
	entry.Namespace, entry.AgentID = m.namespace, m.agentID
	entry.Tags = slices.DeleteFunc(slices.Clone(entry.Tags), func(t string) bool { return strings.HasPrefix(t, audiencePrefix) })
	m.peopleDirs().place(&entry)
	entry.Whole, entry.Source.whole = true, true

	into := mergedInto{Text: strings.TrimSpace(prefixRe.ReplaceAllString(entry.Content, ""))}
	if i := slices.IndexFunc(notes, func(n MergeNote) bool { return SameFact(n.Text, into.Text) }); i >= 0 {
		into.Keep = notes[i].Handle
	} else if m.HasRemote() {
		if into.Path = PathFor(entry, nil); NeverMerged(into.Path) != "" {
			return 0, fmt.Errorf("memory: the merged note would be filed at %s", into.Path)
		}
		if there, err := m.saysAt(ctx, into.Path, into.Text); err != nil {
			return 0, err
		} else if there {
			return 0, fmt.Errorf("memory: %s says the merged text already", into.Path)
		}
	} else {
		into.ID = entry.ID
	}
	row := store.MergeUndo{ID: uuid.New().String(), Namespace: m.namespace, Run: run, State: store.MergeBegun, At: time.Now().UnixMilli()}
	a, err := json.Marshal(into)
	if err != nil {
		return 0, err
	}
	b, err := json.Marshal(notes)
	if err != nil {
		return 0, err
	}
	row.Merged, row.Notes = string(a), string(b)
	for _, n := range notes {
		for _, r := range n.Sources {
			var s Source
			if json.Unmarshal([]byte(r.Source), &s) == nil {
				row.Links = append(row.Links, eventLinks([]Source{s})...)
			}
		}
	}
	if err := m.db.AddMergeUndo(row); err != nil {
		return 0, fmt.Errorf("the originals could not be written down first: %w", err)
	}

	saved := Saved{State: SaveStored}
	if into.Keep == "" {
		// Not Save: that may judge it a repeat of a note it is to replace, or
		// of one that says less.
		if saved, err = m.addWith(entry, nil); err != nil {
			return 0, m.takeBackMerge(ctx, row, err)
		}
	}
	for _, n := range notes {
		if n.Handle == into.Keep {
			continue
		}
		if err := m.inPlaceOf(ctx, n.Handle, saved); err != nil {
			return 0, m.takeBackMerge(ctx, row, fmt.Errorf("%s: %w", n.Handle, err))
		}
		gone++
	}
	return gone, m.db.SetMergeUndo(row.ID, store.MergeDone)
}

func (m *Manager) takeBackMerge(ctx context.Context, row store.MergeUndo, cause error) error {
	if err := m.undoMerge(ctx, row); err != nil {
		return fmt.Errorf("%w; taking it back failed too and is tried again at the next run: %w", cause, err)
	}
	return cause
}

// saysAt reports a document that has these words.
func (m *Manager) saysAt(ctx context.Context, path, text string) (bool, error) {
	e, err := m.load(ctx, path)
	if err != nil || e == nil {
		return false, err
	}
	return hashesOf(textsOf(e.Content))[factHash(text)], nil
}

// FinishMerges takes back the merges that were cut off, and goes on with the
// undos that were. It says how many there were.
func (m *Manager) FinishMerges(ctx context.Context) (n int, err error) {
	rows, err := m.db.MergeUndos(m.namespace, "")
	if err != nil {
		return 0, err
	}
	for _, r := range rows {
		if r.State != store.MergeBegun && r.State != store.MergeUndoing {
			continue
		}
		if err := m.undoMerge(ctx, r); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// UndoneMerge is one merge of a run that was undone, or Why it was not.
type UndoneMerge struct {
	Notes []MergeNote
	Why   string
}

// UndoMerges puts back what a run of the merge replaced, the last merge first.
// A merge whose new note was changed or forgotten since is left as it is.
func (m *Manager) UndoMerges(ctx context.Context, run string) ([]UndoneMerge, error) {
	if !m.MergesSafely() {
		return nil, errors.New("memory: an undo in GitLoom needs the outbox (KARMAX_MEMORY_OUTBOX)")
	}
	rows, err := m.db.MergeUndos(m.namespace, run)
	if err != nil {
		return nil, err
	}
	var out []UndoneMerge
	for _, r := range rows {
		var u UndoneMerge
		var into mergedInto
		if err := errors.Join(json.Unmarshal([]byte(r.Notes), &u.Notes), json.Unmarshal([]byte(r.Merged), &into)); err != nil {
			return out, err
		}
		if r.State == store.MergeUndone {
			u.Why = "it was undone before"
		} else if r.State == store.MergeDone {
			at := firstNonEmpty(into.Keep, into.Path, into.ID)
			if there, err := m.saysAt(ctx, at, into.Text); err != nil {
				return out, err
			} else if !there {
				u.Why = "the note that took their place was changed, merged again or forgotten since (" + at + ")"
			}
		}
		if u.Why == "" {
			if err := m.undoMerge(ctx, r); err != nil {
				return out, err
			}
		}
		out = append(out, u)
	}
	return out, nil
}

// undoMerge puts the notes of a merge back and takes out what replaced them.
// Doing it again changes nothing more.
func (m *Manager) undoMerge(ctx context.Context, r store.MergeUndo) error {
	defer m.answers.drop()
	var notes []MergeNote
	var into mergedInto
	if err := errors.Join(json.Unmarshal([]byte(r.Notes), &notes), json.Unmarshal([]byte(r.Merged), &into)); err != nil {
		return err
	}
	if err := m.db.SetMergeUndo(r.ID, store.MergeUndoing); err != nil {
		return err
	}
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	var out *outbox
	if remote != nil {
		if out = remote.queueing(); out == nil {
			return errors.New("memory: an undo in GitLoom needs the outbox (KARMAX_MEMORY_OUTBOX)")
		}
	}
	for _, n := range notes {
		if n.Handle == into.Keep {
			continue
		}
		if err := m.db.AddMemorySources(n.Sources); err != nil {
			return err
		}
		var with *store.NoteChange
		if len(n.Said) > 0 {
			with = &store.NoteChange{Namespace: m.namespace, Seen: -1, Said: n.Said, At: time.Now().UnixMilli()}
		}
		if out == nil {
			if n.Row == nil {
				return errors.New("memory: the note was in GitLoom, which is not configured now: " + n.Handle)
			}
			if with != nil {
				if err := m.db.SaveNoteChange(*with); err != nil {
					return err
				}
			}
			if err := m.db.RestoreMemoryEntry(*n.Row); err != nil {
				return err
			}
			continue
		}
		e := MemoryEntry{ID: n.File, Namespace: m.namespace, AgentID: m.agentID, Content: n.Text, Tags: n.Tags, Importance: n.Importance,
			OccurredAt: n.OccurredAt, Source: n.Source, Meta: n.Meta, Stood: n.Stood, Moved: true, Whole: true}
		e.Person, e.Part, _ = PersonOfPath(n.File)
		// It cancels a removal that still waits.
		if _, err := out.queueWith(m.namespace, m.agentID, rowFact, n.File, e, nil, nil, with); err != nil {
			return err
		}
	}
	if into.Keep == "" {
		at := firstNonEmpty(into.Path, into.ID)
		if out != nil {
			if _, err := out.queue(m.namespace, m.agentID, rowFact, into.Path, MemoryEntry{ID: into.Path}, []string{into.Text}, nil); err != nil {
				return err
			}
		} else if err := m.db.DeleteMemoryEntry(into.ID); err != nil {
			return err
		}
		if err := m.db.DropSaid([]string{saidID(docKey(m.namespace, at), factHash(into.Text))}); err != nil {
			return err
		}
		m.follow(ctx, at)
	}
	m.log.Info("memory: a merge was undone", zap.String("run", r.Run), zap.Int("notes", len(notes)))
	return m.db.SetMergeUndo(r.ID, store.MergeUndone)
}
