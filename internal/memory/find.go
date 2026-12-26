package memory

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/switches"
	"github.com/MelloB1989/karmax/internal/withheld"
	"go.uber.org/zap"
)

// Reading finds more than search ranks (KARMAX_MEMORY_FIND). Search ranks
// files, one place a file, and shows a long file by an excerpt: the note that
// answers is stored, and missing from what is shown. On top of what search
// returns, and without reordering it, a read adds:
//
//  1. NUMBERS: the findNumberNotes newest notes that name the number of a pull
//     request, issue, ticket, invoice or order the question names, in the
//     same repository or project when it names one;
//  2. WORK ITEM: the newest note of the work item of a note that was found;
//  3. SINGLE NOTES: the findSingleNotes best notes of any file, shown whole,
//     also from a file that is shown but whose excerpt cut that note off;
//
// within findTotalTokens, never a note that is shown already, each with the
// time it was said. Every one goes through the rules every result of the
// read goes through: what an asker may not read is never added. Unset, a
// read is what it was, byte for byte.

const (
	findNumberNotes = 2
	findItemNotes   = 2
	findSingleNotes = 5
	// findNoteTokens is the most one note may take; a longer one is cut.
	findNoteTokens = 250
	// findTotalTokens is the most all that a read adds may take: measured, the
	// numbers took 49 tokens and the five single notes 674.
	findTotalTokens = 1000
	// tokenChars is how many characters make a token, roughly.
	tokenChars = 4
)

// FindFromEnv reports whether KARMAX_MEMORY_FIND is on.
func FindFromEnv() bool {
	return switches.On("KARMAX_MEMORY_FIND")
}

// startFind starts the find index of a namespace held in GitLoom. Called with
// m.mu held.
func (m *Manager) startFind() {
	if m.find != nil || m.remote == nil || m.db == nil {
		return
	}
	f := newFinder(m.db, m.namespace, m.log)
	m.find = f
	m.remote.touched = f.touched
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-m.stopCh:
		case <-ctx.Done():
		}
		cancel()
	}()
	go f.run(ctx, m.remote)
}

// shownNotes is what a read shows already: each document's notes by factHash.
type shownNotes map[string]map[string]bool

func shownIn(rs []SearchResult) shownNotes {
	out := shownNotes{}
	for _, r := range rs {
		text, _, _ := strings.Cut(r.Entry.Content, relationMark)
		if out[r.Entry.ID] == nil {
			out[r.Entry.ID] = map[string]bool{}
		}
		for _, x := range splitFacts(text) {
			out[r.Entry.ID][factHash(x.text())] = true
		}
	}
	return out
}

func (s shownNotes) has(n *findNote) bool { return s[n.doc][n.fact] }

func (s shownNotes) add(n *findNote) {
	if s[n.doc] == nil {
		s[n.doc] = map[string]bool{}
	}
	s[n.doc][n.fact] = true
}

// findMore are the notes a read adds to results, in the order numbers, work
// item, single notes, within the limits; before any rule.
func (m *Manager) findMore(question string, results []SearchResult) []SearchResult {
	f := m.find
	if f == nil {
		return nil
	}
	f.mu.RLock()
	ready := f.ready
	f.mu.RUnlock()
	if !ready {
		return nil
	}
	shown := shownIn(results)
	// A note whose fact is queued to be replaced or removed is the old
	// version: it is not found while what replaces it is on its way.
	ob := m.remote.outboxed()
	going := map[string]map[string]bool{}
	skip := func(n *findNote) bool {
		if shown.has(n) {
			return true
		}
		if ob == nil {
			return false
		}
		g, ok := going[n.doc]
		if !ok {
			g = hashesOf(plainFacts(ob.removed(m.remote.local, n.doc)))
			going[n.doc] = g
		}
		return g[n.fact]
	}
	var picked []*findNote
	take := func(ns ...*findNote) {
		for _, n := range ns {
			if n != nil && !skip(n) {
				shown.add(n)
				picked = append(picked, n)
			}
		}
	}
	take(f.numbered(numRefs(question), findNumberNotes, skip)...)
	items := 0
	for _, r := range results {
		if items == findItemNotes {
			break
		}
		text, _, _ := strings.Cut(r.Entry.Content, relationMark)
		for _, x := range splitFacts(text) {
			if item := f.itemOf(r.Entry.ID, factHash(x.text())); item != "" {
				if n := f.ofItem(item, skip); n != nil {
					take(n)
					items++
				}
				break
			}
		}
	}
	take(f.best(findWords(question), findSingleNotes, skip)...)

	picked = f.stillHeld(picked)
	var out []SearchResult
	left := findTotalTokens * tokenChars
	for _, n := range picked {
		text := joinFacts([]docFact{{n.header, n.body}})
		if known, ok := m.remote.asKnown(n.doc, text, n.docUpdated); !ok || known != text {
			continue // forgotten or changed here since it was indexed
		}
		if len(text) > findNoteTokens*tokenChars {
			cut := findNoteTokens * tokenChars
			for cut > 0 && !utf8.RuneStart(text[cut]) {
				cut--
			}
			text = text[:cut] + "…"
		}
		if len(text) > left {
			continue
		}
		left -= len(text)
		said := n.said()
		out = append(out, SearchResult{
			Entry: MemoryEntry{ID: n.doc, Namespace: m.remote.cfg.Namespace, Role: RoleGitLoom, Content: withheld.Mask(text),
				CreatedAt: said, OccurredAt: said},
			Excerpt: withheld.Mask(text),
		})
	}
	return out
}

// withFound is out with the notes a read adds, after the same rules: others'
// how-tos kept from an asker, and the rule of who may read each fact.
func (m *Manager) withFound(ctx context.Context, q Query, who Asker, scopes Scoping, factsOn, closed bool, out Recalled) Recalled {
	if q.Exact || strings.TrimSpace(q.Text) == "" || q.SearchOpts.filtered() {
		return out
	}
	start := time.Now()
	question := asOperator(q.Text)
	more := m.findMore(question, out.Results)
	if len(more) == 0 {
		return out
	}
	var kept []string
	if closed {
		more, kept = m.withoutOthersHowtos(ctx, more, who)
	}
	if factsOn || scopes != ScopesOff {
		r, err := m.scoped(ctx, Query{Text: q.Text}, who, scopes, more, out.DegradedSince)
		if err != nil {
			m.log.Warn("memory: find: could not judge what a read adds; it adds nothing", zap.Error(err))
			return out
		}
		more = r.Results
		if scopes == ScopesShadow {
			r.Withheld = nil // shadow logs them and shows everything, as search does
		}
		kept = append(kept, r.Withheld...)
	}
	// Each note where its fit puts it among what was found, a note of a
	// document found in that document's place: the store ranks documents,
	// and a long one is found for words in any of its notes.
	texts := make([]string, 0, len(out.Results)+len(more))
	for _, r := range append(slices.Clone(out.Results), more...) {
		texts = append(texts, r.Entry.Content)
	}
	out.Results = capPerDoc(mergeByFit(fitOf(m.find, question, texts), out.Results, more))
	out.Withheld = append(out.Withheld, kept...)
	m.log.Debug("memory: find: added", zap.Int("notes", len(more)), zap.Duration("took", time.Since(start)))
	return out
}
