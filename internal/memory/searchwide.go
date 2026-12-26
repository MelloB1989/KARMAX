package memory

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/switches"
)

// SearchWideFromEnv reports whether KARMAX_MEMORY_SEARCH_WIDE is on.
func SearchWideFromEnv() bool { return switches.On("KARMAX_MEMORY_SEARCH_WIDE") }

const (
	gapMark = "…"
	// headChars is the most a heading takes of a cut text.
	headChars = 120
	// before is how many words a cut sentence keeps before the first it was
	// chosen for.
	wordsBefore = 6
)

// leadRe are the marks a text starts with, as "[as of 5m ago; ...]" and
// "[fact][project]": they are about all of it.
var leadRe = regexp.MustCompile(`^\s*(\[[^\]\n]*\]\s*)+`)

// shownUnit is what a cut text shows whole or not at all, unless it is too long
// for all the room there is.
type shownUnit struct {
	text   string
	score  float64
	framed bool // its beginning says how to read the rest
}

type shownPara struct {
	head  string
	units []shownUnit
	score float64
	first bool // the newest about the matter, for a question about now
}

// ShownFor is a memory's text on one line in at most `most` bytes, and whether
// anything was left out. A text that fits is shown as it is. Of a longer one
// are chosen the sentences with the words, names and numbers of the question,
// each paragraph with its heading; for a question about now the newest
// paragraph about the matter goes before all others. They stand in the order of
// the text, with "…" where something is left out.
func ShownFor(id, text, question string, most int) (shown string, cut bool) {
	if all := strings.TrimSpace(strings.ReplaceAll(text, "\n", " ")); len(all) <= most {
		return all, false
	}
	if IsFactPath(id) { // begins with its answer, and its lines qualify each other
		return cutWords(oneSpaced(text), most, nil), true
	}
	lead := leadRe.FindString(text)
	own, related, _ := strings.Cut(text[len(lead):], relationMark)
	if lead = oneSpaced(lead); len(lead) > most/2 {
		lead = cutWords(lead, most/2, nil)
	}
	words := questionWords(question)
	paras := parasOf(own, question, words)
	picked := make([]map[int]string, len(paras))
	for i := range picked {
		picked[i] = map[int]string{}
	}
	render := func(more string) string { return renderShown(lead, paras, picked, more) }
	any, size := false, 0
	take := func(p, u int) {
		if _, ok := picked[p][u]; ok {
			return
		}
		x := paras[p].units[u]
		// At most the two marks beside it go when it comes in.
		if any && size+len(x.text)-2*len(gapMark) > most {
			return
		}
		picked[p][u] = x.text
		if n := len(render("")); n <= most {
			any, size = true, n
			return
		}
		delete(picked[p], u)
		if any {
			return
		}
		picked[p][u] = gapMark
		// Both ends of a cut sentence may get a mark.
		room := most - len(render("")) - 2*len(gapMark)
		if x.framed {
			picked[p][u] = cutWords(x.text, room, nil)
		} else {
			picked[p][u] = cutWords(x.text, room, words)
		}
		any, size = true, len(render(""))
	}
	order := make([]int, len(paras))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		if x, y := paras[a], paras[b]; x.first != y.first {
			return map[bool]int{true: -1, false: 1}[x.first]
		} else {
			return cmp.Compare(y.score, x.score)
		}
	})
	for _, p := range order {
		best := make([]int, len(paras[p].units))
		for i := range best {
			best[i] = i
		}
		slices.SortStableFunc(best, func(a, b int) int { return cmp.Compare(paras[p].units[b].score, paras[p].units[a].score) })
		for _, u := range best {
			// A paragraph chosen for its heading alone shows how it begins.
			if paras[p].first || paras[p].units[u].score > 0 || paras[p].score > 0 && len(picked[p]) == 0 {
				take(p, u)
			}
		}
	}
	// What room is left goes to the rest of the chosen paragraphs, or when the
	// text has nothing of the question, to how it begins.
	for p := range paras {
		if !any || len(picked[p]) > 0 {
			for u := range paras[p].units {
				take(p, u)
			}
		}
	}
	if related = oneSpaced(related); related != "" && len(render(related)) <= most {
		return render(related), true
	}
	if related != "" {
		return render(gapMark), true
	}
	return render(""), true
}

