package memory

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Facts by their handles: read, corrected and forgotten one question at a
// time, whether the handle is the question's or one of its documents'.

// Facts is which rules this memory follows.
func (m *Manager) Facts() FactsMode {
	if f := m.rules(); f.on() {
		return f.Mode
	}
	return FactsOff
}

// at is the question a handle names, nil for none.
func (sp *space) at(handle string) *question {
	path, _, _ := strings.Cut(handle, "#")
	if d, ok := sp.docs[path]; ok {
		return sp.questions[d.Question]
	}
	for id, q := range sp.questions {
		if factHandle(id) == path && len(q.said) > 0 {
			return q
		}
	}
	return nil
}

// facing are the rules, when they are on and a handle is theirs.
func (m *Manager) facing(handle string) *facts {
	if f := m.rules(); f.on() && IsFactPath(handle) {
		return f
	}
	return nil
}

// listed are entries of a list as somebody may read them: a question once, as
// Recall shows it, in place of its documents.
func (f *facts) listed(m *Manager, who Asker, all []MemoryEntry) ([]MemoryEntry, error) {
	r, err := f.readers(who, f.now())
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	sp, err := f.space(m.namespace)
	if err != nil {
		return nil, err
	}
	var out []MemoryEntry
	seen := map[string]bool{}
	for _, e := range all {
		if !IsFactPath(e.ID) {
			out = append(out, e)
			continue
		}
		q := sp.at(e.ID)
		if q == nil || seen[q.id] {
			continue // a document on its way out
		}
		seen[q.id] = true
		for _, l := range q.lines(r, f.loc(), 1) {
			out = append(out, l.Entry)
		}
	}
	return out, nil
}

// correctFact puts a statement in the place of what is so.
func (m *Manager) correctFact(ctx context.Context, f *facts, handle, content string) error {
	f.mu.Lock()
	sp, err := f.space(m.namespace)
	var last telling
	if err == nil {
		if q := sp.at(handle); q != nil {
			last = q.said[len(q.said)-1]
			if v := q.newest(); v != nil {
				last = v.said[0]
			}
		}
	}
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if last.ID == "" {
		return fmt.Errorf("%w: %s", ErrNotStored, handle)
	}
	s := SourceFrom(ctx)
	s.MessageID, s.At = "correction:"+uuid.New().String(), f.now()
	return m.Learn(ctx, Said{Source: s, Claims: []Claim{{About: last.About, Handle: last.Handle, What: last.What, Value: content, Text: content, Kind: KindCorrected, of: last.Question}}})
}

// forgetFacts drops all that was said of a question.
func (m *Manager) forgetFacts(ctx context.Context, f *facts, handle string) error {
	f.mu.Lock()
	sp, err := f.space(m.namespace)
	id := ""
	if err == nil {
		if q := sp.at(handle); q != nil {
			id = q.id
		}
	}
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if id == "" {
		return fmt.Errorf("%w: %s", ErrNotStored, handle)
	}
	return m.Learn(ctx, Said{Source: Internal("forget"), forget: id})
}

// outsider reports words of somebody nobody here knows. Theirs never take the
// place of what is held.
func (f *facts) outsider(s Source) bool {
	if s.Operator || f.off&RuleOutsider != 0 {
		return false
	}
	_, known := f.who(s.Channel, s.Account, s.Person)
	return !known
}

const unconfirmed = "Not confirmed, from somebody who is not known here: "

// noteEnded marks a plain memory as no longer so. It stays as it was written,
// with its own words to be found by, and is shown as what was: what was is no
// less true of its time, and may be what is asked.
func (f *facts) noteEnded(m *Manager, path, text string, at time.Time) error {
	if at.IsZero() || at.After(f.now()) {
		at = f.now()
	}
	doc := docKey(m.namespace, path)
	f.learning.Lock()
	defer f.learning.Unlock()
	return f.db.SaveFacts(store.FactsChange{Namespace: m.namespace, Version: uuid.New().String(), At: at.UnixMilli(), Names: []store.NameRow{
		{ID: shortHash(nameEnded, doc, factHash(text)), Namespace: m.namespace, Kind: nameEnded, Name: doc, Means: text, At: at.UnixMilli()}}})
}

