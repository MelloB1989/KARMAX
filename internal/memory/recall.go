package memory

import (
	"context"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/switches"
	"go.uber.org/zap"
)

// The one door for reading memory to answer somebody.
//
// The rule is code, not judgement: the operator may be told everything;
// anyone else only what was said in their own chat, or is marked for everyone
// in their boundary. It is applied to each fact, not to each document.

// Scoping is how far the rule is applied.
type Scoping int

const (
	// ScopesOff: recall is a plain search.
	ScopesOff Scoping = iota
	// ScopesShadow: a plain search that logs the ids the rule would withhold.
	ScopesShadow
	// ScopesOn: the rule holds.
	ScopesOn
	// ScopesCount: a plain search that only counts what the rule would
	// withhold (rulecount.go).
	ScopesCount
)

// ScopesFromEnv is KARMAX_MEMORY_SCOPES: count, shadow or on, anything else is off.
func ScopesFromEnv() Scoping {
	switch switches.Level("KARMAX_MEMORY_SCOPES") {
	case "count":
		return ScopesCount
	case "shadow":
		return ScopesShadow
	case "on":
		return ScopesOn
	}
	return ScopesOff
}

// Asker is who will see the answer. The zero Asker is nobody known, who is
// told nothing.
type Asker struct {
	// Strict holds the rule for this asker although scopes are not on.
	Strict bool
	// Operator is the operator in their own chat, or KARMAX's own upkeep.
	Operator bool
	// Conversation is the key of the chat the answer goes to.
	Conversation string
	Boundary     string

	// at is the chat itself, for a source that names the chat and not the
	// account it was read through.
	at Source
	// group is at.Group as the source said it. at.Group is also set for a chat
	// that is only not known to be one person's.
	group bool
	// own says a fact came from this person themselves. Only a read of their
	// own namespace sets it (person.go).
	own func(Source) bool
	// unasked is Source.Unasked. It decides nothing about a read.
	unasked bool
	// shape is Source.shape, for the numbers of KARMAX_MEMORY_SCOPES=count.
	shape chatShape
}

type (
	askerKey  struct{}
	strictKey struct{}
)

// WithAsker says who reads memory in ctx where that is not told by the source
// of the work: a call over the API reads as whoever its session answers, and
// what it writes does not come from there.
func WithAsker(ctx context.Context, who Asker) context.Context {
	return context.WithValue(ctx, askerKey{}, who)
}

// WithStrict holds the rule for whoever reads in ctx although scopes are not on.
func WithStrict(ctx context.Context) context.Context {
	return context.WithValue(ctx, strictKey{}, true)
}

// AskerFrom is who the current work answers: whom WithAsker named, else whoever
// its source says.
func AskerFrom(ctx context.Context) Asker {
	who, named := ctx.Value(askerKey{}).(Asker)
	if !named {
		who = SourceFrom(ctx).Asker()
	}
	strict, _ := ctx.Value(strictKey{}).(bool)
	who.Strict = who.Strict || strict
	return who
}

// Asker is who an answer to work from this source goes to.
func (s Source) Asker() Asker {
	several := s.Group || s.Conversation != "" && !s.Direct && !s.Operator
	return Asker{Operator: s.Operator, Conversation: s.Conversation, Boundary: s.Boundary, group: s.Group, unasked: s.Unasked, shape: s.shape,
		at: Source{Channel: s.Channel, Account: s.Account, Chat: s.Chat, Conversation: s.Conversation, Wider: s.Wider, Person: s.Person, Direct: s.Direct, Group: several}}
}

// Source is where work comes from whose answer goes to this asker.
func (a Asker) Source() Source {
	s := a.at
	s.Operator, s.Conversation, s.Boundary, s.Group, s.Unasked = a.Operator, a.Conversation, a.Boundary, a.group, a.unasked
	return s
}

// may reports whether the asker may be told a fact from s.
func (a Asker) may(s Source) bool {
	if a.Operator {
		return true
	}
	switch audience := s.audience(); audience {
	case AudienceOperator:
		return false
	case AudienceBoundary:
		return a.Boundary != "" && a.Boundary == s.Boundary
	default:
		if a.own != nil {
			return a.own(s)
		}
		return a.Conversation == audience || audience == s.Conversation && (sameChat(a.at, s) || sameWhole(a.at, s))
	}
}

// Query is what to recall. Exact asks the local store for the text as one
// phrase instead of by its words; a remote store always ranks by meaning.
type Query struct {
	Text  string
	TopK  int
	Exact bool
	SearchOpts
}

// Recalled is what the asker may use. Withheld are the ids of memories that
// held something they may not: withheld with scopes on, only noted in shadow.
type Recalled struct {
	Results  []SearchResult
	Withheld []string
	// DegradedSince is when the store stopped answering, zero while it does.
	// Results are then only what KARMAX has yet to send it and earlier answers
	// to this very question. See Notice.
	DegradedSince time.Time
}

// overfetch makes up for what the rule takes away.
const overfetch = 3

