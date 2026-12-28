package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
)

// Opening: copying notes of the global namespace into a boundary's shared
// section, after a person has read the list of them.

// NoteKind is what a note is, for whom it may be.
type NoteKind string

const (
	KindOrganisation NoteKind = "organisation" // how things are and are done, told to all
	KindPrivate      NoteKind = "private"      // of a person, or for few
	KindUnsure       NoteKind = "unsure"
)

// ShareJudge says of each note what it is. An answer for fewer notes than it
// was given, or of another kind, makes the rest unsure.
type ShareJudge interface {
	Kinds(ctx context.Context, notes []string) ([]NoteKind, error)
}

// OpenLine is one note of a list. Sum is of its text as it was listed: a note
// that has changed since is not opened by that list.
type OpenLine struct {
	ID     string    `json:"id"`
	Sum    string    `json:"sum"`
	Folder string    `json:"folder"`
	Title  string    `json:"title"`
	Date   time.Time `json:"date,omitzero"`
	From   string    `json:"from"`
	// Text is the whole note, on one line: who opens it has read all of it. A
	// line with other words than the note's opens nothing.
	Text string `json:"text"`
	// Older is a note that is open already, by a copy older than itself.
	Older bool `json:"older,omitempty"`
}

// Proposal is what could be opened. Only Lines are of the organisation.
type Proposal struct {
	Lines           []OpenLine `json:"lines"`
	Private, Unsure int
	Unknown         int // left out: where some of it is from was never recorded
	Outdated        int // left out: another note says that some of it is so no more
	Open            int // that are open and unchanged
	Known           int // judged by an earlier run, and not asked again
	Calls           int // of the judge: made, or to be made in a dry run
	Left            int // not judged, for the calls ran out
}

const (
	judgedAtOnce = 20
	surveyMost   = 100000
	// judgedGroup holds what the judge said of a text, by its sum. Another name
	// has every note judged again, as another question to the judge needs.
	judgedGroup = "memory-share-kind-1"
	openPrefix  = "open:"
)

// openText is what a list tells of a note, and what is copied of it.
func openText(content string) string { return strings.TrimSpace(WithoutFactMeta(withoutLive(content))) }

// onOneLine is a text as a list has it.
func onOneLine(text string) string { return strings.Join(strings.Fields(openText(text)), " ") }

func textSum(text string) string {
	s := sha256.Sum256([]byte(openText(text)))
	return hex.EncodeToString(s[:8])
}

func openTrail(boundary, id string) string { return openPrefix + boundary + ":" + id }

// whyNot is why no list may hold a note, empty when one may.
type whyNot string

const (
	notPrivate  whyNot = "it is private: a person's page, a direct chat's, or it has a secret"
	notUnknown  whyNot = "where some of it is from was never recorded, so it may be from a direct chat"
	notOutdated whyNot = "another note says that some of it is so no more"
)

// closedToAll says why no list may hold a note: it is a person's page or a rule,
// was said in a direct chat, has a secret or something outdated, or is not
// known to be none of these. from is where it is from.
func (m *Manager) closedToAll(ctx context.Context, e MemoryEntry) (why whyNot, from string, err error) {
	if _, _, person := PersonOfPath(e.ID); person || isRule(e) || isNote(e.ID) || IsLoopLog(e) || len(safety.Secrets(e.Content)) > 0 {
		return notPrivate, "", nil
	}
	at, _, _ := strings.Cut(m.placeOf(ctx, e.ID), "#")
	known, err := m.sourcesOf([]string{docKey(m.namespace, at)})
	if err != nil {
		return "", "", err
	}
	of, facts, names := known[docKey(m.namespace, at)], factsIn(e.Content), []string{}
	for _, all := range of {
		if slices.ContainsFunc(all, Source.apart) {
			return notPrivate, "", nil
		}
	}
	for _, f := range facts {
		if len(of[f]) == 0 {
			return notUnknown, "", nil
		}
		for _, s := range of[f] {
			if s.Channel == "" && !s.Mixed { // a record that says it is not known
				return notUnknown, "", nil
			}
			if s.Channel == "" {
				s.Channel = "several"
			}
			if !slices.Contains(names, s.Channel) {
				names = append(names, s.Channel)
			}
		}
	}
	if old, err := m.outdated(ctx, e.ID, facts); err != nil {
		return "", "", err
	} else if old {
		return notOutdated, "", nil
	}
	slices.Sort(names)
	return "", strings.Join(names, ", "), nil
}