// renderShown puts what was picked in the order of the text.
func renderShown(lead string, paras []shownPara, picked []map[int]string, related string) string {
	var out []string
	gap := func() {
		if len(out) > 0 && out[len(out)-1] == gapMark {
			return
		}
		out = append(out, gapMark)
	}
	if lead != "" {
		out = append(out, lead)
	}
	for p, x := range paras {
		if len(picked[p]) == 0 {
			gap()
			continue
		}
		if x.head != "" {
			out = append(out, x.head)
		}
		for u := range x.units {
			if t, ok := picked[p][u]; ok {
				out = append(out, t)
			} else {
				gap()
			}
		}
	}
	switch related {
	case "":
	case gapMark:
		gap()
	default:
		out = append(out, "↳ "+related)
	}
	s := strings.Join(out, " ")
	return strings.ReplaceAll(s, gapMark+" "+gapMark, gapMark)
}

// parasOf are the paragraphs of a text and what each says of the question. A
// word the text repeats tells its sentences apart less.
func parasOf(text, question string, words []string) []shownPara {
	facts := splitFacts(text)
	paras := make([]shownPara, len(facts))
	notes := make([]*findNote, len(facts))
	refs := numRefs(question)
	var in []map[string]int // the words of each unit, in turn
	df := map[string]float64{}
	loc := OperatorLocation()
	for i, x := range facts {
		p := &paras[i]
		if x.header != "" && x.body != "" {
			p.head = "## " + x.header
			if len(p.head) > headChars {
				p.head = cutWords(p.head, headChars, nil)
			}
		}
		body := x.text()
		over := isPast(x)
		if over { // the mark is about every sentence
			if mark, rest, ok := strings.Cut(body, ": "); ok {
				p.head, body = strings.TrimSpace(p.head+" "+mark+":"), rest
			}
		}
		p.units = unitsOf(body)
		over = over || len(p.units) > 0 && !slices.ContainsFunc(p.units, func(u shownUnit) bool { return !u.framed })
		for _, u := range p.units {
			c := tallyWords(u.text)
			in = append(in, c)
			for _, w := range words {
				if hasTopic([]string{w}, c) {
					df[w]++
				}
			}
		}
		n := &findNote{header: x.header, body: x.body, seq: i, headerDay: headerDay(x.header, loc), words: tallyWords(x.text()), refs: numRefs(x.text())}
		if !over {
			notes[i] = n
		}
	}
	weigh := func(c map[string]int, text string) (score float64) {
		for _, w := range words {
			if hasTopic([]string{w}, c) {
				score += 1 / max(df[w], 1)
			}
		}
		if len(refs) > 0 && slices.ContainsFunc(numRefs(text), func(n numRef) bool {
			return slices.ContainsFunc(refs, func(q numRef) bool { return sameThing(q, bareScope(n), text) })
		}) {
			score += 2
		}
		return score
	}
	k := 0
	for i, x := range facts {
		p := &paras[i]
		all := tallyWords(x.header + " " + x.body)
		for u := range p.units {
			p.units[u].score = weigh(in[k], p.units[u].text)
			k++
		}
		if p.score = weigh(all, x.header+" "+x.body); notes[i] == nil {
			p.score /= 2
		}
	}
	if topic := topicWords(question); asksNow(question) && len(topic) > 0 {
		held := slices.DeleteFunc(slices.Clone(notes), func(n *findNote) bool { return n == nil })
		if newest := newestAbout(held, question, topic, bareScope); len(newest) > 0 {
			paras[newest[0].n.seq].first = true
		}
	}
	return paras
}

// bareScope is a number without a word beside it that is no scope for sure.
func bareScope(r numRef) numRef {
	if r.kind != "" && r.kind != "key" && !strings.Contains(r.scope, "/") {
		r.scope = ""
	}
	return r
}

func tallyWords(text string) map[string]int {
	c := map[string]int{}
	for _, w := range findWords(text) {
		c[w]++
	}
	return c
}

// questionWords are the words a text is looked through for.
func questionWords(question string) []string {
	words := topicWords(question)
	if len(words) == 0 {
		words = findWords(question)
	}
	for _, r := range numRefs(question) {
		words = append(words, r.num)
	}
	return slices.Compact(slices.Sorted(slices.Values(words)))
}