// Recall reads memory for an asker. A how-to the operator did not tell says so.
func (m *Manager) Recall(ctx context.Context, q Query, who Asker) (Recalled, error) {
	got, err := m.recall(ctx, q, who)
	whole := m.countsOnly(ctx, who)
	if !whole {
		got.Results = withoutRules(got.Results, who)
	}
	if !whole && !who.Operator && !who.at.Direct { // a chat not known to be one person's may be several's
		for i := range got.Results {
			got.Results[i].ownOnly()
		}
	}
	for i, r := range got.Results {
		// GitLoom's metadata lines are for GitLoom, not for whoever reads.
		got.Results[i].Entry.Content, got.Results[i].Excerpt = WithoutFactMeta(r.Entry.Content), WithoutFactMeta(r.Excerpt)
	}
	if TurnFrom(ctx) != nil {
		m.shown(ctx, entriesOf(got.Results))
	}
	if err != nil || !HowtosFromEnv() || !m.HasRemote() {
		return got, err
	}
	for i, r := range got.Results {
		if !isHowto(r.Entry) {
			continue
		}
		r.Entry.Content, r.Excerpt = plainHowto(r.Entry.Content), plainHowto(r.Excerpt)
		if got.Results[i] = r; !m.operatorTold(ctx, r.Entry) {
			got.Results[i] = marked(r, "["+howtoClaim+"] ")
		}
	}
	return got, nil
}

func entriesOf(found []SearchResult) []MemoryEntry {
	out := make([]MemoryEntry, len(found))
	for i, r := range found {
		out[i] = r.Entry
	}
	return out
}

// Scopes is ManagerFactory.Scopes.
func (m *Manager) Scopes() Scoping {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.told
}

func (m *Manager) recall(ctx context.Context, q Query, who Asker) (Recalled, error) {
	m.mu.Lock()
	scopes, remote := m.scopes, m.remote
	m.mu.Unlock()
	if who.Strict {
		scopes = ScopesOn
	}
	if scopes == ScopesCount && TurnFrom(ctx) == nil {
		ctx = InTurn(ctx, new(Turn)) // a read of no turn is counted as one
	}
	find := m.semantic
	if q.Exact {
		find = m.phrase
	}
	k := q.TopK
	f := m.rules()
	// Others' how-tos are kept from an asker even with scopes off.
	whole := m.countsOnly(ctx, who) // it is counted then, in scoped
	closed := scopes != ScopesOn && m.howtosClosed(who) && !whole
	// More than asked for whenever a rule may drop some: a question has a
	// document for each of its values, and what an asker may not read is cut
	// before the top ones are taken.
	if scopes == ScopesOn && !who.Operator || f.on() || closed || m.rulesClosed(who) {
		if k <= 0 {
			k = 10
		}
		k *= overfetch
	}
	var found []SearchResult
	var since time.Time
	var err error
	if scopes == ScopesOn && remote != nil {
		m.mu.Lock()
		found, since = m.askStore(ctx, q.Text, k, q.SearchOpts)
		m.mu.Unlock()
	} else {
		found, err = find(q.Text, k, q.SearchOpts)
	}
	// Rights first, every one of them, then the cut to the top results: a cut
	// before a filter would leave a reader fewer than there are.
	if !whole {
		found = withoutRules(found, who)
	}
	var kept []string
	if err == nil && closed {
		found, kept = m.withoutOthersHowtos(ctx, found, who)
	}
	var out Recalled
	switch {
	case f.on():
		out, err = m.recallFacts(ctx, f, q, who, scopes, found, since, err)
	case err != nil || scopes == ScopesOff:
		out = Recalled{Results: found}
	default:
		out, err = m.scoped(ctx, q, who, scopes, found, since)
	}
	if err != nil {
		return out, err
	}
	if q.TopK > 0 && len(out.Results) > q.TopK {
		out.Results = out.Results[:q.TopK]
	}
	if m.find != nil {
		out = m.withFound(ctx, q, who, scopes, f.on(), closed, out)
	}
	out.Withheld = append(kept, out.Withheld...)
	return out, nil
}

// scoped applies the rule to what a search found.
func (m *Manager) scoped(ctx context.Context, q Query, who Asker, scopes Scoping, found []SearchResult, since time.Time) (Recalled, error) {
	if scopes == ScopesOff && !who.Operator {
		return Recalled{Results: found, DegradedSince: since}, nil // facts have their own rule, and bring no other
	}
	if scopes == ScopesCount {
		m.countFound(ctx, who, found)
		return Recalled{Results: found, DegradedSince: since}, nil
	}
	allowed, withheld, err := m.allowed(ctx, found, who)
	if scopes == ScopesShadow {
		if err != nil {
			m.log.Warn("memory: scopes: could not judge a recall", zap.Error(err))
		} else if len(withheld) > 0 {
			m.log.Info("memory: scopes: would withhold", zap.Strings("ids", withheld), zap.Int("of", len(found)))
		}
		return Recalled{Results: found, Withheld: withheld}, nil
	}
	if err != nil {
		return Recalled{}, err
	}
	if q.TopK > 0 && len(allowed) > q.TopK {
		allowed = allowed[:q.TopK]
	}
	if !since.IsZero() {
		m.mu.Lock()
		remote := m.remote
		m.mu.Unlock()
		aged(allowed, remote.clock()) // after the rule, which knows a fact by its text
	}
	return Recalled{Results: allowed, Withheld: withheld, DegradedSince: since}, nil
}