// toOpen is a note word for word, without what the marks say of it: nil for none.
func (m *Manager) toOpen(ctx context.Context, id string) (*MemoryEntry, error) {
	e, err := m.As(TheOperator).Load(ctx, id)
	if err != nil || e == nil {
		return nil, err
	}
	e.Content = m.asWritten(e.Content)
	return e, nil
}

// Propose sorts the notes of the global namespace, and opens nothing. With
// dry it asks the judge nothing and only counts the calls.
func (s *Scopes) Propose(ctx context.Context, boundary string, judge ShareJudge, maxCalls int, dry bool) (Proposal, error) {
	if s.shared[boundary] == "" {
		return Proposal{}, fmt.Errorf("%w: %s", ErrNoShared, boundary)
	}
	if judge == nil && !dry {
		return Proposal{}, errors.New("memory: there is no model to judge the notes with")
	}
	g := s.Global()
	if err := g.followAll(ctx); err != nil { // so that what is not told any more is listed again
		return Proposal{}, err
	}
	all, err := g.As(TheOperator).Survey(ctx, surveyMost)
	if err != nil {
		return Proposal{}, err
	}
	copies, err := s.store.MemoryCopies("")
	if err != nil {
		return Proposal{}, err
	}
	said := map[string]string{} // by trail, what was open
	for _, c := range copies {
		if c.State == store.CopyThere {
			said[c.Trail] = c.Said
		}
	}
	answers, err := s.store.KVList(judgedGroup)
	if err != nil {
		return Proposal{}, err
	}
	judged := map[string]NoteKind{}
	for _, a := range answers {
		judged[a.Key] = NoteKind(a.Value)
	}
	var out Proposal
	var lines []OpenLine // to be judged
	put := func(l OpenLine, k NoteKind) {
		switch {
		case k == KindOrganisation && !dry:
			out.Lines = append(out.Lines, l)
		case k == KindPrivate:
			out.Private++
		case k != KindOrganisation:
			out.Unsure++
		}
	}
	for _, listed := range all { // which may be a path and a summary
		e, err := g.toOpen(ctx, listed.ID)
		if err != nil {
			return Proposal{}, err
		}
		if e == nil {
			continue
		}
		why, from, err := g.closedToAll(ctx, *e)
		if err != nil {
			return Proposal{}, err
		}
		switch why {
		case notPrivate:
			out.Private++
			continue
		case notUnknown:
			out.Unknown++
			continue
		case notOutdated:
			out.Outdated++
			continue
		}
		was, open := said[openTrail(boundary, e.ID)]
		if open && was == factHash(openText(e.Content)) {
			out.Open++
			continue
		}
		folder, title := "", e.ID
		if i := strings.LastIndexByte(e.ID, '/'); i >= 0 {
			folder, title = e.ID[:i], e.ID[i+1:]
		}
		at := e.OccurredAt
		if at.IsZero() {
			at = e.CreatedAt
		}
		l := OpenLine{ID: e.ID, Sum: textSum(e.Content), Folder: folder, Title: title, Date: at, From: from, Text: onOneLine(e.Content), Older: open}
		if k, ok := judged[l.Sum]; ok {
			out.Known++
			put(l, k)
			continue
		}
		lines = append(lines, l)
	}
	for part := range slices.Chunk(lines, judgedAtOnce) {
		if maxCalls > 0 && out.Calls >= maxCalls {
			out.Left += len(part)
			continue
		}
		out.Calls++
		if dry {
			continue
		}
		texts := make([]string, len(part))
		for i, l := range part {
			texts[i] = l.Text
		}
		kinds, err := judge.Kinds(ctx, texts)
		if err != nil {
			return out, err
		}
		for i, l := range part {
			k := KindUnsure
			if i < len(kinds) {
				if k = kinds[i]; k != KindOrganisation && k != KindPrivate {
					k = KindUnsure
				}
				// Kept at once: a run that ends early was paid for too.
				if err := s.store.KVSet(judgedGroup, l.Sum, string(k), 0); err != nil {
					return out, err
				}
			}
			put(l, k)
		}
	}
	return out, nil
}

// Opened says what became of each line of a list.
type Opened struct {
	Opened int      `json:"opened"`
	List   string   `json:"list"`          // the list's name, for Close
	Not    []string `json:"not,omitempty"` // the ids that were not, each with why
}

