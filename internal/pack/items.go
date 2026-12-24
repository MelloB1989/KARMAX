package pack

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/internal/work"
)

// allItems is more than are ever open: what is left out has to be counted.
const allItems = 100_000

// wholeEvents is how many events are read to tell whether an item is fed by
// one chat only. An item with more counts as fed by several.
const wholeEvents = 200

// view is what the record holds for one session.
type view struct {
	open []work.Item // live items the session may be told of, newest first
	item *work.Item  // what the session is on
	// whole: the asker may see all of item, not just what came from their chat.
	whole  bool
	events []work.EventLine
}

// look reads the record for s and settles its company and item.
func (b *Builder) look(ctx context.Context, s *Session) (v view, err error) {
	if !s.Asker.Operator {
		return b.lookFor(ctx, s)
	}
	item, err := b.named(ctx, s.Item)
	if err != nil {
		return v, err
	}
	if s.Boundary == "" && (s.Directory != "" || s.Remote != "") {
		s.Boundary, err = b.rec.SessionBoundary(ctx, s.Directory, s.Remote)
	} else if s.Boundary == "" && item != nil {
		s.Boundary = item.Boundary
	} else if s.Boundary == "" && s.Asker.Conversation != "" {
		s.Boundary, err = b.rec.Boundary(ctx, work.Arrival{Chats: []string{work.ChatKey(s.Asker.Conversation)}})
	}
	if err != nil && !errors.Is(err, work.ErrInvalid) {
		return v, err
	}
	q := work.Query{Limit: allItems}
	if !s.everywhere() {
		if s.Boundary == "" {
			return v, nil // no company: nothing is known to be its own
		}
		q.Boundary = s.Boundary
		if item != nil && item.Boundary != s.Boundary {
			item = nil
		}
	}
	if v.open, err = b.rec.List(ctx, q); err != nil {
		return v, err
	}
	if item == nil {
		if item, err = b.found(ctx, *s, v.open); err != nil {
			return v, err
		}
	}
	if v.item, v.whole = item, true; item == nil {
		return v, nil
	}
	v.events, err = b.rec.Events(ctx, item.ID, "", shownEvents)
	return v, err
}

// lookFor is look for a session that answers somebody else: their own chat's
// items only, whatever company those are in.
func (b *Builder) lookFor(ctx context.Context, s *Session) (v view, err error) {
	chat := s.Asker.Conversation
	s.Boundary = s.Asker.Boundary
	if chat == "" {
		return v, nil
	}
	all, err := b.rec.List(ctx, work.Query{Limit: allItems})
	if err != nil {
		return v, err
	}
	for _, it := range all {
		if it.Audience == chat {
			v.open = append(v.open, it)
		}
	}
	item, err := b.named(ctx, s.Item)
	if err != nil {
		return v, err
	}
	if item == nil {
		if item, err = b.byRef(ctx, *s, v.open); err != nil {
			return v, err
		}
	}
	if item != nil {
		if v.events, err = b.rec.Events(ctx, item.ID, chat, shownEvents); err != nil {
			return v, err
		}
		if len(v.events) == 0 && item.Audience != chat {
			item = nil // another chat's
		}
	}
	if v.item = item; item != nil {
		if v.whole, err = b.onlyFrom(ctx, *item, chat); err != nil {
			return v, err
		}
	}
	return v, nil
}

// onlyFrom reports whether everything on an item came from one chat.
func (b *Builder) onlyFrom(ctx context.Context, it work.Item, chat string) (bool, error) {
	if it.Audience != chat {
		return false, nil
	}
	events, err := b.rec.Events(ctx, it.ID, "", wholeEvents)
	if err != nil || len(events) == wholeEvents {
		return false, err
	}
	return !slices.ContainsFunc(events, func(e work.EventLine) bool { return e.Audience != chat }), nil
}

// named is the item id stands for now, nil when there is none.
func (b *Builder) named(ctx context.Context, id string) (*work.Item, error) {
	for range 20 {
		if id == "" {
			return nil, nil
		}
		it, err := b.rec.Get(ctx, id)
		if errors.Is(err, work.ErrNotFound) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
		if it.JoinedInto == "" {
			return &it, nil
		}
		id = it.JoinedInto
	}
	return nil, nil
}