// plain is what is known of a namespace's plain memories.
type plain struct {
	f     *facts
	who   Asker
	ended map[string][]store.NameRow // by document
}

func (f *facts) plain(m *Manager, who Asker) (*plain, error) {
	if !f.on() {
		return nil, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	sp, err := f.space(m.namespace)
	if err != nil {
		return nil, err
	}
	p := &plain{f: f, who: who, ended: map[string][]store.NameRow{}}
	for _, n := range sp.names {
		if n.Kind == nameEnded {
			p.ended[n.Name] = append(p.ended[n.Name], n)
		}
	}
	return p, nil
}

// since is when a fact of a document ended, zero while it holds. The store may
// have cut its text short.
func (p *plain) since(doc, text string) (at time.Time) {
	if p == nil {
		return
	}
	start := strings.TrimRight(strings.TrimSpace(text), ".… ")
	for _, n := range p.ended[doc] {
		if factHash(n.Means) == factHash(text) || len(start) >= minCut && strings.HasPrefix(strings.TrimSpace(n.Means), start) {
			at = time.UnixMilli(n.At)
		}
	}
	return at
}

// shown is a plain fact as the asker may read it, marked when it is no longer
// so or when only outsiders said it. false: they are not told it.
func (p *plain) shown(doc string, x docFact, from []Source) (docFact, bool) {
	if p == nil {
		return x, true
	}
	mark := ""
	if at := p.since(doc, x.text()); !at.IsZero() {
		mark = "Earlier, no longer so since " + at.In(p.f.loc()).Format("2006-01-02") + ": "
	}
	if len(from) > 0 && !slices.ContainsFunc(from, func(s Source) bool { return s.Person == "" || !p.f.outsider(s) }) {
		if !p.who.Operator {
			return x, false
		}
		mark = unconfirmed + mark
	}
	if mark != "" {
		x.body = mark + cmp.Or(x.body, x.header)
	}
	return x, true
}

// saveClaims keeps a written note as the facts it holds. done is false for one
// that is kept as it is.
func (m *Manager) saveClaims(ctx context.Context, f *facts, e MemoryEntry) (saved Saved, done bool, err error) {
	claims, err := f.Read(ctx, e)
	if err != nil {
		f.log.Warn("memory: a note could not be taken apart; it is kept as it is", zap.Error(err))
		return Saved{}, false, nil
	}
	if len(claims) == 0 {
		return Saved{}, false, nil
	}
	s := e.Source
	if !s.Known() {
		s = Internal("unknown") // the operator's only
	}
	s.MessageID += ":note:" + factHash(e.Content)
	if e.ExpiresAt != nil {
		for i := range claims {
			if claims[i].Until.IsZero() {
				claims[i].Until = *e.ExpiresAt
			}
		}
	}
	f.learning.Lock()
	defer f.learning.Unlock()
	got, err := m.learn(ctx, f, Said{Source: s, Claims: claims})
	switch {
	case err != nil:
		return Saved{}, true, err
	case len(got.questions) == 0:
		return Saved{State: SaveDropped}, true, nil
	case got.wrote == 0:
		return Saved{State: SaveSame, Of: factHandle(got.questions[0])}, true, nil
	}
	return Saved{State: SaveQueued, ID: factHandle(got.questions[0])}, true, nil
}

func (f *facts) logOnly(m *Manager, e MemoryEntry) (Saved, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.appendToMarkdown(e); err != nil {
		return Saved{}, fmt.Errorf("write a loop's log: %w", err)
	}
	f.log.Debug("memory: a loop's log line is no memory", zap.Strings("tags", e.Tags))
	return Saved{State: SaveLogged}, nil
}
