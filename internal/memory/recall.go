package memory

import (
	"context"
	"os"
	"strings"
	"time"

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
)

// ScopesFromEnv is KARMAX_MEMORY_SCOPES: shadow or on, anything else is off.
func ScopesFromEnv() Scoping {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KARMAX_MEMORY_SCOPES"))) {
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
	// Operator is the operator in their own chat, or KARMAX's own upkeep.
	Operator bool
	// Conversation is the key of the chat the answer goes to.
	Conversation string
	Boundary     string

	// at is the chat itself, for a source that names the chat and not the
	// account it was read through.
	at Source
}

// AskerFrom is who the current work answers, by its source.
func AskerFrom(ctx context.Context) Asker { return SourceFrom(ctx).Asker() }

// Asker is who an answer to work from this source goes to.
func (s Source) Asker() Asker {
	return Asker{Operator: s.Operator, Conversation: s.Conversation, Boundary: s.Boundary,
		at: Source{Channel: s.Channel, Account: s.Account, Chat: s.Chat, Conversation: s.Conversation, Person: s.Person, Direct: s.Direct}}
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
		return a.Conversation == audience || audience == s.Conversation && sameChat(a.at, s)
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

// Recall reads memory for an asker.
func (m *Manager) Recall(ctx context.Context, q Query, who Asker) (Recalled, error) {
	m.mu.Lock()
	scopes, remote := m.scopes, m.remote
	m.mu.Unlock()
	find := m.semantic
	if q.Exact {
		find = m.phrase
	}
	k := q.TopK
	f := m.rules()
	if scopes == ScopesOn && !who.Operator || f.on() { // a question has a document for each of its values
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
	if f.on() {
		return m.recallFacts(ctx, f, q, who, scopes, found, since, err)
	}
	if err != nil || scopes == ScopesOff {
		return Recalled{Results: found}, err
	}
	return m.scoped(ctx, q, who, scopes, found, since)
}

// scoped applies the rule to what a search found.
func (m *Manager) scoped(ctx context.Context, q Query, who Asker, scopes Scoping, found []SearchResult, since time.Time) (Recalled, error) {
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
				got = m.cutFact(ctx, r.Entry.ID, f, sources)
			}
			marked, ok := rules.shown(docKey(m.namespace, r.Entry.ID), f, got)
			if !ok {
				continue
			}
			changed = changed || marked != f
			for _, s := range got {
				if who.may(s) {
					told, from = append(told, marked), append(from, s)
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