// byRef is the item a session's refs or branch stand for, nil when none does.
// open are the items looked through when it may be any company's.
func (b *Builder) byRef(ctx context.Context, s Session, open []work.Item) (*work.Item, error) {
	refs := slices.Clone(s.Refs)
	if repo := work.RemoteRepo(s.Remote); repo != "" && s.Branch != "" {
		// Only looked up: a branch that identifies no work was never recorded.
		refs = append(refs, work.Ref{Kind: work.RefBranch, Key: repo + "@" + s.Branch})
	}
	for _, r := range refs {
		if s.Boundary != "" {
			it, how, err := b.rec.Lookup(ctx, s.Boundary, r)
			if err == nil && how != work.Judged {
				return &it, nil
			} else if err != nil && !errors.Is(err, work.ErrNotFound) && !errors.Is(err, work.ErrInvalid) {
				return nil, err
			}
		}
		if s.Boundary != "" && !s.everywhere() {
			continue
		}
		for i, it := range open {
			if slices.ContainsFunc(it.Refs, func(x work.Ref) bool { return x.Kind == r.Kind && x.Key == r.Key && x.How != work.Judged }) {
				return &open[i], nil
			}
		}
	}
	return nil, nil
}

// found works out which open item one of the operator's sessions is on. What a
// chat talked of last is not known to be what is asked now, so it does not say.
func (b *Builder) found(ctx context.Context, s Session, open []work.Item) (*work.Item, error) {
	if it, err := b.byRef(ctx, s, open); it != nil || err != nil {
		return it, err
	}
	if s.ID != "" {
		for i, it := range open {
			if slices.Contains(it.Owner.Sessions, s.ID) {
				return &open[i], nil
			}
		}
	}
	return nil, nil
}

// shownEvents is how many of an item's events a pack lists.
const shownEvents = 6

func (b *Builder) item(s Session, v view) Part {
	if v.item == nil {
		return Part{}
	}
	it := v.item
	title := ""
	if v.whole {
		title = " " + line(it.Title, 200)
	}
	lines := []string{"- " + it.ID + " [" + stateOf(*it) + "]" + title}
	if who := b.owner(s, it.Owner); who != "nobody" {
		lines = append(lines, "Owner: "+who)
	}
	add := func(name, text string, max int) {
		if text != "" {
			lines = append(lines, name+": "+line(text, max))
		}
	}
	if s.everywhere() && !work.IsIsland(it.Boundary) {
		add("Company", it.Boundary, 80)
	}
	if v.whole {
		add("Waiting for", it.WaitingFor, 240)
		add("Next step", it.NextStep, 240)
		add("Outcome", it.Outcome, 240)
	}
	if s.Asker.Operator {
		var refs []string
		for _, r := range it.Refs {
			if r.Kind != work.RefEvent {
				refs = append(refs, r.Kind+" "+r.Key)
			}
		}
		add("About", strings.Join(refs, ", "), 200)
	}
	var events []string
	for _, e := range v.events {
		if e.What == "" {
			continue
		}
		events = append(events, "- "+b.stamp(e.At)+" "+line(e.What, 220))
	}
	heading := "## This session's work\n"
	tail := ""
	left := 0
	if len(events) > 0 {
		label := "Latest events:"
		if left = it.Count - len(events); left > 0 && v.whole {
			label = fmt.Sprintf("Latest %d of %d events:", len(events), it.Count)
		} else {
			left = 0
		}
		tail = label + "\n" + strings.Join(events, "\n") + "\n"
	}
	body := heading + strings.Join(lines, "\n") + "\n"
	if v.whole && it.Summary != "" {
		// The summary takes what the rest leaves.
		const label = "Summary: "
		if room := capItem - size(body) - size(tail) - size(label) - 2; room > 40 {
			body += label + line(it.Summary, room) + "\n"
		}
	}
	return Part{Name: PartItem, Text: body + tail + "\n", Left: left}
}

func stateOf(it work.Item) string {
	s := string(it.Status)
	if it.Severity != "" {
		s += ", " + line(it.Severity, 20)
	}
	return s
}

