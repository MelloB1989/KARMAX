package memmerge

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

// Candidates for a merge are found by calculation: notes that share rare words
// are compared, and those alike enough, with nothing that speaks against it,
// make a group. A model only judges the groups.

const (
	// alike is how much of their words two notes share (Jaccard) to be asked
	// about, and alikeSubject the same for two of one subject.
	alike, alikeSubject = 0.6, 0.45
	// within is the share of the shorter note's words that the longer one has,
	// for two of one subject.
	within = 0.9
	// maxGroup is the most notes in one group.
	maxGroup = 12
	// rareWords is how many of a note's rarest words it is looked up by.
	rareWords = 8
	// commonWord is how many notes may share a word and still all be compared;
	// of more, each is compared with its nearNeighbours in the order of their
	// words, which keeps the whole near linear.
	commonWord, nearNeighbours = 40, 10
)

var (
	tagPrefix = regexp.MustCompile(`^\s*(\[[a-z_]+\]\s*)+`)
	isoDate   = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
	wordRe    = regexp.MustCompile(`[₹$€£]?[\p{L}\p{M}\p{N}@#][\p{L}\p{M}\p{N}@#&_/:.,'’+-]*%?`)
	sentence  = regexp.MustCompile(`[.!?:;\n]["')\]]*\s*$|^\s*$`)
)

func wordSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

var (
	stopWords = wordSet(`a an the and or of to in on at for with by from is are was were be been has have had it its this that these those as
		he she they his her their them him i we you my our your who which what when where will would can could should may might do does did so than then there here also about into over under up out if but`)
	negations = wordSet(`not no never none without cannot nor nahi nahin neither nothing nobody`)
	// states are words by which a note says how a thing stands.
	states = wordSet(`cancelled canceled dropped rejected declined refused stopped paused ended resumed started accepted approved confirmed
		done completed finished pending open closed merged failed passed enabled disabled paid unpaid sent received won lost hired fired joined left
		increased decreased before after buy sell bought sold`)
	units = wordSet(`k m b lakh lakhs lac crore crores cr million billion thousand percent usd inr eur gbp rs rupees dollars euros
		am pm hours hour minutes days day weeks week months month years year kg km gb mb tb`)
	numberWords = map[string]string{"two": "2", "three": "3", "four": "4", "five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9",
		"ten": "10", "eleven": "11", "twelve": "12", "fifteen": "15", "twenty": "20", "thirty": "30", "fifty": "50", "hundred": "100"}
	months   = strings.Fields("january february march april may june july august september october november december")
	weekdays = strings.Fields("monday tuesday wednesday thursday friday saturday sunday")
	// relative days mean another day in each note that says them.
	relative = wordSet(`today tomorrow yesterday tonight aaj kal`)
)

// features are what a note says that a merge may neither mix up nor lose.
type features struct {
	words                              map[string]bool
	numbers, dates, names, states, neg map[string]bool
	relative                           bool
	said                               []string // see content
}

// lexicon is how words are written across all notes, by which a name is told
// from a word that only begins a sentence. subjects are the words notes are
// filed under: a project's name counts as one in small letters too.
type lexicon struct {
	lower, inside map[string]int
	subjects      map[string]bool
}

type token struct {
	raw, low string
	starts   bool // a sentence
}

func tokens(text string) []token {
	_, text = stampOf(tagPrefix.ReplaceAllString(text, ""))
	text = isoDate.ReplaceAllStringFunc(text, func(d string) string {
		p := strings.Split(d, "-")
		m, _ := strconv.Atoi(p[1])
		day, _ := strconv.Atoi(p[2])
		if m < 1 || m > 12 {
			return d
		}
		return " " + months[m-1] + " " + strconv.Itoa(day) + " " + p[0] + " "
	})
	var out []token
	for _, at := range wordRe.FindAllStringIndex(text, -1) {
		raw := strings.TrimRight(text[at[0]:at[1]], ".,:/-'’+&_")
		for _, own := range []string{"'s", "’s"} {
			raw = strings.TrimSuffix(raw, own)
		}
		if raw != "" {
			out = append(out, token{raw, strings.ToLower(raw), sentence.MatchString(text[:at[0]][max(0, at[0]-6):])})
		}
	}
	return out
}

func newLexicon(entries []store.StoredMemoryEntry) lexicon {
	l := lexicon{map[string]int{}, map[string]int{}, map[string]bool{}}
	for _, e := range entries {
		if strings.Contains(e.ID, "/") {
			key := subjectKey(e)
			l.subjects[key[strings.LastIndexByte(key, '/')+1:]] = true
		}
		for _, t := range tokens(e.Content) {
			switch first := []rune(t.raw)[0]; {
			case unicode.IsLower(first):
				l.lower[t.low]++
			case unicode.IsUpper(first) && !t.starts:
				l.inside[t.low]++
			}
		}
	}
	return l
}

