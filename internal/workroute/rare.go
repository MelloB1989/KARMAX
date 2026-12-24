package workroute

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// rarity says which words are rare in a pool of items: held by at most a
// fifth of them (one, in a pool under ten), and either a number or at least
// four letters long, so that "the" and "ok" never are.
type rarity struct {
	docs   []map[string]float64 // each item's words
	titles []map[string]float64 // each item's title
	people []map[string]bool    // each item's writers, by name
	in     map[string]int       // how many items hold a word
	wrote  map[string]int       // how many items a writer wrote in
	n      int
}

func newRarity(pool []pooled) rarity {
	r := rarity{in: map[string]int{}, wrote: map[string]int{}, n: len(pool)}
	for _, p := range pool {
		d, who := tokens(p.words()), map[string]bool{}
		for _, s := range append(slices.Clone(p.news), deref(p.first)...) {
			if name := strings.ToLower(strings.TrimSpace(s.from)); name != "" {
				who[name] = true
			}
		}
		for w := range d {
			r.in[w]++
		}
		for name := range who {
			r.wrote[name]++
		}
		r.docs, r.titles, r.people = append(r.docs, d), append(r.titles, tokens(p.it.Title)), append(r.people, who)
	}
	return r
}

func deref(s *said) []said {
	if s == nil {
		return nil
	}
	return []said{*s}
}

func (r rarity) rare(w string) bool {
	return r.in[w] > 0 && r.in[w] <= max(1, r.n/5) && (utf8.RuneCountInString(w) >= 4 || isNumber(w))
}

func isNumber(w string) bool {
	return w != "" && strings.IndexFunc(w, func(c rune) bool { return !unicode.IsDigit(c) }) < 0
}

// shared are the rare words of q that item i holds, sorted.
func (r rarity) shared(q map[string]float64, i int) (out []string) {
	for _, w := range sorted(q) {
		if r.docs[i][w] > 0 && r.rare(w) {
			out = append(out, w)
		}
	}
	return out
}

// names: q names item i's number (a number only it holds), a rare word of
// its title, or a person who wrote in it and in no other item of the pool.
func (r rarity) names(q map[string]float64, i int) bool {
	for w := range q {
		if r.rare(w) && (r.titles[i][w] > 0 || isNumber(w) && r.docs[i][w] > 0 && r.in[w] == 1) {
			return true
		}
	}
	for name := range r.people[i] {
		if r.wrote[name] != 1 {
			continue
		}
		for _, part := range strings.FieldsFunc(name, notWord) {
			if utf8.RuneCountInString(part) >= 3 && q[part] > 0 {
				return true
			}
		}
	}
	return false
}

func notWord(c rune) bool { return !unicode.IsLetter(c) && !unicode.IsNumber(c) && !unicode.IsMark(c) }