// owner names who does the work. Somebody else is told only what kind it is.
func (b *Builder) owner(s Session, o work.Owner) string {
	switch {
	case o.Kind == "":
		return "nobody"
	case !s.Asker.Operator:
		return "being worked on"
	case slices.Contains(o.Sessions, s.ID) && s.ID != "":
		return "this session"
	}
	t := string(o.Kind)
	if o.Kind != work.Operator && len(o.Sessions) > 0 {
		t += " " + line(o.Sessions[0], 60)
	}
	if o.Held {
		t += " (held: leave it to them)"
	}
	return t
}

// others lists the other open items: those of the session's repository or
// chat first, then urgent ones, then the most recent.
func (b *Builder) others(s Session, v view) Part {
	repo := work.RemoteRepo(s.Remote)
	near := func(it work.Item) bool {
		if s.Asker.Conversation != "" && it.Audience == s.Asker.Conversation {
			return true
		}
		return repo != "" && slices.ContainsFunc(it.Refs, func(r work.Ref) bool {
			return strings.HasPrefix(r.Key, repo+"#") || strings.HasPrefix(r.Key, repo+"@")
		})
	}
	type ranked struct {
		work.Item
		rank int
	}
	var list []ranked
	for _, it := range v.open {
		if v.item != nil && it.ID == v.item.ID {
			continue
		}
		r := ranked{it, 2}
		if near(it) {
			r.rank = 0
		} else if urgent(it.Severity) {
			r.rank = 1
		}
		list = append(list, r)
	}
	slices.SortFunc(list, func(a, z ranked) int {
		return cmp.Or(cmp.Compare(a.rank, z.rank), cmp.Compare(z.LastEvent.At, a.LastEvent.At), cmp.Compare(z.ID, a.ID))
	})
	where := " (karmax work list)"
	if !s.Asker.Operator {
		where = ""
	}
	return fill(PartOthers, "Other open work", capOthers, len(list), func(i int) string {
		it := list[i].Item
		t := "- " + it.ID + " [" + stateOf(it) + "] "
		if s.everywhere() {
			t += "(" + it.Boundary + ") "
		}
		if s.Asker.Operator {
			t += line(it.Title, 100) + "; "
		}
		t += b.owner(s, it.Owner)
		if s.Asker.Operator && it.WaitingFor != "" {
			t += "; waiting for " + line(it.WaitingFor, 60)
		}
		return t
	}, where)
}

// urgent are the severities that come before recent work.
func urgent(severity string) bool {
	switch strings.ToLower(severity) {
	case "critical", "urgent", "high":
		return true
	}
	return false
}

// maxNotes is how many live notes are read for a pack; past it they are only
// known to be more.
const maxNotes = 500

func (b *Builder) notes(ctx context.Context, s Session, v view) (Part, error) {
	audience := ""
	if !s.Asker.Operator {
		if audience = s.Asker.Conversation; audience == "" {
			return Part{}, nil
		}
	}
	var list []work.Note
	seen := map[string]bool{}
	for _, q := range []work.NoteQuery{{Item: idOf(v.item)}, {Boundary: s.Boundary}} {
		if q.Item == "" && (q.Boundary == "" || !b.has(PartNotes)) {
			continue
		}
		q.Audience, q.Limit = audience, maxNotes
		got, err := b.rec.Notes(ctx, q)
		if err != nil {
			return Part{}, err
		}
		slices.SortStableFunc(got, func(x, y work.Note) int {
			return cmp.Or(cmp.Compare(y.CreatedAt, x.CreatedAt), cmp.Compare(y.ID, x.ID))
		})
		for _, n := range got {
			if !seen[n.ID] && s.may(n.Audience, n.Boundary) {
				seen[n.ID] = true
				list = append(list, n)
			}
		}
	}
	return fill(PartNotes, "True for now", capNotes, len(list), func(i int) string {
		return "- until " + b.stamp(list[i].ExpiresAt) + ": " + line(list[i].Text, 300)
	}, ""), nil
}

func idOf(it *work.Item) string {
	if it == nil {
		return ""
	}
	return it.ID
}
