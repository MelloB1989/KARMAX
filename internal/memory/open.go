package memory

import (
	"cmp"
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
	// Text is the whole note, on one line: who opens it has read all of it.
	Text string `json:"text"`
	// Older is a note that is open already, by a copy older than itself.
	Older bool `json:"older,omitempty"`
}

// Proposal is what could be opened. Only Lines are of the organisation.
type Proposal struct {
	Lines           []OpenLine `json:"lines"`
	Private, Unsure int
	Open            int // that are open and unchanged
	Calls           int // of the judge: made, or to be made in a dry run
	Left            int // not judged, for the calls ran out
}

const (
	judgedAtOnce = 20
	surveyMost   = 100000
)

func textSum(text string) string {
	s := sha256.Sum256([]byte(strings.TrimSpace(WithoutFactMeta(text))))
	return hex.EncodeToString(s[:8])
}

func openTrail(boundary, id string) string { return "open:" + boundary + ":" + id }

// closedToAll reports what no list may hold: a person's page, a rule, what was
// said in a direct chat, and a secret. direct is false for a source that is not known.
func (m *Manager) closedToAll(e MemoryEntry) (bool, string, error) {
	if _, _, person := PersonOfPath(e.ID); person || isRule(e) || isNote(e.ID) || IsLoopLog(e) || len(safety.Secrets(e.Content)) > 0 {
		return true, "", nil
	}
	known, err := m.sourcesOf([]string{docKey(m.namespace, e.ID)})
	if err != nil {
		return false, "", err
	}
	from := map[string]bool{}
	for _, all := range known[docKey(m.namespace, e.ID)] {
		for _, s := range all {
			if s.apart() {
				return true, "", nil
			}
			from[cmp.Or(s.Channel, "unknown")] = true
		}
	}
	names := make([]string, 0, len(from))
	for n := range from {
		names = append(names, n)
	}
	slices.Sort(names)
	return false, cmp.Or(strings.Join(names, ", "), "not known"), nil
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
	var out Proposal
	var lines []OpenLine
	var texts []string
	for _, listed := range all { // which may be a path and a summary
		whole, err := g.Load(WithAsker(ctx, TheOperator), listed.ID)
		if err != nil {
			return Proposal{}, err
		}
		if whole == nil {
			continue
		}
		e := *whole
		closed, from, err := g.closedToAll(e)
		if err != nil {
			return Proposal{}, err
		}
		if closed {
			out.Private++
			continue
		}
		was, open := said[openTrail(boundary, e.ID)]
		if open && was == factHash(e.Content) {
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
		text := strings.Join(strings.Fields(WithoutFactMeta(e.Content)), " ")
		lines = append(lines, OpenLine{ID: e.ID, Sum: textSum(e.Content), Folder: folder, Title: title, Date: at, From: from, Text: text, Older: open})
		texts = append(texts, text)
	}
	for i := 0; i < len(lines); i += judgedAtOnce {
		part, of := lines[i:min(i+judgedAtOnce, len(lines))], texts[i:min(i+judgedAtOnce, len(lines))]
		if maxCalls > 0 && out.Calls >= maxCalls {
			out.Left += len(part)
			continue
		}
		out.Calls++
		if dry {
			continue
		}
		kinds, err := judge.Kinds(ctx, of)
		if err != nil {
			return out, err
		}
		for j, l := range part {
			switch {
			case j < len(kinds) && kinds[j] == KindOrganisation:
				out.Lines = append(out.Lines, l)
			case j < len(kinds) && kinds[j] == KindPrivate:
				out.Private++
			default:
				out.Unsure++
			}
		}
	}
	return out, nil
}

// Opened says what became of each line of a list.
type Opened struct {
	Opened int      `json:"opened"`
	Not    []string `json:"not,omitempty"` // the ids that were not, each with why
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
	var out Opened
	not := func(l OpenLine, why string) { out.Not = append(out.Not, l.ID+": "+why) }
	for _, l := range lines {
		e, err := g.Load(WithAsker(ctx, TheOperator), l.ID)
		if err != nil || e == nil {
			not(l, "it is not there")
			continue
		}
		closed, _, err := g.closedToAll(*e)
		switch {
		case err != nil:
			return out, err
		case closed:
			not(l, "it is private: a person's page, a direct chat's, or it has a secret")
			continue
		case l.Sum != textSum(e.Content):
			not(l, "it changed since the list was made")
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
		if _, err := s.Put(ctx, MemoryEntry{Role: "system", Content: WithoutFactMeta(e.Content), Category: e.Category, OccurredAt: at, Source: Internal("open")},
			For{Shared: boundary}, Trail{ID: trail, Origin: l.ID, List: list, By: "person:" + by}); err != nil {
			not(l, err.Error())
			continue
		}
		out.Opened++
	}
	return out, nil
}

// Close takes the copies of these notes away, or those of a whole list.
func (s *Scopes) Close(ctx context.Context, boundary, list string, ids []string) (n int, err error) {
	if (list == "") == (len(ids) == 0) {
		return 0, errors.New("memory: close takes ids or a list, and not both")
	}
	all, err := s.store.MemoryCopies("")
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, c := range all {
		if c.State == store.CopyTaken || !strings.HasPrefix(c.Trail, openTrail(boundary, "")) || list != "" && c.List != list || list == "" && !slices.Contains(ids, c.Origin) {
			continue
		}
		k, err := s.TakeBack(ctx, c.Trail)
		n, errs = n+k, append(errs, err)
	}
	return n, errors.Join(errs...)
}