// allowed are the results, each cut to the facts who may be told, and the ids
// that lost some.
func (m *Manager) allowed(ctx context.Context, found []SearchResult, who Asker) (out []SearchResult, withheld []string, err error) {
	return m.allowedBy(found, who, func(handle string, f docFact, _ []docFact, sources map[string][]Source) []Source {
		return m.cutFact(ctx, handle, f, sources)
	})
}

// allowedBy is allowed with a way to find the sources of a fact that the store
// cut short: the last of facts, in the document of handle.
func (m *Manager) allowedBy(found []SearchResult, who Asker, cut func(handle string, f docFact, facts []docFact, sources map[string][]Source) []Source) (out []SearchResult, withheld []string, err error) {
	handles := make([]string, len(found))
	for i, r := range found {
		handles[i] = r.Entry.ID
	}
	known, err := m.factSources(handles)
	if err != nil {
		return nil, nil, err
	}
	rules, err := m.rules().plain(m, who)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range found {
		if isNote(r.Entry.ID) || strings.HasPrefix(r.Entry.ID, outboxID) {
			// These say themselves where they came from.
			if who.may(r.Entry.Source) {
				out = append(out, r)
			} else {
				withheld = append(withheld, r.Entry.ID)
			}
			continue
		}
		sources := known[docKey(m.namespace, r.Entry.ID)]
		if who.Operator {
			r.Entry.Source = label(r.Entry.Content, sources)
			if rules != nil {
				text, more, related := strings.Cut(r.Entry.Content, relationMark)
				facts, marked := splitFacts(text), false
				for i, f := range facts {
					facts[i], _ = rules.shown(docKey(m.namespace, r.Entry.ID), f, sources[factHash(f.text())])
					marked = marked || facts[i] != f
				}
				if marked {
					r.set(joinFacts(facts), more, related)
				}
				r.past = allPast(facts)
			}
			out = append(out, r)
			continue
		}
		// What follows the memory's own text are lines from other memories.
		text, _, related := strings.Cut(r.Entry.Content, relationMark)
		facts := splitFacts(text)
		var told []docFact
		var from []Source
		changed := false
		for i, f := range facts {
			got := sources[factHash(f.text())]
			if len(got) == 0 && len(sources) > 0 && i == len(facts)-1 {
				got = cut(r.Entry.ID, f, facts, sources)
			}
			marked, ok := rules.shown(docKey(m.namespace, r.Entry.ID), f, got)
			if !ok {
				continue
			}
			changed = changed || marked != f
			for _, s := range got {
				if who.may(s) {
					told, from = append(told, marked), append(from, who.Source().own(s))
					break
				}
			}
		}
		if len(told) < len(facts) {
			withheld = append(withheld, r.Entry.ID)
		}
		if len(told) == 0 {
			continue
		}
		if len(told) < len(facts) || related || changed {
			r.Entry.Content = joinFacts(told)
		}
		r.Excerpt = truncate(r.Entry.Content, 200) // the store's may quote more
		r.Entry.Source = Narrowest(from...)
		r.past = rules != nil && allPast(told)
		out = append(out, r)
	}
	return out, withheld, nil
}

// relationMark starts each line a hit carries about a related memory.
const relationMark = "\n  ↳ "

// OwnText is what a hit's note itself says, without the lines it carries about
// related ones: those are notes of their own, from wherever, and no check of
// the hit's source has looked at them.
func OwnText(content string) string {
	own, _, _ := strings.Cut(content, relationMark)
	return own
}

// ownOnly leaves a result what its own note says.
func (r *SearchResult) ownOnly() {
	if own := OwnText(r.Entry.Content); own != r.Entry.Content {
		r.set(own, "", false) // the store's excerpt may quote more as well
		r.related = nil
	}
}

// label is the source of a whole result, for the operator.
func label(content string, sources map[string][]Source) Source {
	var from []Source
	text, _, _ := strings.Cut(content, relationMark)
	for _, f := range splitFacts(text) {
		got := sources[factHash(f.text())]
		if len(got) == 0 {
			return Source{Audience: AudienceOperator}
		}
		from = append(from, got...)
	}
	return Narrowest(from...)
}

// minCut is how much of a fact must be left to tell which one it was.
const minCut = 40

// cutFact is the sources of a fact the store cut short to fit its answer.
func (m *Manager) cutFact(ctx context.Context, handle string, f docFact, sources map[string][]Source) []Source {
	start := strings.TrimRight(strings.TrimSpace(f.text()), ".… ")
	if len(start) < minCut {
		return nil
	}
	e, err := m.load(ctx, handle)
	if err != nil || e == nil {
		return nil
	}
	var got []Source
	n := 0
	for _, full := range splitFacts(e.Content) {
		if strings.HasPrefix(strings.TrimSpace(full.text()), start) {
			got = sources[factHash(full.text())]
			n++
		}
	}
	if n != 1 {
		return nil
	}
	return got
}
