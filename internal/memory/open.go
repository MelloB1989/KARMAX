package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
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
	// From is where it is from, or notRecorded or fromSchedule. Sum is of
	// those two too. Warning is what they mean to who reads the list.
	From    string `json:"from"`
	Warning string `json:"warning,omitempty"`
	// Text is the whole note, on one line: who opens it has read all of it. A
	// line with other words than the note's opens nothing.
	Text string `json:"text"`
	// Older is a note that is open already, by a copy older than itself.
	Older bool `json:"older,omitempty"`
	// Fact is set when the line is of one fact of the note, and Text is that
	// fact: something else in the note is not for all.
	Fact string `json:"fact,omitempty"`
	// Group is where it is known from that a chat it was said in is a group.
	Group string `json:"group,omitempty"`
}

// JudgeByWords is what whoever reads a list has to know of its From.
const JudgeByWords = "From says where a note was written, not that it was never said in a direct chat: judge each line by what it says."

// Proposal is what could be opened. Only Lines are of the organisation.
type Proposal struct {
	Read            string     `json:"read"` // JudgeByWords, for whoever reads the list
	Lines           []OpenLine `json:"lines"`
	Private, Unsure int
	Unknown         int  // where some of it is from was never recorded: left out, or with OnlyUnknown looked at
	Scheduled       int  // the same, of what a loop or a timer wrote down
	OnlyUnknown     bool // the list is of those two alone
	Recorded        int  // left out with OnlyUnknown: they are for the usual list
	Parted          int  // notes of which only some facts are in the list, each a line of its own
	Outdated        int  // left out: another note says that some of it is so no more
	Open            int  // that are open and unchanged
	Known           int  // judged by an earlier run, and not asked again
	Calls           int  // of the judge: made, or to be made in a dry run
	Left            int  // not judged, for the calls ran out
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

// What a list says of a note that only a person who has read it may open.
const (
	notRecorded  = "not recorded"
	fromSchedule = "a scheduled run"
)

var warnings = map[string]string{
	notRecorded:  "may come from a direct chat",
	fromSchedule: "from a scheduled run: may repeat a direct chat",
}

// unsure reports one of those two.
func unsure(from string) bool { return warnings[from] != "" }

// lineSum is the sum of a line: of the note's text, and of from when that is unsure.
func lineSum(content, from string) string {
	if !unsure(from) {
		return textSum(content)
	}
	s := sha256.Sum256([]byte(openText(content) + "\x00" + from))
	return hex.EncodeToString(s[:8])
}

func openTrail(boundary, id string) string { return openPrefix + boundary + ":" + id }

// partTrail is openTrail for one fact of a note.
func partTrail(boundary, id, fact string) string { return openTrail(boundary, id) + "#fact:" + fact }

// partEntry is the note with one of its facts alone.
func partEntry(e MemoryEntry, p openPart) MemoryEntry {
	e.Content = p.text
	return e
}

// whyNot is why no list may hold a note, empty when one may.
type whyNot string

const (
	notHowto    whyNot = "it is a how-to, and those are never shared"
	notPrivate  whyNot = "it is private: a person's page, a direct chat's, or it has a secret"
	notUnknown  whyNot = "where some of it is from was never recorded, so it may be from a direct chat"
	notSchedule whyNot = "a scheduled run wrote some of it down, and may have read it in a direct chat"
	notOutdated whyNot = "another note says that some of it is so no more"
)

// personal reports a note of a person or of the operator, by where it is or by
// its category, for a note may have no path.
func personal(e MemoryEntry, at string) bool {
	private := func(dir string) bool {
		dir = strings.ToLower(dir) + "/"
		return strings.HasPrefix(dir, "facts/people/") || strings.HasPrefix(dir, "facts/operator/")
	}
	return e.Person != "" || private(topicFor(e.Category, time.Time{})) || private(e.ID) || private(e.path) || private(at)
}

// closedToAll says why nobody but the operator may be told these facts of a note,
// all of it for none: it is of a person or a rule, was said in a direct chat, has
// a secret or something outdated, or is not known to be none of these. from is
// where it is from. With read, for a person who has read it, it is no reason that
// from is unsure; every other reason stands. withGroups says which chats are
// groups beside those of which the record says it.
func (m *Manager) closedToAll(ctx context.Context, e MemoryEntry, only []string, read bool) (why whyNot, from string, err error) {
	at, _, err := m.stands(ctx, e.ID)
	if err != nil {
		return "", "", err
	}
	at, _, _ = strings.Cut(at, "#")
	facts, text := factsIn(e.Content), e.Content
	if len(only) > 0 {
		facts = only
		text = strings.Join(slices.DeleteFunc(textsOf(e.Content), func(t string) bool { return !slices.Contains(only, factHash(t)) }), "\n")
	}
	if isHowto(e) || strings.HasPrefix(at, skillsTier+"/") {
		return notHowto, "", nil // a later telling takes the place of an earlier one, and its record too
	}
	if personal(e, at) || isRule(e) || isRulesPath(at) || isNote(e.ID) || IsLoopLog(e) || len(safety.Secrets(text)) > 0 || len(safety.Suspected(text)) > 0 {
		return notPrivate, "", nil
	}
	known, err := m.sourcesOf([]string{docKey(m.namespace, at)})
	if err != nil {
		return "", "", err
	}
	of, names := known[docKey(m.namespace, at)], []string{}
	unknown, scheduled := false, false
	groups, _ := ctx.Value(groupsKey{}).(knownGroups)
	for _, all := range of {
		for i := range all {
			all[i].Group = all[i].Group || groups.why(all[i]) != ""
		}
	}
	for f, all := range of {
		if len(only) > 0 && !slices.Contains(only, f) {
			continue
		}
		if slices.ContainsFunc(all, func(s Source) bool { return s.origin() == originDirect }) {
			return notPrivate, "", nil
		}
	}
	for _, f := range facts {
		unknown = unknown || len(of[f]) == 0
		for _, s := range of[f] {
			switch s.origin() {
			case originUnknown:
				unknown = true
			case originScheduled:
				scheduled = true
			}
			if s.Channel == "" {
				s.Channel = "several"
			}
			if !slices.Contains(names, s.Channel) {
				names = append(names, s.Channel)
			}
		}
	}
	slices.Sort(names)
	from = strings.Join(names, ", ")
	switch {
	case unknown && !read:
		return notUnknown, notRecorded, nil
	case unknown:
		from = notRecorded
	case scheduled && !read:
		return notSchedule, fromSchedule, nil
	case scheduled:
		from = fromSchedule
	}
	if old, err := m.outdated(ctx, e.ID, facts); err != nil {
		return "", "", err
	} else if old {
		return notOutdated, from, nil
	}
	return "", from, nil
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
	return s.ProposeOf(ctx, boundary, judge, ProposeOptions{MaxCalls: maxCalls, Dry: dry})
}

// ProposeOptions are what a proposal is of. WithUnknown lists the notes of which
// it is not known where some is from, and no others, for a person to read. Only,
// unless it is empty, are the ids to look at.
type ProposeOptions struct {
	MaxCalls         int
	Dry, WithUnknown bool
	Only             []string
	// Groups are conversations, as a source has them, that whoever makes the list
	// knows to be groups.
	Groups []string
}

// ProposeOf is Propose with every option.
func (s *Scopes) ProposeOf(ctx context.Context, boundary string, judge ShareJudge, o ProposeOptions) (Proposal, error) {
	maxCalls, dry := o.MaxCalls, o.Dry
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
	said := map[string]store.MemoryCopy{} // by trail, what is open
	for _, c := range copies {
		if c.State == store.CopyThere {
			said[c.Trail] = c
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
	groups, err := g.groupsKnown(o.Groups)
	if err != nil {
		return Proposal{}, err
	}
	out := Proposal{Read: JudgeByWords, OnlyUnknown: o.WithUnknown}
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
	take := func(l OpenLine) {
		if k, ok := judged[l.Sum]; ok {
			out.Known++
			put(l, k)
			return
		}
		lines = append(lines, l)
	}
	// parts lists the facts of a note that are for the list, when not all are.
	parts := func(e MemoryEntry) error {
		all := partsOf(e.Content)
		if o.WithUnknown || len(all) < 2 || len(safety.Secrets(e.Content)) > 0 || len(safety.Suspected(e.Content)) > 0 {
			return nil
		}
		some := false
		for _, p := range all {
			was, open := said[partTrail(boundary, e.ID, p.hash)]
			groups := groups.and(was.Basis)
			why, from, err := g.closedToAll(withGroups(ctx, groups), e, []string{p.hash}, false)
			if err != nil {
				return err
			}
			if why != "" {
				continue
			}
			some = true
			if open { // its words are its name
				out.Open++
				continue
			}
			l := lineOf(partEntry(e, p), from)
			l.Fact = p.hash
			if l.Group, _, err = g.groupsOf(ctx, e.ID, []string{p.hash}, groups); err != nil {
				return err
			}
			take(l)
		}
		if some {
			out.Parted++
		}
		return nil
	}
	for _, listed := range all { // which may be a path and a summary
		e, err := g.toOpen(ctx, listed.ID)
		if err != nil {
			return Proposal{}, err
		}
		if e == nil || len(o.Only) > 0 && !slices.Contains(o.Only, e.ID) {
			continue
		}
		was, open := said[openTrail(boundary, e.ID)]
		groups := groups.and(was.Basis)
		why, from, err := g.closedToAll(withGroups(ctx, groups), *e, nil, o.WithUnknown || open && byReading(was.Basis))
		if err == nil && why != "" && why != notHowto {
			err = parts(*e)
		}
		switch {
		case err != nil:
			return Proposal{}, err
		case why == notPrivate, why == notHowto:
			out.Private++
			continue
		case why == notUnknown:
			out.Unknown++
			continue
		case why == notSchedule:
			out.Scheduled++
			continue
		case why == notOutdated:
			out.Outdated++
			continue
		case open && was.Said == factHash(openText(e.Content)):
			out.Open++
			continue
		case o.WithUnknown && !unsure(from):
			out.Recorded++
			continue
		case from == notRecorded:
			out.Unknown++
		case from == fromSchedule:
			out.Scheduled++
		}
		if unsure(from) && !o.WithUnknown { // one opened by reading, that says more now
			continue
		}
		l := lineOf(*e, from)
		l.Older = open
		if l.Group, _, err = g.groupsOf(ctx, e.ID, factsIn(e.Content), groups); err != nil {
			return Proposal{}, err
		}
		take(l)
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
	return s.OpenWith(ctx, boundary, list, by, lines, OpenOptions{})
}

// OpenOptions are how a list is opened. UnknownRead is OpenUnknownRead's, and
// Groups are ProposeOptions': a list made with them is opened with them.
type OpenOptions struct {
	UnknownRead bool
	Groups      []string
}

// OpenUnknownRead opens a list of notes of which it is not known where they are
// from (ProposeOptions.WithUnknown), and no other: by is a person who has read
// each and knows that it is for all. The record of each such copy says so
// (store.CopyByReading). No source is written for the original, which would make
// it known for ever.
func (s *Scopes) OpenUnknownRead(ctx context.Context, boundary, list, by string, lines []OpenLine) (Opened, error) {
	return s.OpenWith(ctx, boundary, list, by, lines, OpenOptions{UnknownRead: true})
}

// OpenWith is Open with every option.
func (s *Scopes) OpenWith(ctx context.Context, boundary, list, by string, lines []OpenLine, o OpenOptions) (Opened, error) {
	unknownRead := o.UnknownRead
	if strings.TrimSpace(by) == "" || strings.TrimSpace(list) == "" {
		return Opened{}, errors.New("memory: an opening needs its list's name and who read it")
	}
	if s.shared[boundary] == "" {
		return Opened{}, fmt.Errorf("%w: %s", ErrNoShared, boundary)
	}
	of := 0
	for _, l := range lines {
		if unsure(l.From) {
			of++
		}
	}
	if of > 0 && of < len(lines) {
		return Opened{}, errors.New("memory: the list has notes of which it is not known where they are from beside others. Make a list for each kind")
	}
	if unknownRead && of == 0 {
		return Opened{}, errors.New("memory: none of these notes says that it is not known where it is from. Open the list without --unknown-read, or make one with 'open propose --with-unknown'")
	}
	s.factory.opening.Lock()
	defer s.factory.opening.Unlock()
	g := s.Global()
	groups, err := g.groupsKnown(o.Groups)
	if err != nil {
		return Opened{}, err
	}
	asKnown := withGroups(ctx, groups)
	open, err := s.opened(boundary)
	if err != nil {
		return Opened{}, err
	}
	out := Opened{List: ListID(list, lines)}
	not := func(l OpenLine, why string) { out.Not = append(out.Not, l.ID+": "+why) }
	const changed = "it changed since the list was made"
	for _, l := range lines {
		e, err := g.toOpen(ctx, l.ID)
		if err != nil || e == nil {
			not(l, "it is not there")
			continue
		}
		facts, only := factsIn(e.Content), []string(nil)
		if l.Fact != "" {
			parts := partsOf(e.Content)
			i := slices.IndexFunc(parts, func(p openPart) bool { return p.hash == l.Fact })
			if i < 0 {
				not(l, changed)
				continue
			}
			if slices.ContainsFunc(open, func(c store.MemoryCopy) bool { return c.Trail == openTrail(boundary, l.ID) }) {
				not(l, "the whole note is open already")
				continue
			}
			if len(safety.Secrets(e.Content)) > 0 || len(safety.Suspected(e.Content)) > 0 {
				not(l, string(notPrivate))
				continue
			}
			facts, only = []string{l.Fact}, []string{l.Fact}
			whole := partEntry(*e, parts[i])
			e = &whole
		}
		why, from, err := g.closedToAll(asKnown, *e, only, unknownRead)
		switch {
		case err != nil:
			return out, err
		case why == notUnknown, why == notSchedule:
			not(l, string(why)+". Only a person who has read it can open it: from a list made with 'open propose --with-unknown', by 'open --unknown-read'")
			continue
		case why == notPrivate && l.Group != "":
			not(l, string(why)+". Its list says of a chat that it is a group, by: "+l.Group+". Open it with the same --groups")
			continue
		case why != "":
			not(l, string(why))
			continue
		case l.From != from && (unsure(from) || unsure(l.From)):
			not(l, fmt.Sprintf("the list says that it is from %q, and the record says otherwise. Make the list anew", l.From))
			continue
		case l.Sum != lineSum(e.Content, from):
			not(l, changed)
			continue
		case l.Text != onOneLine(e.Content):
			not(l, "its text in the list is not the text of the note. Only whole lines can be taken out of a list: a note is opened as it is or not at all")
			continue
		}
		_, chats, err := g.groupsOf(ctx, l.ID, facts, groups)
		if err != nil {
			return out, err
		}
		trail := openTrail(boundary, l.ID)
		older := []string{trail}
		if l.Fact != "" {
			trail = partTrail(boundary, l.ID, l.Fact)
			older = []string{trail}
		} else {
			for _, c := range open {
				if strings.HasPrefix(c.Trail, partTrail(boundary, l.ID, "")) { // the whole note says it too
					older = append(older, c.Trail)
				}
			}
		}
		if _, err := s.closeTrails(ctx, older); err != nil { // an older copy
			return out, err
		}
		at := e.OccurredAt
		if at.IsZero() {
			at = e.CreatedAt
		}
		basis := basisFor(unsure(from), chats)
		text := openText(e.Content)
		of := strings.Join(factsUnder(text), " ")
		if l.Fact != "" {
			of = l.Fact // without its header, which is not told
		}
		if _, err := s.Put(ctx, MemoryEntry{Role: "system", Content: text, Category: e.Category, OccurredAt: at, Source: Internal(openChannel)},
			For{Shared: boundary}, Trail{ID: trail, Origin: l.ID, List: out.List, By: "person:" + by, Basis: basis, Fact: l.Fact}); err != nil {
			not(l, err.Error())
			continue
		}
		// It may have changed while it was copied, when there was no copy yet to
		// take back.
		copied := store.MemoryCopy{Origin: l.ID, Facts: of, Basis: basis}
		if e, err := g.stillStands(ctx, copied); err != nil || e == nil {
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

// Close takes away what was opened, by the list it came by or by the ids of the
// originals. A list or an id by which nothing is open is an error, which says
// what is shared still.
func (s *Scopes) Close(ctx context.Context, boundary, list string, ids []string) (n int, err error) {
	if (list == "") == (len(ids) == 0) {
		return 0, errors.New("memory: close takes ids or a list, and not both")
	}
	s.factory.opening.Lock()
	defer s.factory.opening.Unlock()
	open, err := s.opened(boundary)
	if err != nil {
		return 0, err
	}
	file, sum := listParts(list)
	var lists, trails, none []string
	for _, c := range open {
		if name, is := listParts(c.List); list != "" && (sum != "" && is == sum || sum == "" && name == file) {
			trails = append(trails, c.Trail)
			if !slices.Contains(lists, c.List) {
				lists = append(lists, c.List)
			}
		}
	}
	if sum == "" && len(lists) > 1 {
		return 0, fmt.Errorf("memory: several lists were opened by that file name; say which: %s", strings.Join(lists, ", "))
	}
	if list != "" && len(trails) == 0 {
		none = append(none, list)
	}
	g := s.Global()
	for _, id := range ids {
		at, found := g.placeOf(ctx, id), false
		for _, c := range open {
			was := g.placeOf(ctx, c.Origin) // a note that was moved has another id now
			if doc, _, _ := strings.Cut(was, "#"); c.Origin == id || was == at || doc == at {
				trails, found = append(trails, c.Trail), true
			}
		}
		if !found {
			none = append(none, id)
		}
	}
	n, err = s.closeTrails(ctx, trails)
	if len(none) > 0 {
		still, serr := s.StillOpen(boundary)
		if len(still) == 0 {
			still = []string{"nothing"}
		}
		err = errors.Join(err, serr, fmt.Errorf("memory: nothing is open by %s. Shared with %s still: %s", strings.Join(none, ", "), boundary, strings.Join(still, ", ")))
	}
	return n, err
}

// CloseEvery takes away all that was opened for a boundary, or with onlyRead
// only what was opened by a person's reading alone (OpenUnknownRead).
func (s *Scopes) CloseEvery(ctx context.Context, boundary string, onlyRead bool) (int, error) {
	if s.shared[boundary] == "" {
		return 0, fmt.Errorf("%w: %s", ErrNoShared, boundary)
	}
	s.factory.opening.Lock()
	defer s.factory.opening.Unlock()
	open, err := s.opened(boundary)
	if err != nil {
		return 0, err
	}
	var trails []string
	for _, c := range open {
		if !onlyRead || byReading(c.Basis) {
			trails = append(trails, c.Trail)
		}
	}
	return s.closeTrails(ctx, trails)
}

// StillOpen are the lists by which something is open for a boundary, each with
// how many notes.
func (s *Scopes) StillOpen(boundary string) ([]string, error) {
	open, err := s.opened(boundary)
	if err != nil {
		return nil, err
	}
	of := map[string]int{}
	for _, c := range open {
		of[c.List]++
	}
	var out []string
	for _, l := range slices.Sorted(maps.Keys(of)) {
		out = append(out, fmt.Sprintf("%s (%d)", l, of[l]))
	}
	return out, nil
}

// opened are the copies that were opened for a boundary and not taken back.
func (s *Scopes) opened(boundary string) ([]store.MemoryCopy, error) {
	all, err := s.store.MemoryCopies("")
	return slices.DeleteFunc(all, func(c store.MemoryCopy) bool {
		return c.State == store.CopyTaken || !strings.HasPrefix(c.Trail, openTrail(boundary, ""))
	}), err
}

func (s *Scopes) closeTrails(ctx context.Context, trails []string) (n int, err error) {
	var errs []error
	for _, t := range trails {
		k, err := s.TakeBack(ctx, t)
		n, errs = n+k, append(errs, err)
	}
	return n, errors.Join(errs...)
}