// ListID names a list by its file and by what is in it: another list may have
// the same file name.
func ListID(file string, lines []OpenLine) string {
	of := make([]string, len(lines))
	for i, l := range lines {
		of[i] = l.ID + "\x00" + l.Sum
	}
	slices.Sort(of)
	s := sha256.Sum256([]byte(strings.Join(of, "\x01")))
	return file + "@" + hex.EncodeToString(s[:8])
}

// listParts are a list's file name and its sum, which is empty when only the
// name was given.
func listParts(list string) (file, sum string) {
	if i := strings.LastIndexByte(list, '@'); i >= 0 {
		if b, err := hex.DecodeString(list[i+1:]); err == nil && len(b) == 8 {
			return list[:i], list[i+1:]
		}
	}
	return list, ""
}

// Open copies the notes of a list into the shared section. by is the person
// who read the list. The original stays as it is.
func (s *Scopes) Open(ctx context.Context, boundary, list, by string, lines []OpenLine) (Opened, error) {
	if strings.TrimSpace(by) == "" || strings.TrimSpace(list) == "" {
		return Opened{}, errors.New("memory: an opening needs its list's name and who read it")
	}
	if s.shared[boundary] == "" {
		return Opened{}, fmt.Errorf("%w: %s", ErrNoShared, boundary)
	}
	g := s.Global()
	out := Opened{List: ListID(list, lines)}
	not := func(l OpenLine, why string) { out.Not = append(out.Not, l.ID+": "+why) }
	const changed = "it changed since the list was made"
	for _, l := range lines {
		e, err := g.toOpen(ctx, l.ID)
		if err != nil || e == nil {
			not(l, "it is not there")
			continue
		}
		why, _, err := g.closedToAll(ctx, *e)
		switch {
		case err != nil:
			return out, err
		case why != "":
			not(l, string(why))
			continue
		case l.Sum != textSum(e.Content):
			not(l, changed)
			continue
		case l.Text != onOneLine(e.Content):
			not(l, "its text in the list is not the text of the note. Only whole lines can be taken out of a list: a note is opened as it is or not at all")
			continue
		}
		trail := openTrail(boundary, l.ID)
		if _, err := s.TakeBack(ctx, trail); err != nil { // an older copy
			return out, err
		}
		at := e.OccurredAt
		if at.IsZero() {
			at = e.CreatedAt
		}
		text := openText(e.Content)
		if _, err := s.Put(ctx, MemoryEntry{Role: "system", Content: text, Category: e.Category, OccurredAt: at, Source: Internal("open")},
			For{Shared: boundary}, Trail{ID: trail, Origin: l.ID, List: out.List, By: "person:" + by}); err != nil {
			not(l, err.Error())
			continue
		}
		// It may have changed while it was copied, when there was no copy yet to
		// take back.
		if ok, err := g.stillSays(ctx, l.ID, factsIn(text)); err != nil || !ok {
			if _, err := s.TakeBack(ctx, trail); err != nil {
				return out, err
			}
			not(l, changed)
			continue
		}
		out.Opened++
	}
	return out, nil
}

// Close takes the copies of these notes away, or those of a whole list. A list
// is named as Opened names it, or by its file name if only one was opened by it.
func (s *Scopes) Close(ctx context.Context, boundary, list string, ids []string) (n int, err error) {
	if (list == "") == (len(ids) == 0) {
		return 0, errors.New("memory: close takes ids or a list, and not both")
	}
	all, err := s.store.MemoryCopies("")
	if err != nil {
		return 0, err
	}
	file, sum := listParts(list)
	var lists, trails []string
	for _, c := range all {
		if c.State == store.CopyTaken || !strings.HasPrefix(c.Trail, openTrail(boundary, "")) {
			continue
		}
		if list == "" {
			if slices.Contains(ids, c.Origin) {
				trails = append(trails, c.Trail)
			}
			continue
		}
		if name, is := listParts(c.List); sum != "" && is == sum || sum == "" && name == file {
			trails = append(trails, c.Trail)
			if !slices.Contains(lists, c.List) {
				lists = append(lists, c.List)
			}
		}
	}
	if sum == "" && len(lists) > 1 {
		return 0, fmt.Errorf("memory: several lists were opened by that file name; say which: %s", strings.Join(lists, ", "))
	}
	var errs []error
	for _, t := range trails {
		k, err := s.TakeBack(ctx, t)
		n, errs = n+k, append(errs, err)
	}
	return n, errors.Join(errs...)
}