// isName reports a word that names somebody or something: also in small letters
// when most notes write it with a capital.
func (l lexicon) isName(t token) bool {
	if stopWords[t.low] || negations[t.low] {
		return false
	}
	if l.subjects[t.low] {
		return true
	}
	if first := []rune(t.raw)[0]; unicode.IsUpper(first) {
		return !t.starts || l.inside[t.low] > 0 || l.lower[t.low] == 0
	}
	return l.inside[t.low] > 0 && l.inside[t.low] >= l.lower[t.low]
}

func (l lexicon) features(text string) features {
	f := features{map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, false, nil}
	ts := tokens(text)
	f.said = content(ts)
	for i, t := range ts {
		w := t.low
		if !stopWords[w] {
			f.words[w] = true
		}
		numeric := strings.ContainsFunc(w, unicode.IsDigit)
		switch day := dateWord(t, ts, i); {
		case relative[w] || (w == "next" || w == "last" || w == "this") && i+1 < len(ts) && (units[ts[i+1].low] || dateWord(ts[i+1], ts, i+1) != ""):
			f.relative = true
		case day != "":
			f.dates[day] = true
		case numeric:
			n := number(w)
			if i+1 < len(ts) && units[ts[i+1].low] && !strings.ContainsFunc(n, unicode.IsLetter) {
				n += ts[i+1].low
			}
			f.numbers[n] = true
		case numberWords[w] != "":
			f.numbers[numberWords[w]] = true
		case negations[w] || strings.HasSuffix(w, "n't") || strings.HasSuffix(w, "n’t"):
			f.neg["not"] = true
		case states[w]:
			f.states[w] = true
		case strings.ContainsAny(w, "@/_#.") || !latin(w) || l.isName(t):
			f.names[w] = true // an address, a path, or a script without capitals
		}
	}
	return f
}

// dateWord is a month or weekday, named in full, empty for any other word. A
// short one, and "may" and "march", count only where they can be nothing else.
func dateWord(t token, ts []token, i int) string {
	digit := func(j int) bool { return j >= 0 && j < len(ts) && ts[j].low[0] >= '0' && ts[j].low[0] <= '9' }
	for _, list := range [][]string{months, weekdays} {
		for _, d := range list {
			full := t.low == d && d != "may" && d != "march"
			short := (t.low == d || len(t.low) >= 3 && len(t.low) <= 5 && strings.HasPrefix(d, t.low)) && (digit(i-1) || digit(i+1) || t.low == d && unicode.IsUpper(rune(t.raw[0])) && !t.starts)
			if full || short {
				return d
			}
		}
	}
	return ""
}

func latin(w string) bool {
	return !strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) })
}

var ordinal = regexp.MustCompile(`^(\d+)(st|nd|rd|th)$`)

// number is a number as it is compared: 1,000 is 1000 and 3rd is 3.
func number(w string) string {
	w = strings.ReplaceAll(w, ",", "")
	return ordinal.ReplaceAllString(w, "$1")
}

func lacks(a, b map[string]bool) (out []string) {
	for w := range a {
		if !b[w] {
			out = append(out, w)
		}
	}
	slices.Sort(out)
	return out
}

// against says what speaks against two notes being one, empty when nothing
// does: each has a number, date, name or state the other has not, only one
// says "not", one tells a day by when it was written, or they have the same
// words in another order. What only one of them
// has is no reason: it may say more.
func against(a, b features) string {
	for _, k := range []struct {
		what string
		a, b map[string]bool
	}{{"numbers", a.numbers, b.numbers}, {"dates", a.dates, b.dates}, {"names", a.names, b.names}, {"states", a.states, b.states}} {
		if len(lacks(k.a, k.b)) > 0 && len(lacks(k.b, k.a)) > 0 {
			return "different " + k.what
		}
	}
	switch {
	case len(a.neg) != len(b.neg):
		return "only one says not"
	case a.relative || b.relative:
		return "a day told by when it was written"
	case reordered(a.said, b.said):
		return "the same words in another order"
	}
	return ""
}

