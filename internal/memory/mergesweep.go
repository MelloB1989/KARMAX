package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/GitLoomHQ/gitloom-go/gitloom"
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
	Key        string                  `json:"key,omitempty"`
	File       string                  `json:"file"`
	Text       string                  `json:"text"`
	Stood      *Stood                  `json:"stood,omitempty"`
	Meta       string                  `json:"meta,omitempty"`
	Tags       []string                `json:"tags,omitempty"`
	Category   string                  `json:"category,omitempty"`
	Importance int                     `json:"importance,omitempty"`
	OccurredAt time.Time               `json:"occurred_at,omitzero"`
	Source     Source                  `json:"source,omitzero"`
	Sources    []store.MemorySourceRow `json:"sources,omitempty"`
	Said       []store.SaidRow         `json:"said,omitempty"`
	// Cues and Related are those of its document.
	Cues    []string                 `json:"cues,omitempty"`
	Related []string                 `json:"related,omitempty"`
	Row     *store.StoredMemoryEntry `json:"row,omitempty"` // of the local store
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
	// Source is where the new note is recorded to come from, by which what was
	// told since is known. A merge made before this was kept has none.
	Source *Source `json:"source,omitempty"`
	// Brought is what its document did not have before.
	Brought *Unmerge `json:"brought,omitempty"`
}

// Unmerge is what a merged note brought to its document besides its words.
type Unmerge struct {
	Tags    []string `json:"tags,omitempty"`
	Cues    []string `json:"cues,omitempty"`
	Related []string `json:"related,omitempty"`
	// Left is the document as the merge leaves it, by which a later write to
	// it is known. The removal does not carry it.
	Left *docLeft `json:"left,omitempty"`
}

