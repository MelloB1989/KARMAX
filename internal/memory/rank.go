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
			return newFit(words, float64(len(f.notes)), float64(f.total)/float64(len(f.notes)), func(w string) int {
				if n := len(f.post[w]); n > 0 {
					return n
				}
				return dfIn(texts, w)
			})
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
// the same words.
func (ft *fit) best(r SearchResult) [2]float64 {
	text, _, _ := strings.Cut(r.Entry.Content, relationMark)
	var top [2]float64
	for _, x := range splitFacts(text) {
		if bm25, held, ok := ft.weigh(x.text()); ok && (held > top[0] || held == top[0] && bm25 > top[1]) {
			top = [2]float64{held, bm25}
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
		byFit  int
		scored float64
	}
	cs := make([]*cand, 0, len(ranked)+len(more))
	for i, r := range ranked {
		cs = append(cs, &cand{r: r, fit: ft.best(r), at: i})
	}
	for _, r := range more {
		cs = append(cs, &cand{r: r, fit: ft.best(r), at: -1})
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
		if c := cmp.Compare(b2i(b.at >= 0), b2i(a.at >= 0)); c != 0 || a.at >= 0 {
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
	for _, c := range cs[:len(ranked)] {
		for next < len(extra) && extra[next].scored > c.scored {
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
