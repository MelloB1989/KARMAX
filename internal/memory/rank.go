package memory

import (
	"cmp"
	"math"
	"slices"
	"strings"
)

// fit weighs how well a text answers a question by BM25 over its words, as
// the find index does: a word counts by how rare it is in memory, and a word
// memory does not hold, or holds in more than half its notes in a large
// store, does not count. A text answers only if it holds at least a third of
// the words that count. One fit is made per question; its numbers are those
// of the find index when there is one, else those of the texts it is made
// from.
type fit struct {
	idf  map[string]float64 // the words that count
	avg  float64            // the mean length of a note, in words
	need int                // how many of them a text must hold
	// docs is the best fit of each document of the find index the words
	// were counted in, nil for none: a stored document is weighed by all
	// the notes it holds, not by the part of it a search shows.
	docs map[string][2]float64
}

// docFits is the best fit of a note of each document of f that holds enough
// of ft's words, from the index's counts: a pass over the notes that hold
// them, as finder.best makes. f is read-locked.
func docFits(f *finder, ft *fit) map[string][2]float64 {
	type sum struct {
		held, bm25 float64
		hits       int
	}
	by := map[*findNote]*sum{}
	for w, idf := range ft.idf {
		for x, c := range f.post[w] {
			s := by[x]
			if s == nil {
				s = &sum{}
				by[x] = s
			}
			tf := float64(c)
			s.bm25 += idf * tf * (bm25K1 + 1) / (tf + bm25K1*(1-bm25B+bm25B*float64(x.length)/ft.avg))
			s.held += idf
			s.hits++
		}
	}
	out := map[string][2]float64{}
	for x, s := range by {
		if top := out[x.doc]; s.hits >= ft.need && (s.held > top[0] || s.held == top[0] && s.bm25 > top[1]) {
			out[x.doc] = [2]float64{s.held, s.bm25}
		}
	}
	return out
}

// newFit is a fit for the question's words from the counts of a set of
// notes: all of them, avg words each, df[w] of them holding w.
func newFit(words []string, all, avg float64, df func(string) int) *fit {
	ft := &fit{idf: map[string]float64{}, avg: max(avg, 1)}
	for _, w := range slices.Compact(slices.Sorted(slices.Values(words))) {
		if p := float64(df(w)); p > 0 && (all < findCommonFrom || p <= all/2) {
			ft.idf[w] = math.Log(1 + (all-p+0.5)/(p+0.5))
		}
	}
	ft.need = max(1, (len(ft.idf)+2)/3)
	return ft
}

// fitOf is a fit from the find index, or from texts when there is none or it
// is not filled yet.
func fitOf(f *finder, question string, texts []string) *fit {
	words := findWords(question)
	df, total, all := map[string]int{}, 0, 0
	if f != nil {
		f.mu.RLock()
		defer f.mu.RUnlock()
		if f.ready && len(f.notes) > 0 {
			// A word the index does not hold yet may be in what is on its
			// way: it is as rare as the texts say.
			ft := newFit(words, float64(len(f.notes)), float64(f.total)/float64(len(f.notes)), func(w string) int {
				if n := len(f.post[w]); n > 0 {
					return n
				}
				return dfIn(texts, w)
			})
			ft.docs = docFits(f, ft)
			return ft
		}
	}
	for _, t := range texts {
		for _, x := range splitFacts(t) {
			ws := findWords(x.text())
			total += len(ws)
			all++
			for _, w := range slices.Compact(slices.Sorted(slices.Values(ws))) {
				df[w]++
			}
		}
	}
	if all == 0 {
		all = 1
	}
	return newFit(words, float64(all), float64(total)/float64(all), func(w string) int { return df[w] })
}

// dfIn is how many notes of texts hold w.
func dfIn(texts []string, w string) int {
	n := 0
	for _, t := range texts {
		for _, x := range splitFacts(t) {
			n += b2i(slices.Contains(findWords(x.text()), w))
		}
	}
	return n
}

// note is the BM25 of one note's text, and whether it holds enough of the
// words to answer at all.
func (ft *fit) note(text string) (float64, bool) {
	score, _, ok := ft.weigh(text)
	return score, ok
}

// weigh is a text's BM25, the weight of the words it holds (the sum of their
// idf, which a note's length does not change), and whether it holds enough
// of them to answer.
func (ft *fit) weigh(text string) (bm25, held float64, ok bool) {
	if len(ft.idf) == 0 {
		return 0, 0, false
	}
	ws := findWords(text)
	tf := map[string]int{}
	for _, w := range ws {
		if _, ok := ft.idf[w]; ok {
			tf[w]++
		}
	}
	for w, c := range tf {
		x := float64(c)
		bm25 += ft.idf[w] * x * (bm25K1 + 1) / (x + bm25K1*(1-bm25B+bm25B*float64(len(ws))/ft.avg))
		held += ft.idf[w]
	}
	return bm25, held, len(tf) >= ft.need
}