// docLeft is the facts of a document, but for those a merge moves, and what it
// has besides.
type docLeft struct {
	Facts   []string `json:"facts,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	Cues    []string `json:"cues,omitempty"`
	Related []string `json:"related,omitempty"`
	At      int64    `json:"at,omitempty"` // by the clock of the outbox
}

func leftOf(doc *gitloom.StoredMemory, moved map[string]bool) *docLeft {
	l := &docLeft{Cues: doc.Cues, Related: doc.Related}
	l.Tags = slices.DeleteFunc(slices.Clone(userTags(doc)), func(t string) bool { return strings.HasPrefix(t, audiencePrefix) })
	for _, f := range splitFacts(doc.Content) {
		if h := factHash(f.text()); !moved[h] {
			l.Facts = append(l.Facts, h)
		}
	}
	return l
}

// unwritten reports that now shows no write since: the same facts, and no tag,
// cue or link that was not there.
func (l *docLeft) unwritten(now *docLeft) bool {
	within := func(some, all []string) bool {
		return !slices.ContainsFunc(some, func(s string) bool {
			return !slices.ContainsFunc(all, func(a string) bool { return foldKey(a) == foldKey(s) })
		})
	}
	return sameSet(l.Facts, now.Facts, foldKey) && within(now.Tags, l.Tags) && within(now.Cues, l.Cues) && within(now.Related, l.Related)
}

// movedBy are the facts a merge takes out of or puts into a document.
func movedBy(notes []MergeNote, into string) map[string]bool {
	out := map[string]bool{factHash(into): true}
	for _, n := range notes {
		out[factHash(n.Text)] = true
	}
	return out
}

// takesOut is what an undo takes out of the merged note's document besides its
// words: nothing when the document was written to since, as the links, cues and
// tags may be the later note's too. A fact that was only told again there, with
// nothing new, is known by its row in the outbox, which stays a week.
func (m *Manager) takesOut(ctx context.Context, g *gitloomBackend, notes []MergeNote, into mergedInto) (*Unmerge, error) {
	if into.Brought == nil || into.Brought.Left == nil {
		return nil, nil
	}
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()
	doc, err := g.current(cctx, into.Path)
	if isAbsent(err) || err == nil && doc == nil {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if !into.Brought.Left.unwritten(leftOf(doc, movedBy(notes, into.Text))) {
		return nil, nil
	}
	later, err := m.db.MemoryOutboxSince(m.namespace, into.Path, into.Brought.Left.At)
	if err != nil {
		return nil, err
	}
	own := 1 // the merged note's row, and the removal of each original that was there
	for _, n := range notes {
		if n.File == into.Path {
			own++
		}
	}
	if len(later) > own {
		return nil, nil
	}
	u := *into.Brought
	u.Left = nil
	return &u, nil
}

func (u *Unmerge) from(doc *gitloom.StoredMemory) {
	without := func(all, gone []string) []string {
		return slices.DeleteFunc(slices.Clone(all), func(s string) bool {
			return slices.ContainsFunc(gone, func(g string) bool { return foldKey(g) == foldKey(s) })
		})
	}
	tags := without(userTags(doc), u.Tags)
	doc.Tags, doc.UserTags = tags, tags
	doc.Cues, doc.Related = without(doc.Cues, u.Cues), without(doc.Related, u.Related)
}

// broughtBy is what writing entry to path will add to the document there, nil
// when there is none yet: then all of it goes with the note.
func (m *Manager) broughtBy(ctx context.Context, path string, entry MemoryEntry, notes []MergeNote, into string) (*Unmerge, error) {
	m.mu.Lock()
	g := m.remote
	m.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()
	doc, err := g.current(cctx, path)
	if isAbsent(err) || err == nil && doc == nil {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	fresh := func(all, had []string) []string {
		return slices.DeleteFunc(slices.Clone(all), func(s string) bool {
			return strings.HasPrefix(s, audiencePrefix) || slices.ContainsFunc(had, func(h string) bool { return foldKey(h) == foldKey(s) })
		})
	}
	sent := ToGitLoom(entry, path, nil)
	u := &Unmerge{Tags: fresh(sent.Tags, userTags(doc)), Cues: fresh(sent.Cues, doc.Cues), Related: fresh(sent.Related, doc.Related)}
	u.Left = leftOf(doc, movedBy(notes, into))
	if out := g.queueing(); out != nil {
		u.Left.At = out.now().UnixMilli()
	}
	u.Left.Tags = append(u.Left.Tags, u.Tags...)
	u.Left.Cues, u.Left.Related = unionStrings(doc.Cues, sent.Cues, 5), unionStrings(doc.Related, sent.Related, 32)
	return u, nil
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
	n.Cues, n.Related = slices.Clone(doc.Cues), slices.Clone(doc.Related)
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
// them has the words of entry it stays, and only the others go, unless links
// would be lost by that.
func (m *Manager) MergeNow(ctx context.Context, run string, notes []MergeNote, entry MemoryEntry) (gone int, err error) {
	if err := forEverybody(ctx); err != nil {
		return 0, err
	}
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
	if entry.File == "" {
		m.peopleDirs().place(&entry)
	}
	entry.Whole, entry.Source.whole = true, true
	for _, n := range notes {
		entry.Cues, entry.Related = unionStrings(entry.Cues, n.Cues, 5), unionStrings(entry.Related, n.Related, 32)
	}

	into := mergedInto{Text: strings.TrimSpace(prefixRe.ReplaceAllString(entry.Content, ""))}
	i := slices.IndexFunc(notes, func(n MergeNote) bool { return SameFact(n.Text, into.Text) })
	if i >= 0 && m.HasRemote() {
		// A note that stays is not written again, so it cannot take over the
		// links of another's document: then the same words go to that document.
		if j := slices.IndexFunc(notes, func(n MergeNote) bool {
			return n.File != notes[i].File && slices.ContainsFunc(n.Related, func(p string) bool { return p != notes[i].File && !slices.Contains(notes[i].Related, p) })
		}); j >= 0 {
			i, entry.File = -1, notes[j].File
			entry.Person, entry.Part, _ = PersonOfPath(entry.File)
		}
	}
	if i >= 0 {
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
		entry.Related = slices.DeleteFunc(entry.Related, func(p string) bool { return p == into.Path })
		if into.Brought, err = m.broughtBy(ctx, into.Path, entry, notes, into.Text); err != nil {
			return 0, err
		}
	} else {
		into.ID = entry.ID
	}
	if into.Keep == "" {
		into.Source = &entry.Source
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
		give := m.inPlaceOf
		if n.Handle == into.Path && saved.State == SaveQueued {
			// It was alone in its document, which now has the merged note too.
			give = func(ctx context.Context, _ string, saved Saved) error { return m.giveWay(ctx, n, saved) }
		}
		if err := give(ctx, n.Handle, saved); err != nil {
			return 0, m.takeBackMerge(ctx, row, fmt.Errorf("%s: %w", n.Handle, err))
		}
		gone++
	}
	return gone, m.db.SetMergeUndo(row.ID, store.MergeDone)
}

// giveWay queues the removal of a note by its words, for when what saved
// brings is in the store.
func (m *Manager) giveWay(ctx context.Context, n MergeNote, saved Saved) error {
	m.mu.Lock()
	out := m.remote.queueing()
	m.mu.Unlock()
	if out == nil {
		return errors.New("memory: a merge in GitLoom needs the outbox (KARMAX_MEMORY_OUTBOX)")
	}
	by, ok, err := out.byID(saved.ID)
	if err != nil {
		return err
	}
	says := by.added()
	if !ok || len(says) == 0 {
		return fmt.Errorf("%w: nothing on its way takes the place of %s", ErrKept, n.Handle)
	}
	e := MemoryEntry{ID: n.File, Urgency: asked(ctx), After: saved.ID, AfterAt: by.Path, AfterSays: hashedFacts(says)}
	if _, err = out.queue(m.namespace, m.agentID, rowFact, n.File, e, []string{n.Text}, nil); err == nil {
		m.follow(ctx, n.File)
	}
	return err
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

// mergedAt is where the words of a merge are: the document in GitLoom, the row
// in the local store.
func (m *Manager) mergedAt(into mergedInto) string {
	at := firstNonEmpty(into.Keep, into.Path, into.ID)
	if m.HasRemote() {
		at, _, _ = strings.Cut(at, "#")
	}
	return at
}

// changedSince says what became of the note a merge left since, empty when it
// is as it was. The notes it replaced are then not put back: they would say
// again what was forgotten, corrected or outdated.
func (m *Manager) changedSince(ctx context.Context, into mergedInto) (string, error) {
	at := m.mergedAt(into)
	if there, err := m.saysAt(ctx, at, into.Text); err != nil {
		return "", err
	} else if !there {
		return "the note that took their place was changed, merged again or forgotten since (" + at + ")", nil
	}
	doc, h := docKey(m.namespace, at), factHash(into.Text)
	marked, err := m.db.MarksOn([]string{doc})
	if err != nil {
		return "", err
	}
	for _, r := range marked {
		if r.Undone == 0 && (r.Kind == store.MarkOutdated || r.Kind == store.MarkEdited) && r.Old.Doc == doc && r.Old.Fact == h {
			return "the note that took their place was marked out of date since (" + at + ")", nil
		}
	}
	return "", nil
}

// toldSince reports a merged note that somebody else has said since. It goes by
// where the note is recorded to come from: a telling for the same readers as
// the merged note's leaves no record of its own. A merge made before a direct
// chat's record had a name of its own (sourceRows) has the older name.
func (m *Manager) toldSince(into mergedInto) (bool, error) {
	if into.Source == nil {
		return false, nil
	}
	own := map[string]bool{}
	for _, r := range sourceRows(m.namespace, m.mergedAt(into), into.Text, *into.Source, time.Now()) {
		own[r.ID] = true
	}
	doc := docKey(m.namespace, m.mergedAt(into))
	older := sourceID(doc, factHash(into.Text), into.Source.audience(), into.Source.Boundary, "")
	rows, err := m.db.MemorySources([]string{doc})
	return slices.ContainsFunc(rows, func(r store.MemorySourceRow) bool {
		return r.Fact == factHash(into.Text) && !own[r.ID] && !(r.ID == older && isDirect(r) && into.Source.origin() == originDirect)
	}), err
}

// FinishMerges takes back the merges that were cut off, and goes on with the
// undos that were. It says how many there were. The outbox may have finished a
// merge that was cut off, and the merged note may be gone or changed since:
// that merge is closed as made. Nothing is lost by it, as an original goes only
// once the merged note is in the store.
func (m *Manager) FinishMerges(ctx context.Context) (n int, err error) {
	rows, err := m.db.MergeUndos(m.namespace, "")
	if err != nil {
		return 0, err
	}
	for _, r := range rows {
		if r.State != store.MergeBegun && r.State != store.MergeUndoing {
			continue
		}
		if r.State == store.MergeBegun {
			var notes []MergeNote
			var into mergedInto
			if err := errors.Join(json.Unmarshal([]byte(r.Notes), &notes), json.Unmarshal([]byte(r.Merged), &into)); err != nil {
				return n, err
			}
			why, err := m.changedSince(ctx, into)
			if err != nil {
				return n, err
			}
			stand := why != ""
			for _, o := range notes {
				if !stand {
					break
				}
				if stand, err = m.saysAt(ctx, o.File, o.Text); err != nil {
					return n, err
				}
			}
			if why != "" && !stand { // else it was cut off before it changed anything
				m.log.Info("memory: a merge that was cut off is left as it is", zap.String("run", r.Run), zap.String("why", why))
				if err := m.db.SetMergeUndo(r.ID, store.MergeDone); err != nil {
					return n, err
				}
				continue
			}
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
	if err := forEverybody(ctx); err != nil {
		return nil, err
	}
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
			if u.Why, err = m.changedSince(ctx, into); err != nil {
				return out, err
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
	var takes *Unmerge
	if remote != nil {
		if out = remote.queueing(); out == nil {
			return errors.New("memory: an undo in GitLoom needs the outbox (KARMAX_MEMORY_OUTBOX)")
		}
		var err error // before the originals are written there again
		if takes, err = m.takesOut(ctx, remote, notes, into); err != nil {
			return err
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
			Cues: n.Cues, Related: n.Related, OccurredAt: n.OccurredAt, Source: n.Source, Meta: n.Meta, Stood: n.Stood, Moved: true, Whole: true}
		e.Person, e.Part, _ = PersonOfPath(n.File)
		// It cancels a removal that still waits.
		if _, err := out.queueWith(m.namespace, m.agentID, rowFact, n.File, e, nil, nil, with); err != nil {
			return err
		}
	}
	told, err := m.toldSince(into)
	if err != nil {
		return err
	}
	if told {
		m.log.Info("memory: the merged note stays beside what it replaced: somebody else has said it since", zap.String("run", r.Run))
	}
	if into.Keep == "" && !told {
		if out != nil {
			if _, err := out.queue(m.namespace, m.agentID, rowFact, into.Path, MemoryEntry{ID: into.Path, Unmerge: takes}, []string{into.Text}, nil); err != nil {
				return err
			}
		} else if err := m.db.DeleteMemoryEntry(into.ID); err != nil {
			return err
		}
		if err := m.db.DropSaid([]string{saidID(docKey(m.namespace, m.mergedAt(into)), factHash(into.Text))}); err != nil {
			return err
		}
		m.follow(ctx, m.mergedAt(into))
	}
	m.log.Info("memory: a merge was undone", zap.String("run", r.Run), zap.Int("notes", len(notes)))
	return m.db.SetMergeUndo(r.ID, store.MergeUndone)
}
