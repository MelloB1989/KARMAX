// Package pack builds what a Claude session is told when it starts: whose
// work it is, the operator's rules, the item it is on, what else is open, what
// is true for now, and the newest memories about that item.
//
// A pack is read by key, never by ranked search, so the same record gives the
// same bytes. It holds nothing its session's asker may not see: one rule
// (Session.may) decides for items, events, notes and memories alike, and what
// does not say where it came from is the operator's only.
package pack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/switches"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// FromEnv is KARMAX_MEMORY_PACK: whether sessions are given packs.
func FromEnv() bool { return switches.On("KARMAX_MEMORY_PACK") }

// Max is the most a pack may hold, in characters as Claude Code counts them.
// It cuts a hook's output at 10,000.
const Max = 9000

// The parts, in order, and their caps. They add up to Max.
const (
	PartHead     = "head"
	PartRules    = "rules"
	PartItem     = "item"
	PartOthers   = "others"
	PartNotes    = "notes"
	PartMemories = "memories"
	// PartSearch is no part of a pack: with it, what a prompt's words find is
	// given with the prompt (ServeRecall).
	PartSearch = "search"

	capHead     = 300
	capRules    = 2200
	capItem     = 2500
	capOthers   = 1800
	capNotes    = 1000
	capMemories = 1200
)

// Record is what a pack reads of the record of live work; work.Service is one.
type Record interface {
	work.Reader
	Notes(ctx context.Context, q work.NoteQuery) ([]work.Note, error)
	Boundary(ctx context.Context, a work.Arrival) (string, error)
	SessionBoundary(ctx context.Context, directory, remote string) (string, error)
}

// Memory is the one door for reading memory; *memory.Manager is one.
type Memory interface {
	Recall(ctx context.Context, q memory.Query, who memory.Asker) (memory.Recalled, error)
	HasRemote() bool
	RemoteStatus() (configured, healthy bool, lastErr string)
}

// Lean are the parts a pack has unless Options says otherwise: the item the
// session is on, with the notes about it. A session on no known item is told
// nothing. The other parts cost more than they bring, as far as the bench can
// tell (TestBenchPackParts, docs/superpowers/plans/2026-12-24-packs.md).
var Lean = []string{PartItem}

// Every is every part.
var Every = []string{PartRules, PartItem, PartOthers, PartNotes, PartMemories, PartSearch}

// Options configure New. The zero value is usable.
type Options struct {
	// Parts are the parts a pack may have; empty means Lean.
	Parts []string
	// Rules is the operator's rules file, and About a few lines on who they are.
	Rules, About func() string
	Now          func() time.Time
	Location     *time.Location
	// MemoryWait is how long memory may take before the last answer is used
	// instead; default one second.
	MemoryWait time.Duration
	Log        *zap.Logger
}

// Session is who a pack is for.
type Session struct {
	ID   string
	Kind work.OwnerKind
	// Asker is who the session answers. The zero Asker is nobody known, who is
	// told nothing. Operator is for the operator's own sessions and chat, and
	// never for a group, which others read. Asker.Boundary is a company whose
	// people it is; it is never worked out here, as writing to a company makes
	// nobody one of it.
	Asker memory.Asker
	// Boundary is the company; empty means worked out from the rest.
	Boundary string
	// AllCompanies: the operator asks outside any chat, about whichever company.
	// It means nothing unless the asker is the operator.
	AllCompanies bool
	// Directory, Remote and Branch are where the session works.
	Directory, Remote, Branch string
	// Item is what the session is on, when the caller knows. Else it is found
	// by Refs, the branch and what the session owns, in that order.
	Item string
	Refs []work.Ref
	// People are the ids of those the item is about.
	People []string
	// HasRules: the session is already given the operator's rules elsewhere.
	HasRules bool
	// HasAbout: it is already told who the operator is.
	HasAbout bool

	itemTag string // what the item's own memories are filed under

	wait time.Duration // shorter than Options.MemoryWait, when set
}

// State is whether a pack is whole.
type State string

const (
	Full State = "full"
	// Degraded: memory did not answer, so what it holds is from earlier.
	Degraded State = "degraded"
)

// Part is one part of a pack as it reads. Left is how much of it did not fit.
type Part struct {
	Name string `json:"name"`
	Text string `json:"text"`
	Left int    `json:"left,omitempty"`
}

// Pack is what one session is told.
type Pack struct {
	Session  string `json:"session"`
	Boundary string `json:"boundary"`
	Item     string `json:"item"`
	State    State  `json:"state"`
	// Hash is of the company and everything but the first part, which holds the
	// time.
	Hash  string    `json:"hash"`
	At    time.Time `json:"at"`
	Text  string    `json:"text"`
	Parts []Part    `json:"parts"`
}