// unitsOf are the sentences of a paragraph. Those that only hold together stay
// one: "No. 412", "3. Nov", "She is in Goa. Not any more.", and an outdated
// sentence with what is so now (see earlier).
func unitsOf(body string) []shownUnit {
	var out []shownUnit
	for _, line := range strings.Split(body, "\n") {
		if line = oneSpaced(line); line == "" {
			continue
		}
		if strings.HasPrefix(line, earlierUntil) {
			out = append(out, shownUnit{text: line, framed: true})
			continue
		}
		start := len(out)
		for _, s := range Sentences(line) {
			if n := len(out); n > start {
				a, b := strings.Fields(out[n-1].text), strings.Fields(s)
				if last := a[len(a)-1]; keepTogether(last, b[0]) || abbreviated(last) {
					out[n-1].text += " " + s
					continue
				}
			}
			out = append(out, shownUnit{text: s})
		}
	}
	return out
}

var abbreviations = map[string]bool{"no.": true, "nr.": true, "dr.": true, "mr.": true, "mrs.": true, "ms.": true, "prof.": true,
	"st.": true, "rs.": true, "vs.": true, "approx.": true, "ca.": true, "e.g.": true, "i.e.": true, "etc.": true}

func abbreviated(word string) bool {
	w := strings.TrimLeft(word, `("'`)
	return abbreviations[strings.ToLower(w)] || strings.HasSuffix(w, ".") && utf8.RuneCountInString(w) == 2 && unicode.IsUpper([]rune(w)[0])
}

var (
	negations  = regexp.MustCompile(`(?i)^(not|no|never|nor|neither|without|cannot|nahi|nahin|nhi|mat)$|n['’]t$`)
	monthWord  = regexp.MustCompile(`(?i)^` + monthNames + `$`)
	numberUnit = regexp.MustCompile(`(?i)^(lakhs?|crores?|thousand|hundred|million|billion|percent|%|k|am|pm|rs|inr|usd|eur|gbp|[$€£₹]|kg|km|hours?|days?|weeks?|months?|years?|o'clock)$`)
)

// keepTogether reports two words no cut goes between: a number or a date of several
// words, and a "not" with the words on both sides of it.
func keepTogether(a, b string) bool {
	trim := func(w string) string { return strings.Trim(w, `.,;:!?()[]"“”*_`) }
	a, b = trim(a), trim(b)
	if negations.MatchString(a) || negations.MatchString(b) {
		return true
	}
	digit := func(w string) bool { return strings.ContainsFunc(w, unicode.IsDigit) }
	part := func(w string) bool { return digit(w) || monthWord.MatchString(w) || numberUnit.MatchString(w) }
	return (digit(a) || digit(b)) && part(a) && part(b)
}

// cutWords is the stretch of a text, in at most n bytes, that holds the most of
// words; of equal ones, and without words, the first. It is cut between words
// only, and never where keepTogether says no, and "…" stands where it is cut.
func cutWords(text string, n int, words []string) string {
	if len(text) <= n {
		return text
	}
	w := strings.Fields(text)
	starts := []int{0}
	hit := make([]string, len(w)) // the word of the question it is
	for i := range w {
		for _, q := range words {
			if hasTopic([]string{q}, tallyWords(w[i])) || strings.Trim(w[i], "#.,;:!?()") == q {
				hit[i] = q
				s := max(0, i-wordsBefore)
				for s > 0 && keepTogether(w[s-1], w[s]) {
					s--
				}
				if s != starts[len(starts)-1] {
					starts = append(starts, s)
				}
				break
			}
		}
	}
	best, most := "", -1
	for _, s := range starts {
		room := n - len(gapMark)
		if s > 0 {
			room -= len(gapMark) + 1
		}
		end, size := s, 0
		for end < len(w) && size+len(w[end]) <= room {
			size += len(w[end]) + 1
			end++
		}
		for end > s && end < len(w) && keepTogether(w[end-1], w[end]) {
			end--
		}
		found := map[string]bool{}
		for i := s; i < end; i++ {
			if hit[i] != "" {
				found[hit[i]] = true
			}
		}
		if end == s || len(found) <= most {
			continue
		}
		best, most = strings.Join(w[s:end], " "), len(found)
		if s > 0 {
			best = gapMark + " " + best
		}
		if end < len(w) {
			best += gapMark
		}
	}
	if best != "" {
		return best
	}
	return cutLongWord(w[0], n)
}

// cutLongWord cuts one word longer than all the room, such as an address, but
// not inside a number in it.
func cutLongWord(word string, n int) string {
	n -= len(gapMark)
	if len(word) <= n {
		return word + gapMark
	}
	number := func(c byte) bool { return c >= '0' && c <= '9' || strings.IndexByte(".,-/:", c) >= 0 }
	for n > 0 && (!utf8.RuneStart(word[n]) || number(word[n]) && number(word[n-1])) {
		n--
	}
	return word[:max(n, 0)] + gapMark
}
