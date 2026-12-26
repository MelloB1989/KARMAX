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
// themselves or anybody else. Nothing unless KARMAX_MEMORY_PEOPLE_DIRS is on.
func (r Reader) PersonPages(ctx context.Context, text string) []SearchResult {
	m, who := r.m, r.who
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
	for _, id := range peopleNamedIn(text, p.reg.Names(), p.reg.Aliases()) {
		add(p.reg.Known(id))
	}
	var paths []string
	for _, slug := range slugs {
		paths = append(paths, PersonPath(slug, PartProfile))
		if who.Operator {
			paths = append(paths, PersonPath(slug, PartRules))
		}
	}
	return r.pages(ctx, paths)
}

// pages reads documents of people's folders as a reader may see them: the
// rules every list goes through (listed: audience, boundary, others' how-tos,
// the facts' own rules and their marks), each fact by itself, and that with
// the strict rule for anybody but the operator, whatever KARMAX_MEMORY_SCOPES
// says, since a page is put before a turn unasked. A rules.md is the
// operator's alone. What is withheld is gone before a page is cut to size, so
// neither its size nor what is left shows it.
func (r Reader) pages(ctx context.Context, paths []string) []SearchResult {
	paths = slices.DeleteFunc(slices.Clone(paths), func(p string) bool {
		return isRulesPath(p) && !r.who.Operator
	})
	if len(paths) == 0 {
		return nil
	}
	strict := r
	if !r.who.Operator {
		strict.who.Strict = true
	}
	kept, err := strict.listed(ctx, "people pages", func() ([]MemoryEntry, error) {
		var out []MemoryEntry
		for _, path := range paths {
			e, err := r.m.load(ctx, path)
			if err != nil {
				r.m.log.Debug("memory: could not read a person's page", zap.String("path", path), zap.Error(err))
				continue
			}
			if e != nil && strings.TrimSpace(e.Content) != "" {
				out = append(out, *e)
			}
		}
		return out, nil
	})
	if err != nil {
		r.m.log.Warn("memory: could not check who may see a person's pages", zap.Error(err))
		return nil
	}
	var out []SearchResult
	for _, e := range kept {
		limit := profileCap
		if isRulesPath(e.ID) {
			if !r.who.Operator {
				continue
			}
			limit = rulesCap
		}
		if e.Content = capSections(WithoutFactMeta(e.Content), limit); strings.TrimSpace(e.Content) != "" {
			out = append(out, SearchResult{Entry: e, Score: 1})
		}
	}
	return out
}

// A rules.md holds the operator's own rules about a person: they alone read it,
// by every way and whatever KARMAX_MEMORY_SCOPES says.

// isRulesPath reports a rules.md, or a section of one.
func isRulesPath(path string) bool {
	_, part, _ := PersonOfPath(path)
	return part == PartRules
}

// isRule reports a memory of a rules.md, stored or on its way there.
func isRule(e MemoryEntry) bool { return isRulesPath(e.ID) || isRulesPath(e.path) }

// rulesClosed reports an asker who may not read rules there may be, so that
// what cannot be told apart is not for them.
func (m *Manager) rulesClosed(who Asker) bool {
	p := m.peopleDirs()
	return !who.Operator && p != nil && p.mode == PeopleDirsOn
}

// withoutRules are the results without the operator's rules, also where a
// result quotes one as a related memory.
func withoutRules(found []SearchResult, who Asker) []SearchResult {
	if who.Operator {
		return found
	}
	var out []SearchResult
	for _, r := range found {
		if isRule(r.Entry) {
			continue
		}
		text, more, ok := strings.Cut(r.Entry.Content, relationMark)
		if quotes := strings.Split(more, relationMark); ok && slices.ContainsFunc(r.related, isRulesPath) {
			var kept, of []string
			for i, q := range quotes {
				if len(quotes) == len(r.related) && !isRulesPath(r.related[i]) {
					kept, of = append(kept, q), append(of, r.related[i])
				}
			}
			r.set(text, strings.Join(kept, relationMark), len(kept) > 0)
			r.related = of
		}
		out = append(out, r)
	}
	return out
}

// peopleNamedIn is everybody text names by a whole name or alias that is theirs
// alone, in the order first named. A name two people go by names neither, nor
// does a bare first name that somebody else has too, unless it is an alias only
// one was given and no longer name known starts there: "Omar" may be given to
// Omar Haddad, and "Omar Khan" is still not him.
func peopleNamedIn(text string, names, aliases map[string][]string) []string {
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
		i := strings.Index(folded, " "+key+" ")
		if i >= 0 && firstNameOfOthers(names, key, ids[0]) {
			if _, ok := givenAlias(names, aliases, key); !ok {
				continue
			}
			i = standsAlone(folded, key, names)
		}
		if i >= 0 {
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

// standsAlone is where key is first in a folded text without being the start of
// a longer name known, or -1.
func standsAlone(folded, key string, names map[string][]string) int {
	for from := 0; ; {
		i := strings.Index(folded[from:], " "+key+" ")
		if i < 0 {
			return -1
		}
		i += from
		longer := false
		for k := range names {
			longer = longer || strings.HasPrefix(k, key+" ") && strings.HasPrefix(folded[i+1:], k+" ")
		}
		if !longer {
			return i
		}
		from = i + 1
	}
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
