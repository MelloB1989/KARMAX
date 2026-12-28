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
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Facts: one memory for each value of each question.
//
// What people said is kept in KARMAX's own database, one row a claim, with who
// was told. answers.go works out from it what is so. GitLoom gets one document
// for each value, written again only when what it says changes, so a fact said
// again in ten chats costs it nothing. All that one message changes, the
// documents on their way to GitLoom included, is one transaction.

// FactsMode is whether the rules are used, and how far a fact may travel.
type FactsMode int

const (
	FactsOff FactsMode = iota
	// FactsHere: a fact is used only in the chat it was said in, as before.
	FactsHere
	// FactsTold: a fact is used where every reader was told it, in whichever
	// chat, or where all staff may read what was said.
	FactsTold
	// FactsMark: a note is kept as it is, as without the rules; only what it
	// makes out of date is marked and ended, and a repeat in nearly the same
	// words is not kept again. A fact is used where it was said, as FactsHere.
	FactsMark
)

// Learns reports the modes that keep facts apart from notes: Learn is for them.
func (f FactsMode) Learns() bool { return f == FactsHere || f == FactsTold }

// FactsFromEnv is KARMAX_MEMORY_FACTS: 1, told for the wider audience, or
// mark to keep notes as they are and only mark what they make out of date.
func FactsFromEnv() FactsMode {
	switch switches.Level("KARMAX_MEMORY_FACTS") {
	case "on":
		return FactsHere
	case "told":
		return FactsTold
	case "mark":
		return FactsMark
	}
	return FactsOff
}

// Person is somebody the company knows.
type Person struct {
	ID, Name, Company string
	// Left is when they left, zero while they are here.
	Left time.Time
}

// Directory is who people are.
type Directory interface {
	// Who is the person a login is proven to belong to; false for nobody known.
	Who(channel, account, handle string) (Person, bool)
	// Named is everybody of a name.
	Named(name string) []Person
}

// FactsConfig turns the rules on.
type FactsConfig struct {
	Mode   FactsMode
	People Directory
	Now    func() time.Time
	// Read takes a written note apart into claims, so that what a tool or a
	// loop saves follows the same rules as what is said in a chat. None means
	// that the note holds more than facts, and it is kept as it is. nil keeps
	// every note as it is.
	Read func(ctx context.Context, note MemoryEntry) (Reading, error)
	// Tell gives the operator a notice: once, when the model that compares
	// facts has been away for a while. It must return soon and not use memory.
	Tell func(ctx context.Context, text string)

	off Rules
}

// Claim is one statement as the reader of a message understood it.
type Claim struct {
	// About is who or what it is about, as named, and Handle their login when
	// the message says it.
	About, Handle string
	// What is the question it answers, and Value the answer.
	What, Value string
	// Text is the whole of it in one sentence that stands alone.
	Text  string
	Kind  Kind
	Until time.Time // when it stops being so, zero for never

	// Fades is when it stops being worth knowing, zero for never. Unlike Until
	// it says nothing of whether it is still so then.
	Fades time.Time

	// Asked are two or three ways to ask for it: what a search finds it by.
	Asked []string

	// From are the numbers of the note's sentences it comes from (see
	// Sentences), and Words those sentences as they were written. Words are
	// filled in by the memory from From; a reader need not.
	From  []int
	Words string

	of     string // the question it answers, when that is known
	ifHeld bool   // kept only if it ends or repeats something held
}

// LastDay is when something that is so until a day ends: with that day, where
// loc is, one second before the first instant of the next day there. It is
// zero for what is no day. Where a clock change skips midnight the next day
// starts later than its midnight would ("America/Santiago" on 2026-09-06 at
// 01:00), and where it repeats an hour at midnight, at the first of the two.
func LastDay(day string, loc *time.Location) time.Time {
	t, err := time.Parse(time.DateOnly, strings.TrimSpace(day)) // the date as written, not as loc moves its midnight
	if err != nil {
		return time.Time{}
	}
	if loc == nil {
		loc = time.UTC
	}
	y, m, d := t.Date()
	next := time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	want := time.Date(y, m, d+1, 12, 0, 0, 0, time.UTC).Format(time.DateOnly)
	dayOf := func(x time.Time) string { return x.In(loc).Format(time.DateOnly) }
	// Clock changes move by minutes, at most a few hours: search by the minute.
	for range 4 * 60 {
		if dayOf(next) >= want {
			break
		}
		next = next.Add(time.Minute)
	}
	for range 4 * 60 {
		if dayOf(next.Add(-time.Minute)) < want {
			break
		}
		next = next.Add(-time.Minute)
	}
	return next.Add(-time.Second)
}