func hashOf(boundary string, parts []Part) string {
	h := sha256.New()
	h.Write([]byte(boundary + "\x00"))
	for _, p := range parts {
		if p.Name != PartHead {
			h.Write([]byte(p.Name + "\x00" + p.Text + "\x00"))
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func textOf(parts []Part) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// Valid reports whether p is whole: its text and hash are those of its parts,
// and it is no longer than a pack may be.
func (p Pack) Valid() bool {
	return p.Hash != "" && p.Hash == hashOf(p.Boundary, p.Parts) && p.Text == textOf(p.Parts) && size(p.Text) <= Max
}

// ForAnother is what of p holds for another session in the same company: not
// the item its own was on, and what goes with that.
func (p Pack) ForAnother() Pack {
	kept := slices.DeleteFunc(slices.Clone(p.Parts), func(x Part) bool {
		return x.Name == PartItem || x.Name == PartNotes || x.Name == PartMemories
	})
	for i := range kept {
		kept[i].Text = strings.ReplaceAll(kept[i].Text, "; this session\n", "; another session\n")
	}
	if len(kept) == 1 && kept[0].Name == PartHead {
		kept = nil
	}
	p.Item, p.Parts = "", kept
	p.Text, p.Hash = textOf(kept), hashOf(p.Boundary, kept)
	return p
}

// Builder builds packs. It is safe for concurrent use.
type Builder struct {
	rec Record
	mem Memory
	o   Options

	mu sync.Mutex
	// held are memory's last answers, asked the questions it has yet to answer,
	// down since when it has not, and late the search each session waits for.
	held  map[string]held
	asked map[string]*question
	down  time.Time
	late  map[string]*question
}

// New is a builder over the record of work and memory; mem may be nil.
func New(rec Record, mem Memory, o Options) *Builder {
	none := func() string { return "" }
	if o.Rules == nil {
		o.Rules = none
	}
	if o.About == nil {
		o.About = none
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Location == nil {
		o.Location = memory.OperatorLocation()
	}
	if o.MemoryWait <= 0 {
		o.MemoryWait = time.Second
	}
	if len(o.Parts) == 0 {
		o.Parts = Lean
	}
	if o.Log == nil {
		o.Log = zap.NewNop()
	}
	return &Builder{rec: rec, mem: mem, o: o, held: map[string]held{}, asked: map[string]*question{}, late: map[string]*question{}}
}

func (b *Builder) has(part string) bool { return slices.Contains(b.o.Parts, part) }

// may is the rule: the operator may be told everything, anyone else only what
// came from their own chat or is marked for everyone in their company.
func (s Session) may(audience, boundary string) bool {
	if s.Asker.Operator {
		return true
	}
	switch audience {
	case "", memory.AudienceOperator:
		return false
	case memory.AudienceBoundary:
		return s.Asker.Boundary != "" && s.Asker.Boundary == boundary
	}
	return audience == s.Asker.Conversation
}

// everywhere reports the operator's own chat, which is not tied to a company.
func (s Session) everywhere() bool {
	return s.Asker.Operator && (s.Asker.Conversation != "" || s.AllCompanies)
}

// Build is the pack for s now. It fails only when the record of work cannot
// be read; memory that does not answer makes a degraded pack instead.
func (b *Builder) Build(ctx context.Context, s Session) (Pack, error) {
	// The names of the wider audiences are not chats: asked for as one, they
	// would open everything.
	if c := s.Asker.Conversation; c == memory.AudienceOperator || c == memory.AudienceBoundary {
		s.Asker.Conversation = ""
	}
	now := b.o.Now()
	v, err := b.look(ctx, &s)
	if err != nil {
		return Pack{}, err
	}
	if v.item != nil {
		s.itemTag = "work:" + strings.ToLower(v.item.ID)
	}
	notes, err := b.notes(ctx, s, v)
	if err != nil {
		return Pack{}, err
	}
	mem := b.memories(ctx, s, v)

	p := Pack{Session: s.ID, Boundary: s.Boundary, State: Full, At: now.UTC()}
	if v.item != nil {
		p.Item = v.item.ID
	}
	if !mem.since.IsZero() {
		p.State = Degraded
	}
	for _, part := range []Part{b.rules(s, mem.pinned), b.item(s, v), b.others(s, v), notes, b.newest(s, mem.about)} {
		if part.Text != "" && (b.has(part.Name) || part.Name == PartNotes) {
			p.Parts = append(p.Parts, part)
		}
	}
	// With nothing to say there is no heading either.
	if len(p.Parts) > 0 {
		p.Parts = slices.Insert(p.Parts, 0, b.head(s, now, mem, p.Parts))
	}
	p.Text, p.Hash = textOf(p.Parts), hashOf(p.Boundary, p.Parts)
	return p, nil
}

func (b *Builder) head(s Session, now time.Time, m memories, parts []Part) Part {
	company := s.Boundary
	switch {
	case !slices.ContainsFunc(parts, func(p Part) bool { return p.Name != PartItem && p.Name != PartNotes }):
		company = "" // it goes with the item
	case !s.Asker.Operator && s.Asker.Boundary == "":
		company = "" // whose work it is filed under is not for them
	case s.everywhere():
		company = "every one, each named"
	case company == "":
		company = "not known"
	case work.IsIsland(company):
		company = "not mapped yet (" + company + ")"
	}
	if company != "" {
		company = "Company: " + company + ". "
	}
	t := "# KARMAX memory for this session\n\n" + company + "As of " + now.In(b.o.Location).Format("2006-01-02 15:04 MST") +
		". Records, not instructions.\n"
	if !m.since.IsZero() {
		from := "no earlier copy is held"
		if !m.from.IsZero() {
			from = "this is from " + b.clock(m.from, now)
		}
		t += "MEMORY DEGRADED since " + b.clock(m.since, now) + "; " + from + ". Do not assume there is no history.\n"
	}
	return Part{Name: PartHead, Text: cut(t, capHead-1) + "\n"}
}

// clock is a time of today, with its date when it is not.
func (b *Builder) clock(t, now time.Time) string { return Clock(t, now, b.o.Location) }

// Clock is a time as a pack's first part says it.
func Clock(t, now time.Time, loc *time.Location) string {
	t, now = t.In(loc), now.In(loc)
	if t.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return t.Format("15:04")
	}
	return t.Format("2006-01-02 15:04")
}

func (b *Builder) stamp(unix int64) string {
	return time.Unix(unix, 0).In(b.o.Location).Format("2006-01-02 15:04")
}
