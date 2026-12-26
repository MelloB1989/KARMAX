package memory

import (
	"context"
	"slices"
	"strings"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// What of a person's folder a turn starts with: whole documents, cut at a
// section's edge to stay small.
const (
	profileCap = 2000
	rulesCap   = 1000
	// peopleFirst is how many people a turn reads the folders of.
	peopleFirst = 3
)

// PersonPages is what a turn reads first about the people it concerns: the
// person of the chat it came from, then each person the text names by full
// name or by an alias only they have. For each, their profile.md and, only
// for a turn that acts for the operator, their rules.md: never for the person
// themselves or anybody else. Every section passes the same audience and
// company checks as anything Recall finds. Nothing unless
// KARMAX_MEMORY_PEOPLE_DIRS is on.
func (m *Manager) PersonPages(ctx context.Context, who Asker, text string) []SearchResult {
	p := m.peopleDirs()
	if p == nil || p.mode != PeopleDirsOn {
		return nil
	}
	var slugs []string
	add := func(f Folder, ok bool) {
		if ok && len(slugs) < peopleFirst && !slices.Contains(slugs, f.Slug) {
			slugs = append(slugs, f.Slug)
		}
	}
	if at := who.at; at.Person != "" {
		if id, ok := p.reg.Owner(at.Channel, at.Account, at.Person); ok {
			add(p.reg.Known(id))
		}
	}
	for _, id := range peopleNamedIn(text, p.reg.Names()) {
		add(p.reg.Known(id))
	}
	var found []SearchResult
	for _, slug := range slugs {
		parts := []struct {
			part string
			cap  int
		}{{PartProfile, profileCap}}
		if who.Operator {
			parts = append(parts, struct {
				part string
				cap  int
			}{PartRules, rulesCap})
		}
		for _, x := range parts {
			e, err := m.load(ctx, PersonPath(slug, x.part))
			if err != nil {
				m.log.Debug("memory: could not read a person's page", zap.String("person", slug), zap.Error(err))
				continue
			}
			if e == nil || strings.TrimSpace(e.Content) == "" {
				continue
			}
			found = append(found, SearchResult{Entry: *e, Score: 1})
		}
	}
	if len(found) == 0 {
		return nil
	}
	kept, _, err := m.allowed(ctx, found, who)
	if err != nil {
		m.log.Warn("memory: could not check who may see a person's pages", zap.Error(err))
		return nil
	}
	for i, r := range kept {
		limit := profileCap
		if _, part, _ := PersonOfPath(r.Entry.ID); part == PartRules {
			limit = rulesCap
		}
		kept[i].Entry.Content = capSections(WithoutFactMeta(r.Entry.Content), limit)
	}
	return kept
}

// peopleNamedIn is everybody text names by a whole name or alias that is theirs
// alone, in the order first named. A name two people go by names neither.
func peopleNamedIn(text string, names map[string][]string) []string {
	folded := " " + store.AliasKey(text) + " "
	type hit struct {
		at int
		id string
	}
	var hits []hit
	for key, ids := range names {
		if len(ids) != 1 || bareName(key) == key && honorifics[key] {
			continue
		}
		if i := strings.Index(folded, " "+key+" "); i >= 0 {
			hits = append(hits, hit{i, ids[0]})
		}
	}
	slices.SortFunc(hits, func(a, b hit) int { return a.at - b.at })
	var out []string
	for _, h := range hits {
		if !slices.Contains(out, h.id) {
			out = append(out, h.id)
		}
	}
	return out
}

// capSections is a document cut to at most limit bytes at a section's edge:
// the opening text, then the newest sections that fit.
func capSections(doc string, limit int) string {
	if len(doc) <= limit {
		return doc
	}
	facts := splitFacts(doc)
	var keep []docFact
	size := 0
	if len(facts) > 0 && facts[0].header == "" {
		keep, size, facts = facts[:1], len(facts[0].text()), facts[1:]
	}
	var tail []docFact
	for i := len(facts) - 1; i >= 0; i-- {
		n := len(facts[i].text()) + len(facts[i].header) + 5
		if size+n > limit {
			break
		}
		size += n
		tail = append([]docFact{facts[i]}, tail...)
	}
	out := joinFacts(append(keep, tail...))
	if len(out) > limit {
		out = strings.ToValidUTF8(out[:limit], "")
	}
	return out
}