// Reading is what a written note comes to: the claims in it, and what becomes
// of the note itself. With none of them it is kept as it is.
type Reading struct {
	Claims []Claim
	Drop   string    // why it is not worth keeping, but for a claim that ends one that is held
	Note   time.Time // it tells more than the claims, and is kept until then
	// Dropped are the sentences of the note that no claim holds, by number,
	// each with why it is not kept.
	Dropped []Dropped
}

// Dropped is a sentence a reader left out, and why.
type Dropped struct {
	N   int    `json:"n"`
	Why string `json:"why"`
}

// Room is who reads a chat, by login.
type Room struct {
	Members []string `json:"members,omitempty"`
	// OpenTo is the company whose staff may all read it.
	OpenTo string `json:"open_to,omitempty"`
}

// Said is a message, and what it claims. A message read again takes the place
// of what it claimed before.
type Said struct {
	Source Source
	Name   string // the sender's
	Place  string // the chat's
	// Room is who is in the chat now, nil when nobody can say.
	Room *Room
	// To is who this very message went to, for a mail or a call.
	To     *Room
	Claims []Claim

	deleted bool
	// narrowed: Source.Audience is all who may be told, whoever is in its chat.
	narrowed bool
	forget   string // a question to drop
}

// ErrFactsOff is a call of Learn or Unsay without the switch.
var ErrFactsOff = errors.New("memory: KARMAX_MEMORY_FACTS is not set")

const (
	nameQuestion = "question"
	nameNickname = "nickname"
	nameDeleted  = "deleted" // a message that is gone, by its id
	nameEnded    = "ended"   // a plain memory that is no longer so: its document, its text and since when
	endsOther    = 0.7       // and that the news of one question makes the answer to another out of date
	sameQuestion = 0.5       // how sure the decider must be that two facts answer one question
	askedAbout   = 12        // questions of one subject it is shown
	askedNear    = 6         // and others near by
)

type facts struct {
	FactsConfig
	db  *store.Store
	log *zap.Logger

	learning sync.Mutex // one message at a time
	mu       sync.Mutex // guards spaces and what is in them
	spaces   map[string]*space
	away     away
}

// space is a namespace's facts, read from the database at every change.
type space struct {
	version   string
	questions map[string]*question
	names     []store.NameRow
	docs      map[string]store.ValueRow // by path
	swept     time.Time
}

type question struct {
	id     string
	said   []telling
	values []*heldValue
	names  []string // what its subject is called
	words  map[string]bool
}

func (f *facts) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *facts) on() bool { return f != nil && f.Mode != FactsOff }

func (f *facts) who(channel, account, handle string) (Person, bool) {
	if handle == "" {
		return Person{}, false
	}
	if f.People == nil {
		return Person{ID: strings.ToLower(channel + ":" + handle)}, true
	}
	p, ok := f.People.Who(channel, account, handle)
	if !ok || p.ID == "" { // it stands for itself
		return Person{ID: "login:" + strings.ToLower(channel+":"+handle)}, false
	}
	return p, true
}

// space is a namespace's facts as they are now. f.mu is held.
func (f *facts) space(ns string) (*space, error) {
	v, err := f.db.FactsVersion(ns)
	if err != nil {
		return nil, err
	}
	if sp := f.spaces[ns]; sp != nil && sp.version == v {
		return sp, nil
	}
	sp := &space{version: v, questions: map[string]*question{}, docs: map[string]store.ValueRow{}}
	rows, err := f.db.Tellings(ns)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		var t telling
		if err := json.Unmarshal([]byte(r.Telling), &t); err != nil {
			f.log.Warn("memory: a claim in the database cannot be read", zap.String("id", r.ID), zap.Error(err))
			continue
		}
		t.ID, t.Question, t.Message = r.ID, r.Question, r.Message
		q := sp.question(r.Question)
		q.said = append(q.said, t)
	}
	if sp.names, err = f.db.FactNames(ns); err != nil {
		return nil, err
	}
	for _, q := range sp.questions {
		f.fill(sp, q)
	}
	docs, err := f.db.FactValues(ns)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		sp.docs[d.Path] = d
	}
	f.spaces[ns] = sp
	return sp, nil
}

func (sp *space) question(id string) *question {
	q := sp.questions[id]
	if q == nil {
		q = &question{id: id}
		sp.questions[id] = q
	}
	return q
}

