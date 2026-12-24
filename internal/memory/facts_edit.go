package memory

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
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

const (
	unconfirmed = "Not confirmed, from somebody who is not known here: "
	noLonger    = "Earlier, no longer so since "
)

func isPast(f docFact) bool { return strings.HasPrefix(f.body, noLonger) }

func allPast(facts []docFact) bool {
	return len(facts) > 0 && !slices.ContainsFunc(facts, func(f docFact) bool { return !isPast(f) })
}

// noteEnded marks a plain memory as no longer so. It stays as it was written,
// with its own words to be found by, and is shown as what was: what was is no
// less true of its time, and may be what is asked.
func (f *facts) noteEnded(m *Manager, path, text string, at time.Time) error {
	if at.IsZero() || at.After(f.now()) {
		at = f.now()
	}
	f.learning.Lock()
	defer f.learning.Unlock()
	return f.db.SaveFacts(store.FactsChange{Namespace: m.namespace, Version: uuid.New().String(), At: at.UnixMilli(),
		Names: []store.NameRow{f.endedRow(m, path, text, at, "")}})
}

// againstPlain sets a new statement against the plain memories, which know no
// questions: held says that one of them already says it to the same people, and
// ended are those that are no longer so.
func (m *Manager) againstPlain(ctx context.Context, f *facts, t telling) (held bool, ended []store.NameRow, err error) {
	m.mu.Lock()
	decide, cfg := m.reconcile, m.reconcileCfg.withDefaults()
	m.mu.Unlock()
	if decide == nil || t.Outsider || t.Kind == KindPlan {
		return false, nil, nil
	}
	settles := (t.Kind == KindStated || t.Kind == KindChanged || t.Kind == KindCorrected || t.Kind == KindEnded) && f.now().Sub(t.At) < 7*24*time.Hour
	entry := MemoryEntry{Content: t.whole(), Tags: []string{t.About, t.What}, Source: t.Source, OccurredAt: t.At}
	near := m.near(ctx, entry, cfg.Candidates, func(of []Source) bool {
		// One that says nothing of where it came from is read by the operator only.
		return len(of) == 0 || sameReach(of, t.Source) ||
			t.Source.Operator && !slices.ContainsFunc(of, func(s Source) bool { return s.audience() != AudienceOperator })
	})
	for len(near) > 0 && len(ended) < 3 {
		shown := make([]Candidate, len(near))
		for i, h := range near {
			shown[i] = Candidate{ID: strconv.Itoa(i + 1), Text: h.fact.text(), OccurredAt: h.at}
		}
		d, err := decide.Reconcile(ctx, entry, shown)
		if err != nil {
			return false, nil, fmt.Errorf("memory: is it held already: %w", err)
		}
		i := slices.IndexFunc(shown, func(c Candidate) bool { return c.ID == d.Of })
		switch {
		case i < 0:
			return false, ended, nil
		case d.Verdict == VerdictSame && d.P >= cfg.Same:
			known, err := m.factSources([]string{near[i].path})
			of := known[docKey(m.namespace, near[i].path)][factHash(near[i].fact.text())]
			return len(ended) == 0 && (len(of) > 0 || t.Source.audience() == AudienceOperator), ended, err
		case (d.Verdict == VerdictUpdates || d.Verdict == VerdictContradicts) && d.P >= cfg.Replace && settles:
			ended = append(ended, f.endedRow(m, near[i].path, near[i].fact.text(), t.At, t.Message))
			near = slices.Delete(near, i, i+1)
		default:
			return false, ended, nil
		}
	}
	return false, ended, nil
}

func (f *facts) endedRow(m *Manager, path, text string, at time.Time, message string) store.NameRow {
	doc := docKey(m.namespace, path)
	return store.NameRow{ID: shortHash(nameEnded, doc, factHash(text)), Namespace: m.namespace, Kind: nameEnded, Name: doc, Means: text, Boundary: message, At: at.UnixMilli()}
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
		mark = noLonger + at.In(p.f.loc()).Format("2006-01-02") + ": "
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
	if !e.Source.Known() {
		return Saved{}, false, nil // nobody said it: it settles nothing
	}
	claims, err := f.Read(ctx, e)
	if err != nil {
		f.log.Warn("memory: a note could not be taken apart; it is kept as it is", zap.Error(err))
		return Saved{}, false, nil
	}
	if len(claims) == 0 {
		return Saved{}, false, nil
	}
	s := e.Source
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
	case len(got.questions) == 0 && got.held > 0:
		return Saved{State: SaveSame}, true, nil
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