// unfaithful says why a merged text may not stand for these notes: it lacks
// something they say, or says something they do not. Empty when it may.
func (l lexicon) unfaithful(merged string, of []string) string {
	got, all := l.features(merged), l.features("")
	for _, t := range of {
		f := l.features(t)
		for _, p := range [][2]map[string]bool{{all.numbers, f.numbers}, {all.dates, f.dates}, {all.names, f.names}, {all.states, f.states}, {all.neg, f.neg}} {
			for w := range p[1] {
				p[0][w] = true
			}
		}
	}
	for _, k := range []struct {
		what     string
		got, all map[string]bool
	}{{"number", got.numbers, all.numbers}, {"date", got.dates, all.dates}, {"name", got.names, all.names}, {"state", got.states, all.states}, {"negation", got.neg, all.neg}} {
		if n := len(lacks(k.all, k.got)); n > 0 {
			return "the merged text lacks " + strconv.Itoa(n) + " " + k.what + "(s) of the originals"
		}
		extra := lacks(k.got, k.all)
		if k.what == "name" { // a sentence may begin with a word no note has
			extra = slices.DeleteFunc(extra, func(w string) bool { return l.inside[w] == 0 && !l.subjects[w] })
		}
		if len(extra) > 0 {
			return "the merged text has " + strconv.Itoa(len(extra)) + " " + k.what + "(s) no original has"
		}
	}
	if got.relative {
		return "the merged text tells a day by when it was written"
	}
	if n := invented(got.said, of); n > 0 {
		return "the merged text has " + strconv.Itoa(n) + " word(s) no original has, or has them once too often"
	}
	for _, t := range of {
		if why := loses(got.said, content(tokens(t))); why != "" {
			return why
		}
	}
	return ""
}

// noteKey names a note and its words.
func noteKey(e store.StoredMemoryEntry) string { return shortKey(e.ID, e.Content) }

// group is notes that may be one, by their index, the most alike first.
type group struct {
	members []int
	score   float64
}

// eligible are the notes that may be merged at all, as far as the listing says.
func eligible(entries []store.StoredMemoryEntry) []store.StoredMemoryEntry {
	return slices.DeleteFunc(slices.Clone(entries), func(e store.StoredMemoryEntry) bool {
		return e.Pinned || e.ExpiresAt != nil || memory.NeverMerged(e.ID) != ""
	})
}

// findGroups groups near-duplicates. settled reports a pair that is not to be
// asked about. The same notes give the same groups, in whatever order.
func findGroups(entries []store.StoredMemoryEntry, l lexicon, settled func(a, b string) bool) []group {
	n := len(entries)
	feats, keys, subjects := make([]features, n), make([]string, n), make([]string, n)
	words := make([][]int, n) // of each note, by number, sorted
	number, count := map[string]int{}, []int{}
	for i, e := range entries {
		feats[i], keys[i], subjects[i] = l.features(strings.TrimSuffix(strings.TrimSpace(e.Content), "…")), noteKey(e), subjectKey(e)
		for w := range feats[i].words {
			k, ok := number[w]
			if !ok {
				k = len(count)
				number[w], count = k, append(count, 0)
			}
			count[k]++
			words[i] = append(words[i], k)
		}
		slices.Sort(words[i])
	}
	name := make([]string, len(count))
	for w, k := range number {
		name[k] = w
	}
	at := make([][]int, len(count)) // the notes to be found by a word
	for i := range entries {
		rare := slices.DeleteFunc(slices.Clone(words[i]), func(k int) bool { return count[k] < 2 })
		slices.SortFunc(rare, func(a, b int) int { return cmp.Or(count[a]-count[b], strings.Compare(name[a], name[b])) })
		for _, k := range rare[:min(len(rare), rareWords)] {
			at[k] = append(at[k], i)
		}
	}
	order := make([]string, n) // equal texts are neighbours in it
	for i := range entries {
		order[i] = strings.Join(slices.Sorted(keysOf(feats[i].words)), " ")
	}
	type edge struct {
		a, b  int
		score float64
	}
	var edges []edge
	seen := map[[2]int]bool{}
	compare := func(a, b int) {
		if a > b {
			a, b = b, a
		}
		if a == b || seen[[2]int{a, b}] {
			return
		}
		seen[[2]int{a, b}] = true
		both, least := shared(words[a], words[b]), min(len(words[a]), len(words[b]))
		if both < 2 {
			return
		}
		j := float64(both) / float64(len(words[a])+len(words[b])-both)
		same := subjects[a] != "" && subjects[a] == subjects[b]
		inside := same && least >= 5 && float64(both) >= within*float64(least)
		if j < alikeSubject && !inside || j < alike && !same {
			return
		}
		if apart(entries[a].ID, entries[b].ID) || against(feats[a], feats[b]) != "" || settled(keys[a], keys[b]) {
			return
		}
		if same {
			j += 0.1
		}
		edges = append(edges, edge{a, b, j})
	}
	for _, list := range at {
		reach := len(list)
		if reach > commonWord {
			reach = nearNeighbours
			slices.SortFunc(list, func(a, b int) int {
				return cmp.Or(strings.Compare(order[a], order[b]), strings.Compare(entries[a].ID, entries[b].ID))
			})
		}
		for i := range list {
			for j := i + 1; j < len(list) && j <= i+reach; j++ {
				compare(list[i], list[j])
			}
		}
	}
	slices.SortFunc(edges, func(x, y edge) int {
		pair := func(e edge) string {
			p := []string{entries[e.a].ID, entries[e.b].ID}
			slices.Sort(p)
			return p[0] + "\n" + p[1]
		}
		return cmp.Or(cmp.Compare(y.score, x.score), strings.Compare(pair(x), pair(y)))
	})
	in := make([]int, n) // the group of each note, 0 for none
	groups := []group{{}}
	for _, e := range edges {
		a, b := in[e.a], in[e.b]
		if a != 0 && a == b {
			continue
		}
		left, right := []int{e.a}, []int{e.b}
		if a != 0 {
			left = groups[a].members
		}
		if b != 0 {
			right = groups[b].members
		}
		if len(left)+len(right) > maxGroup || slices.ContainsFunc(left, func(x int) bool {
			return slices.ContainsFunc(right, func(y int) bool { return against(feats[x], feats[y]) != "" || apart(entries[x].ID, entries[y].ID) })
		}) {
			continue
		}
		// The weakest likeness that holds it together, as edges come best first.
		groups = append(groups, group{slices.Concat(left, right), e.score})
		groups[a].members, groups[b].members = nil, nil
		for _, x := range groups[len(groups)-1].members {
			in[x] = len(groups) - 1
		}
	}
	groups = slices.DeleteFunc(groups, func(g group) bool { return len(g.members) < 2 })
	for _, g := range groups {
		slices.SortFunc(g.members, func(a, b int) int { return strings.Compare(entries[a].ID, entries[b].ID) })
	}
	slices.SortStableFunc(groups, func(x, y group) int {
		return cmp.Or(cmp.Compare(y.score, x.score), strings.Compare(entries[x.members[0]].ID, entries[y.members[0]].ID))
	})
	return groups
}