func (sp *space) ids() []string {
	out := make([]string, 0, len(sp.questions))
	for id := range sp.questions {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// Learn takes in what messages claim.
func (m *Manager) Learn(ctx context.Context, said ...Said) error {
	f := m.rules()
	if !f.on() || f.Mode == FactsMark { // mark keeps what is said as it is
		return ErrFactsOff
	}
	f.learning.Lock()
	defer f.learning.Unlock()
	for _, s := range said {
		if _, err := m.learn(ctx, f, s); err != nil {
			return err
		}
	}
	return nil
}

// Unsay takes back what a message claimed: it was deleted. A reader that comes
// to the message only afterwards learns nothing from it.
func (m *Manager) Unsay(ctx context.Context, s Source) error {
	if s.MessageID == "" {
		return errors.New("memory: which message was deleted is not said")
	}
	return m.Learn(ctx, Said{Source: s, deleted: true})
}

func (m *Manager) rules() *facts {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.facts
}

// learned is what one message came to: the questions it answers, and how many
// documents had to be written for it.
type learned struct {
	questions []string
	wrote     int
	held      int // claims that a plain memory already makes
}

// learn takes in one message. What it is set against is judged without the lock
// on writes, so it is judged again when something like it was written meanwhile.
// f.learning is held.
func (m *Manager) learn(ctx context.Context, f *facts, s Said) (out learned, err error) {
	for try := 1; ; try++ {
		out, err := m.learnOnce(ctx, f, s, try < judgeMost)
		if !errors.Is(err, errStale) {
			return out, err
		}
	}
}

// errStale: what a judgement was made of has changed.
var errStale = errors.New("memory: something like it was written meanwhile")

func (m *Manager) learnOnce(ctx context.Context, f *facts, s Said, again bool) (out learned, err error) {
	from := m.writes()
	defer func() {
		if err != nil {
			f.forgetSpace(m.namespace) // half of it may be in there
		}
	}()
	now := f.now()
	if s.Source.At.IsZero() || s.Source.At.After(now) {
		s.Source.At = now // a clock that runs ahead makes nobody right for longer
	}
	message := shortHash("message", s.Source.Channel, s.Source.Account, s.Source.Chat, s.Source.MessageID)
	if s.Source.MessageID == "" {
		b, _ := json.Marshal(s.Claims)
		message = shortHash("message", s.Source.Conversation, s.Source.At.String(), string(b))
	}
	if s.Room != nil {
		if err := f.saw(s.Source, *s.Room, now); err != nil {
			return out, err
		}
	}
	src := s.Source
	if !s.narrowed {
		if src, err = f.told(s.Source, s.To); err != nil {
			return out, err
		}
	}
	by, known := f.who(src.Channel, src.Account, src.Person)
	if src.Operator && !known {
		by, known = Person{ID: "operator"}, true
		s.Name = cmp.Or(s.Name, "the operator")
	}

	f.mu.Lock()
	sp, err := f.space(m.namespace)
	f.mu.Unlock()
	if err != nil {
		return out, err
	}
	c := store.FactsChange{Namespace: m.namespace, Version: uuid.New().String(), At: now.UnixMilli()}
	name := func(rows ...store.NameRow) {
		f.mu.Lock()
		defer f.mu.Unlock()
		c.Names, sp.names = append(c.Names, rows...), append(sp.names, rows...)
	}
	if slices.ContainsFunc(sp.names, func(n store.NameRow) bool { return n.Kind == nameDeleted && n.Name == message }) {
		return out, nil
	}
	// Another process may take the message's deletion while this one judges:
	// what is stored for it is stored only if none did.
	if !s.deleted {
		c.Unless = shortHash(m.namespace, nameDeleted, message)
	} else {
		n := store.NameRow{ID: shortHash(m.namespace, nameDeleted, message), Namespace: m.namespace, Kind: nameDeleted, Name: message, At: now.UnixMilli()}
		name(n)
	}
	// What it had ended in the plain memories holds again, unless it still says so.
	var undone []store.NameRow
	f.mu.Lock()
	sp.names = slices.DeleteFunc(slices.Clone(sp.names), func(n store.NameRow) bool {
		mine := n.Kind == nameEnded && n.Boundary == message
		if mine {
			undone = append(undone, n)
		}
		return mine
	})
	f.mu.Unlock()
	before := map[string]telling{}
	touched := map[string]bool{}
	moved := map[string]telling{}
	if q := sp.questions[s.forget]; q != nil {
		touched[q.id] = true
		for _, t := range q.said {
			before[t.ID] = t
		}
	}
	for _, q := range sp.questions {
		for _, t := range q.said {
			if t.Message == message {
				before[t.ID] = t
				touched[q.id] = true
			}
		}
	}
	var fresh []telling
	for i, cl := range s.Claims {
		cl.About, cl.What, cl.Value, cl.Text = strings.TrimSpace(cl.About), strings.TrimSpace(cl.What), strings.TrimSpace(cl.Value), strings.TrimSpace(cl.Text)
		e := MemoryEntry{Content: cl.Text, Tags: []string{cl.Value, cl.About}}
		if err := m.checkText(&e); err != nil {
			f.log.Info("memory: a claim is not kept", zap.Error(err))
			continue
		}
		cl.Text, cl.Value, cl.About = e.Content, e.Tags[0], e.Tags[1]
		if cl.Text == "" || cl.What == "" || cl.Value == "" && cl.Kind != KindEnded || cl.Kind == KindJoke && f.off&RuleUnsettled == 0 {
			continue
		}
		if cl.Kind == KindNickname && f.off&RuleNicknames == 0 {
			if known && normal(cl.About) != normal(cl.Value) && normal(cl.Value) != "" {
				n := store.NameRow{ID: shortHash(m.namespace, nameNickname, normal(cl.Value), src.Boundary), Namespace: m.namespace, Kind: nameNickname,
					Name: normal(cl.Value), Means: cl.About, Boundary: src.Boundary, At: now.UnixMilli()}
				if !slices.ContainsFunc(sp.names, func(x store.NameRow) bool { return x.ID == n.ID }) {
					name(n)
					for id, t := range f.renamed(sp, src, n) {
						moved[id] = t
						touched[t.Question] = true
					}
					for id, q := range sp.questions {
						if len(q.said) == 0 {
							touched[id] = true
						}
					}
				}
			}
			continue
		}
		if f.off&RuleExpiry != 0 {
			cl.Until = time.Time{}
		}
		// Over before it was heard: nothing to keep, but what is held of it ends.
		over, at := !cl.Until.IsZero() && !cl.Until.After(now), src.At
		if over {
			at, cl.Kind, cl.Until = cl.Until, KindEnded, time.Time{}
		}
		t := telling{ID: shortHash(message, fmt.Sprint(i), string(cl.Kind), cl.What, cl.Value), Message: message, Kind: cl.Kind, About: cl.About, Handle: cl.Handle, What: cl.What, Value: cl.Value,
			Text: cl.Text, Words: cl.Words, Asked: cl.Asked, By: by.ID, ByName: cmp.Or(s.Name, by.Name), Place: s.Place, At: at, Heard: now, Until: cl.Until, Fades: cl.Fades, Source: src}
		t.Subject = f.subject(sp, src, cl)
		t.Outsider = !known && t.Subject != by.ID // what they say of themselves is theirs to say
		var ends []telling                        // what it makes out of date elsewhere
		if was, ok := before[t.ID]; ok {
			t.Heard, t.Source.Told, t.Source.OpenTo, t.Subject = was.Heard, was.Source.Told, was.Source.OpenTo, was.Subject
			t.Question, t.Open, t.Against = was.Question, was.Open, was.Against
			t.At = saidAt(at, t.Heard, f.loc())
			for _, x := range before {
				if x.Ends == t.ID {
					ends = append(ends, x)
				}
			}
			name(undone...)
			undone = nil
		} else {
			var names []store.NameRow
			if t.Question = cl.of; cl.of == "" {
				if t.Question, names, t.Against, err = m.questionOf(ctx, f, sp, t); err != nil {
					return out, err
				}
				t.Open = openQuestion * b2i(len(t.Against) > 0)
			}
			t.At = saidAt(at, t.Heard, f.loc())
			q := sp.questions[t.Question]
			news := q == nil || !slices.ContainsFunc(q.values, func(v *heldValue) bool { return !v.slip && sameValue(v.value, t.Value) })
			if news && !over && q != nil && len(q.said) > 0 && cl.of == "" && len(names) == 0 && !t.Outsider && t.states() && f.off&RuleOneQuestion == 0 {
				// What it is asked by was compared when it was first told, with
				// what was held then. Its news may answer another question too:
				// both keep what was said of them, and the old answer ends.
				of, d, _, err := m.compare(ctx, f, sp, t, false)
				if err != nil {
					return out, err
				}
				if of != "" && d.Verdict == VerdictUpdates && d.P >= endsOther {
					ends = append(ends, t.ending(sp.questions[of]))
				}
			}
			if news {
				held, ended, near, err := m.againstPlain(ctx, f, t, false)
				if err != nil {
					return out, err
				}
				for _, h := range near[:min(len(near), aheadOf)] {
					t.Open |= openPlain
					t.Against = append(t.Against, docKey(m.namespace, h.path))
				}
				if held && (q == nil || len(q.said) == 0) {
					out.held++
					continue
				}
				if cl.ifHeld && len(ended)+len(near) == 0 && (q == nil || len(q.said) == 0) {
					continue // it is news of nothing that is remembered
				}
				name(ended...)
				if over {
					continue
				}
			}
			name(names...)
		}
		out.questions = append(out.questions, t.Question)
		for _, t := range append([]telling{t}, ends...) {
			fresh = append(fresh, t)
			f.mu.Lock()
			q := sp.question(t.Question) // so that the next claim finds it
			q.said = append(slices.DeleteFunc(slices.Clone(q.said), func(x telling) bool { return x.ID == t.ID }), t)
			f.fill(sp, q)
			if !t.Outsider { // an outsider's claim of the subject may now be acted on
				for _, id := range sp.ids() {
					if o := sp.questions[id]; o != q && len(o.said) > 0 && o.said[0].Subject == t.Subject && slices.ContainsFunc(o.values, func(v *heldValue) bool { return v.claim }) {
						f.fill(sp, o)
						touched[id] = true
					}
				}
			}
			f.mu.Unlock()
			touched[t.Question] = true
		}
	}
	for _, n := range undone {
		if !slices.ContainsFunc(c.Names, func(x store.NameRow) bool { return x.ID == n.ID }) {
			c.DropNames = append(c.DropNames, n.ID)
		}
	}
	stays := map[string]bool{}
	for _, t := range fresh {
		stays[t.ID] = true
		delete(moved, t.ID)
	}
	for _, t := range moved {
		if before[t.ID].ID == "" {
			fresh = append(fresh, t)
		}
	}
	slices.SortFunc(fresh, func(a, b telling) int { return strings.Compare(a.ID, b.ID) })
	for _, t := range fresh {
		c.Tellings = append(c.Tellings, t.row(m.namespace))
	}
	for id := range before {
		if !stays[id] {
			c.DropTellings = append(c.DropTellings, id)
		}
	}
	slices.Sort(c.DropTellings)
	if len(c.Tellings)+len(c.DropTellings)+len(c.Names)+len(c.DropNames) == 0 && now.Sub(sp.swept) < 24*time.Hour {
		return out, nil
	}
	if s.deleted {
		f.mu.Lock()
		was := sp.version // and a deletion takes back all that was stored before it
		f.mu.Unlock()
		c.Was = &was
	}
	var judged []string
	for _, t := range fresh {
		judged = append(judged, t.Text)
	}
	var stale bool
	if out.wrote, stale, err = m.commit(f, sp, now, &c, touched, from, again, judged...); stale {
		err = errStale
	}
	switch {
	case errors.Is(err, store.ErrFactsGone):
		f.forgetSpace(m.namespace)
		return learned{}, nil
	case errors.Is(err, store.ErrFactsRace):
		err = errStale
	}
	return out, err
}

func (t telling) row(ns string) store.TellingRow {
	b, _ := json.Marshal(t) // plain fields only
	return store.TellingRow{ID: t.ID, Namespace: ns, Question: t.Question, Message: t.Message, SaidAt: t.At.UnixMilli(), Telling: string(b)}
}

// commit works out the documents of the questions that changed and stores the
// whole change. wrote is how many documents that takes. With again it stores
// nothing, and is stale, when something like the texts was written since from.
func (m *Manager) commit(f *facts, sp *space, now time.Time, c *store.FactsChange, touched map[string]bool, from int, again bool, texts ...string) (wrote int, stale bool, err error) {
	m.deciding.Lock()
	defer m.deciding.Unlock()
	if again && slices.ContainsFunc(texts, func(t string) bool { return m.wroteLike(t, from) }) {
		return 0, true, nil
	}
	wrote, err = m.store(f, sp, now, c, touched)
	return wrote, false, err
}

func (m *Manager) store(f *facts, sp *space, now time.Time, c *store.FactsChange, touched map[string]bool) (wrote int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if now.Sub(sp.swept) >= 24*time.Hour { // what is over leaves with the next change of any day
		sp.swept = now
		for id := range sp.questions {
			touched[id] = true
		}
	}
	gone := map[string]bool{}
	for _, id := range c.DropTellings {
		gone[id] = true
	}
	for _, id := range sorted(touched) {
		q := sp.question(id)
		q.said = slices.DeleteFunc(slices.Clone(q.said), func(t telling) bool { return gone[t.ID] })
		f.fill(sp, q)
		for _, v := range q.values {
			if (v.idea || v.claim) && v.over(now) || q.faded(now) {
				for _, t := range v.said {
					gone[t.ID] = true
					c.DropTellings = append(c.DropTellings, t.ID)
				}
			}
		}
		q.said = slices.DeleteFunc(q.said, func(t telling) bool { return gone[t.ID] })
		f.fill(sp, q)
	}
	if err := m.documents(f, sp, sorted(touched), now, c); err != nil {
		return 0, err
	}
	if err := f.db.SaveFacts(*c); err != nil {
		return 0, err
	}
	sp.version = c.Version
	for _, id := range c.DropValues {
		for p, d := range sp.docs {
			if d.ID == id {
				delete(sp.docs, p)
			}
		}
	}
	for _, v := range c.Values {
		sp.docs[v.Path] = v
	}
	for id := range touched {
		if q := sp.questions[id]; q != nil && len(q.said) == 0 {
			delete(sp.questions, id)
		}
	}
	if len(c.Outbox) > 0 {
		m.outboxOf().queuedNow()
	}
	return len(c.Values), nil
}

func sorted(in map[string]bool) []string {
	out := make([]string, 0, len(in))
	for k := range in {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// subject is who or what a claim is about: a person by who they are, and
// anything else by its name.
func (f *facts) subject(sp *space, src Source, c Claim) string {
	if c.Handle != "" {
		p, _ := f.who(src.Channel, src.Account, c.Handle)
		return p.ID
	}
	name := sp.meant(c.About, f.off)
	if f.People != nil && f.off&RuleIdentity == 0 {
		switch of := f.People.Named(name); len(of) {
		case 0:
		case 1:
			return of[0].ID
		default:
			return "one of:" + normal(name) // nobody can say which, so none of them
		}
	}
	return "name:" + normal(name)
}

// meant is the name behind a nickname, else the name itself.
func (sp *space) meant(name string, off Rules) string {
	if n, ok := sp.nickname(name); ok && off&RuleNicknames == 0 {
		return n
	}
	return name
}

// renamed gives what was said under a nickname, before anybody told what it
// stands for, the subject it was about. It returns what moved, with where to.
func (f *facts) renamed(sp *space, src Source, n store.NameRow) map[string]telling {
	f.mu.Lock()
	defer f.mu.Unlock()
	to := f.subject(sp, src, Claim{About: n.Means})
	out := map[string]telling{}
	for _, id := range sp.ids() {
		q := sp.questions[id]
		if len(q.said) == 0 || !strings.HasPrefix(q.said[0].Subject, "name:") || q.said[0].Subject == to || f.subject(sp, src, Claim{About: q.said[0].About}) != to {
			continue
		}
		into := sp.question(to + "|" + what(q.said[0].What))
		if into == q {
			continue
		}
		for _, t := range q.said {
			t.Subject, t.Question = to, into.id
			into.said, out[t.ID] = append(into.said, t), t
		}
		q.said = nil
		f.fill(sp, q)
		f.fill(sp, into)
	}
	return out
}

// explained is what was said, with whom a nickname in it stands for: whoever
// compares two facts can't know that.
func (sp *space) explained(t telling, off Rules) string {
	text := oneLine(t.Text)
	if n := sp.meant(t.About, off); normal(n) != normal(t.About) {
		text += " (" + t.About + " is " + n + ")"
	}
	return text
}

// withNames adds to a text the names behind the nicknames in it. One that
// stands for two things says nothing.
func (sp *space) withNames(text string) string {
	low, means := " "+normal(text)+" ", map[string]string{}
	for _, n := range sp.names {
		if n.Kind != nameNickname || !strings.Contains(low, " "+n.Name+" ") {
			continue
		}
		if was, ok := means[n.Name]; ok && normal(was) != normal(n.Means) {
			means[n.Name] = ""
			continue
		}
		means[n.Name] = n.Means
	}
	for _, n := range slices.Sorted(maps.Keys(means)) {
		if means[n] != "" {
			text += " " + means[n]
		}
	}
	return text
}

func (sp *space) nickname(name string) (string, bool) {
	have := normal(name)
	for _, n := range sp.names {
		// "the boat thing" is "boat thing"; "the app" is not "the spice app".
		if n.Kind == nameNickname && 2*min(len(n.Name), len(have)) >= max(len(n.Name), len(have)) && sameValue(n.Name, have) {
			return n.Means, true
		}
	}
	return "", false
}

// what is a question's own words, in any order.
func what(s string) string {
	w := wordsIn(s)
	slices.Sort(w)
	return strings.Join(slices.Compact(w), " ")
}

// questionName leads from one name of a question to another.
func (f *facts) questionName(m *Manager, id, means string) store.NameRow {
	return store.NameRow{ID: shortHash(m.namespace, nameQuestion, id), Namespace: m.namespace, Kind: nameQuestion, Name: id, Means: means, At: f.now().UnixMilli()}
}

// questionOf finds the question a claim answers: by its name, else by asking
// whether it answers the same one as a fact that is held. open are the
// questions it might be, while nobody can tell.
func (m *Manager) questionOf(ctx context.Context, f *facts, sp *space, t telling) (id string, names []store.NameRow, open []string, err error) {
	id = t.Subject + "|" + what(t.What)
	for _, n := range sp.names {
		if n.Kind == nameQuestion && n.Name == id {
			return n.Means, nil, nil, nil
		}
	}
	if q := sp.questions[id]; q != nil && len(q.said) > 0 || f.off&RuleOneQuestion != 0 {
		return id, nil, nil, nil
	}
	t.Question = id
	of, _, open, err := m.compare(ctx, f, sp, t, false)
	if err != nil || of == "" {
		return id, nil, open, err
	}
	return of, []store.NameRow{f.questionName(m, id, of)}, nil, nil
}

// saidAt is when something was said that may have come with a day only: then as
// late that day as it was heard, or the news of a day would seem older than
// what its morning said.
func saidAt(at, heard time.Time, loc *time.Location) time.Time {
	day := at.In(loc)
	if y, m, d := day.Date(); !day.Equal(time.Date(y, m, d, 0, 0, 0, 0, loc)) {
		return at
	}
	if last := LastDay(day.Format(time.DateOnly), loc); heard.After(last) {
		return last
	}
	return heard
}

// states reports a word on how things are, not one in passing.
func (t telling) states() bool {
	return t.Kind == KindStated || t.Kind == KindChanged || t.Kind == KindCorrected || t.Kind == KindEnded
}

// ending is the same word as the end of what another question was answered with.
func (t telling) ending(q *question) telling {
	of := q.said[0]
	t.ID, t.Ends, t.Kind, t.Value = shortHash(t.ID, "ends", q.id), t.ID, KindEnded, ""
	t.Question, t.Subject, t.About, t.Handle, t.What, t.Asked = q.id, of.Subject, of.About, of.Handle, of.What, nil
	t.Open, t.Against = 0, nil
	return t
}

// compare asks which question that is held a claim answers, "" for none. open
// are the likeliest ones, given only when the model is away.
func (m *Manager) compare(ctx context.Context, f *facts, sp *space, t telling, probe bool) (of string, d Decision, open []string, err error) {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	var held []Candidate
	seen := map[string]bool{t.Question: true} // not itself
	take := func(q *question, limit int) {
		if len(held) >= limit || seen[q.id] || len(q.said) == 0 || twoPeople(t, q.said[0]) {
			return
		}
		seen[q.id] = true
		if v := q.newest(); v != nil {
			held = append(held, Candidate{ID: q.id, Text: clipText(sp.explained(v.said[0], f.off), 300), OccurredAt: v.from})
		}
	}
	for _, qid := range sp.ids() {
		if q := sp.questions[qid]; len(q.said) > 0 && q.said[0].Subject == t.Subject {
			take(q, askedAbout)
		}
	}
	if f.off&RuleLinkBySubject == 0 {
		for _, q := range sp.linked(t) {
			take(q, len(held)+1)
		}
	}
	limit := len(held) + askedNear
	near := sp.rank(clipText(t.About+" "+t.What+" "+t.Text, 300), nil)
	if remote != nil {
		m.mu.Lock()
		hits, _ := m.askStore(ctx, t.What+" "+t.Text, askedNear, SearchOpts{})
		m.mu.Unlock()
		for _, h := range hits {
			if d, ok := sp.docs[h.Entry.ID]; ok && sp.questions[d.Question] != nil {
				near = append([]ranked{{q: sp.questions[d.Question]}}, near...)
			}
		}
	}
	for _, r := range near[:min(len(near), 2*askedNear)] {
		take(r.q, limit)
	}
	if len(held) == 0 {
		return "", d, nil, nil
	}
	d, ok, err := m.ask(ctx, f, MemoryEntry{Content: sp.explained(t, f.off), Source: t.Source, OccurredAt: t.At}, held, probe)
	switch {
	case err != nil:
		return "", d, nil, fmt.Errorf("memory: which question does it answer: %w", err)
	case !ok:
		return "", d, closest(t.Text, held), nil
	case d.Verdict != VerdictNew && d.P >= sameQuestion && seen[d.Of]:
		return d.Of, d, nil, nil
	}
	return "", d, nil, nil
}

// twoPeople reports two claims about different people.
func twoPeople(a, b telling) bool {
	thing := func(t telling) bool { return strings.HasPrefix(t.Subject, "name:") }
	return a.Subject != b.Subject && !thing(a) && !thing(b)
}

// newest is the value a question would be answered with, or the last one it had.
func (q *question) newest() *heldValue {
	var out *heldValue
	for _, v := range q.values {
		if v.idea || v.claim || v.slip {
			continue
		}
		if out == nil || v.live() && !out.live() || v.live() == out.live() && !v.from.Before(out.from) {
			out = v
		}
	}
	return out
}

// factDir marks the documents of facts.
const factDir = "answers"

// IsFactPath reports a document that these rules keep. Nothing else may merge,
// fold or edit it.
func IsFactPath(path string) bool {
	return strings.HasPrefix(path, "facts/"+factDir+"/") || strings.HasPrefix(path, "incidents/") && strings.Contains(path, "/"+factDir+"/")
}

// documents works out what the store should hold for some questions, and adds
// what differs from what it was last sent.
func (m *Manager) documents(f *facts, sp *space, ids []string, now time.Time, c *store.FactsChange) error {
	want := map[string]store.ValueRow{}
	entries := map[string]MemoryEntry{}
	var order []string
	for _, id := range ids {
		for _, d := range sp.questions[id].documents(now, f.loc()) {
			b, err := json.Marshal(d)
			if err != nil {
				return err
			}
			path := d.ID
			want[path] = store.ValueRow{ID: shortHash("value", m.namespace, path), Namespace: m.namespace, Path: path, Question: id, Entry: string(b), At: now.UnixMilli()}
			entries[path] = d
			order = append(order, path)
		}
	}
	touched := map[string]bool{}
	for _, id := range ids {
		touched[id] = true
	}
	out := m.outboxOf()
	send := func(path string, e MemoryEntry, was []string) error {
		if out == nil {
			return nil
		}
		row, moot, err := out.row(m.namespace, m.agentID, rowAnswer, path, e, was)
		if err != nil {
			return err
		}
		c.Outbox = append(c.Outbox, store.OutboxChange{Row: row, Settle: moot})
		return nil
	}
	// What is so now is sent before the end of what was.
	slices.SortStableFunc(order, func(a, b string) int { return cmp.Compare(entries[b].Importance, entries[a].Importance) })
	for _, path := range order {
		w, had := want[path], sp.docs[path]
		if had.Entry == w.Entry {
			continue
		}
		var was []string
		if had.Entry != "" {
			var old MemoryEntry
			if json.Unmarshal([]byte(had.Entry), &old) == nil && old.Content != entries[path].Content {
				was = []string{old.Content}
			}
		}
		c.Values = append(c.Values, w)
		e := entries[path]
		e.ID = ""
		if err := send(path, e, was); err != nil {
			return err
		}
	}
	paths := make([]string, 0, len(sp.docs))
	for p := range sp.docs {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, path := range paths {
		d := sp.docs[path]
		if _, ok := want[path]; ok || !touched[d.Question] {
			continue
		}
		c.DropValues = append(c.DropValues, d.ID)
		var old MemoryEntry
		if err := json.Unmarshal([]byte(d.Entry), &old); err != nil {
			return err
		}
		if old.ExpiresAt != nil && !old.ExpiresAt.After(now) {
			continue // the store drops it by itself
		}
		if err := send(path, MemoryEntry{ID: path}, []string{old.Content}); err != nil {
			return err
		}
	}
	return nil
}

func (f *facts) loc() *time.Location { return f.now().Location() }

// documents are a question's memories as the store should hold them: one for
// each value in each boundary it was said in. Each says its own state, for
// whoever reads the store without these rules.
func (q *question) documents(now time.Time, loc *time.Location) []MemoryEntry {
	var out []MemoryEntry
	path := map[string]string{} // of the values that ended, by when and where
	values := slices.Clone(q.values)
	slices.SortStableFunc(values, func(a, b *heldValue) int { return cmp.Compare(b2i(a.live()), b2i(b.live())) })
	for _, v := range values {
		if v.slip || v.over(now) || q.faded(now) {
			continue
		}
		ends := earliest(v.until, q.fades())
		seen := map[string]bool{}
		for _, t := range v.said {
			b := t.Source.Boundary
			if seen[b] {
				continue
			}
			seen[b] = true
			t.Words = wordsOf(v.said, func(x telling) bool { return x.Source.Boundary == b }, "")
			e := MemoryEntry{Role: "facts", Content: oneLine(t.Text) + t.said(), Tags: []string{t.About + " " + t.What}, Cues: t.Asked, Importance: 3, OccurredAt: v.from, Source: t.Source}
			if b != "" {
				e.Tags = append(e.Tags, "boundary:"+b)
			}
			e.Source.Told = nil // who was told is kept here, and changes nothing there
			dir := "facts/" + factDir
			if !ends.IsZero() {
				e.ExpiresAt = &ends
				dir = "incidents/" + v.said[0].At.In(loc).Format("2006/01") + "/" + factDir
			}
			e.ID = fmt.Sprintf("%s/%s/%s-%s.md", dir, cmp.Or(clipSlug(t.About), "it"), cmp.Or(clipSlug(t.What), "is"), shortHash(q.id, normal(v.value), fmt.Sprint(v.idea, v.claim), b)[:8])
			switch {
			case v.claim:
				e.Content, e.Importance = "Not confirmed, "+cmp.Or(t.ByName, "somebody")+" claims: "+e.Content, 1
			case v.idea:
				e.Content, e.Importance = "Idea, not decided: "+e.Content, 1
			case !v.to.IsZero():
				e.Content, e.Importance = "Earlier, until "+v.to.In(loc).Format("2006-01-02")+": "+e.Content, 1
				e.Cues = append([]string{"what the " + t.What + " of " + t.About + " used to be"}, e.Cues...)
				path[v.to.String()+b] = e.ID
			case v.disputed:
				e.Content, e.Importance = "Disputed, not settled: "+e.Content, 2
			default:
				e.Supersedes = path[v.from.String()+b]
			}
			out = append(out, e)
		}
	}
	return out
}

func clipSlug(s string) string {
	s = slugify(s)
	return strings.Trim(s[:min(len(s), 40)], "-")
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// outboxOf is the queue facts go through, whether or not other writes do.
func (m *Manager) outboxOf() *outbox {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.remote == nil {
		return nil
	}
	return m.remote.out
}