// best is how well a result's best note answers: by the weight of the words
// it holds, then by its BM25. A result is ranked by the note in it that
// answers, not by all of it, so a long document is no worse, and no better,
// than one note of it; and a short note no better than a long one that holds
// the same words. A stored document the find index holds is weighed by all
// its notes there: a search shows only its first part.
func (ft *fit) best(r SearchResult) [2]float64 {
	text, _, _ := strings.Cut(r.Entry.Content, relationMark)
	var top [2]float64
	weigh := func(t string) {
		if bm25, held, ok := ft.weigh(t); ok && (held > top[0] || held == top[0] && bm25 > top[1]) {
			top = [2]float64{held, bm25}
		}
	}
	for _, x := range splitFacts(text) {
		weigh(x.text())
	}
	if ft.docs != nil && !strings.HasPrefix(r.Entry.ID, outboxID) {
		doc, _, _ := strings.Cut(r.Entry.ID, "#")
		if d, ok := ft.docs[doc]; ok && (d[0] > top[0] || d[0] == top[0] && d[1] > top[1]) {
			top = d
		}
	}
	return top
}

// rrfK damps a rank in reciprocal rank fusion, as is usual.
const rrfK = 60

// mergeByFit puts more, ranked by fit, among ranked, which keeps its own
// order: the store's ranking, or one already merged. Each result has two
// ranks, its place in ranked and its place by fit among all of them, and
// they are fused (reciprocal rank fusion, which needs no common scale). A
// result of more was not ranked by the store at all; it is taken to be
// where the store would have put it by its fit: below each result that fits
// as well. So a note that answers comes before results that answer less, and
// a result of the store's stays ahead of a note that answers no better.
func mergeByFit(ft *fit, ranked, more []SearchResult) []SearchResult {
	if len(more) == 0 {
		return ranked
	}
	type cand struct {
		r      SearchResult
		fit    [2]float64 // held, bm25
		at     int        // place in ranked; -1 for more
		leads  bool       // a note of more in the place of its stored document
		byFit  int
		scored float64
	}
	cs := make([]*cand, 0, len(ranked)+len(more))
	for i, r := range ranked {
		cs = append(cs, &cand{r: r, fit: ft.best(r), at: i})
	}
	place := map[string]int{} // a stored document's place in ranked
	for i, r := range ranked {
		if _, ok := place[r.Entry.ID]; !ok {
			place[r.Entry.ID] = i
		}
	}
	for _, r := range more {
		c := &cand{r: r, fit: ft.best(r), at: -1}
		// A note of a stored document that answers as well as the document
		// takes its place: it is the part of it that answers.
		if i, ok := place[r.Entry.ID]; ok && c.fit[0] >= cs[i].fit[0] {
			c.at, c.leads = i, true
		}
		cs = append(cs, c)
	}
	// By the weight of the words held. Of equal weight the store's results
	// come first, in its order: it ranks by more than the words (meaning,
	// links), and what is on its way is no better for being new. What is on
	// its way then comes by BM25, the newest first.
	order := slices.Clone(cs)
	slices.SortStableFunc(order, func(a, b *cand) int {
		if c := cmpFloat64(b.fit[0], a.fit[0]); c != 0 {
			return c
		}
		if c := cmp.Compare(b2i(a.leads), b2i(b.leads)); a.at == b.at && c != 0 {
			return -c
		}
		if c := cmp.Compare(b2i(b.at >= 0 && !b.leads), b2i(a.at >= 0 && !a.leads)); c != 0 || a.at >= 0 && !a.leads {
			return c
		}
		return cmp.Or(cmpFloat64(b.fit[1], a.fit[1]), byNewest(a.r.Entry, b.r.Entry))
	})
	for i, c := range order {
		c.byFit = i
		if c.fit[0] == 0 {
			c.byFit = len(order) // no fit: last by fit
		}
	}
	for _, c := range cs {
		at := c.at
		if at < 0 { // below every result of the store's that fits as well
			at = 0
			for _, x := range cs[:len(ranked)] {
				at += b2i(x.fit[0] >= c.fit[0])
			}
		}
		c.scored = 1/float64(rrfK+at) + 1/float64(rrfK+c.byFit)
	}
	out := make([]SearchResult, 0, len(cs))
	extra := cs[len(ranked):]
	slices.SortStableFunc(extra, func(a, b *cand) int {
		return cmp.Or(cmpFloat64(b.scored, a.scored), byNewest(a.r.Entry, b.r.Entry))
	})
	next := 0
	for i, c := range cs[:len(ranked)] {
		for next < len(extra) && (extra[next].scored > c.scored || extra[next].leads && extra[next].at == i && extra[next].scored >= c.scored) {
			out = append(out, extra[next].r)
			next++
		}
		out = append(out, c.r)
	}
	for ; next < len(extra); next++ {
		out = append(out, extra[next].r)
	}
	return out
}

func cmpFloat64(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// docNotesCap is how many results one document may take in a read: a long
// document holds many notes that share a question's words, and would push
// out every other document. Its first results stay, so a document that is
// about the question keeps its place.
const docNotesCap = 3

// capPerDoc keeps the first docNotesCap results of each document.
func capPerDoc(rs []SearchResult) []SearchResult {
	n := map[string]int{}
	out := rs[:0:0]
	for _, r := range rs {
		doc, _, _ := strings.Cut(r.Entry.ID, "#")
		if n[doc]++; doc != "" && n[doc] > docNotesCap {
			continue
		}
		out = append(out, r)
	}
	return out
}