// apart reports notes kept under two different people, or that may be: of two
// filed flat the names must be the same, or one the other's first name alone.
func apart(a, b string) bool {
	x, okA := personAt(a)
	y, okB := personAt(b)
	return okA != okB && (inFolder(a) || inFolder(b)) || okA && okB && (inFolder(a) || inFolder(b)) && x != y || okA && okB && !inFolder(a) && !inFolder(b) && !oneName(a, b)
}

// relations are words that make another person, or no person, of a name:
// omar-haddad-wife is not omar-haddad.
var relations = wordSet(`wife husband spouse partner girlfriend boyfriend fiance fiancee ex brother sister bro sis sibling son daughter
	child children kid kids baby mother father mom mum mummy dad daddy papa parent parents uncle aunt aunty auntie cousin nephew niece
	grandmother grandfather grandma grandpa family friend friends neighbour neighbor roommate flatmate colleague coworker boss manager
	assistant secretary driver maid cook nanny doctor lawyer tutor teacher team office group company work home house client clients vendor in law
	bhai bhaiya bhabhi behen behan didi amma appa nanna maa baap beta beti chacha chachi mama mami masi mausi bua dada dadi nana nani
	pati patni biwi akka anna thammudu chelli tammudu bava vadina maradalu pinni babai atta mavayya koduku kuthuru bharya bhartha`)

// oneName reports flat files whose names may be one person's: the same words,
// or a first name alone and a longer name that begins with it. Anything else is
// not sure, and so is not.
func oneName(a, b string) bool {
	words := func(id string) []string {
		file, _, _ := strings.Cut(id, "#")
		file = strings.TrimSuffix(file[strings.LastIndexByte(file, '/')+1:], ".md")
		if i := strings.LastIndexByte(file, '-'); i >= 0 && isHex(file[i+1:]) {
			file = file[:i]
		}
		out := strings.Split(file, "-")
		for len(out) > 1 && isNumericTok(out[0]) {
			out = out[1:]
		}
		return out
	}
	x, y := words(a), words(b)
	if len(x) > len(y) {
		x, y = y, x
	}
	if len(x) == len(y) {
		return slices.Equal(slices.Sorted(slices.Values(x)), slices.Sorted(slices.Values(y)))
	}
	return len(x) == 1 && x[0] == y[0] && !slices.ContainsFunc(y[1:], func(w string) bool { return relations[w] })
}

func inFolder(id string) bool { _, _, ok := memory.PersonOfPath(id); return ok }

// personAt is whom a note's path names: the folder, or the first name of a
// note filed flat, which may stand for the same person's longer one.
func personAt(id string) (string, bool) {
	if slug, _, ok := memory.PersonOfPath(id); ok {
		return "folder:" + slug, true
	}
	if !strings.HasPrefix(id, "facts/people/") && !strings.HasPrefix(id, "facts/contact/") {
		return "", false
	}
	return subjectKey(store.StoredMemoryEntry{ID: id}), true
}

func shared(a, b []int) (n int) {
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch {
		case a[i] == b[j]:
			n, i, j = n+1, i+1, j+1
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return n
}

func keysOf(m map[string]bool) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
