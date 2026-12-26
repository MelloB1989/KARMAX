package memmerge

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/MelloB1989/karmax/internal/memory"
)

// What code asks of a merge beyond numbers, dates and names: that no word of an
// original is lost, that no words change places, and that two events of two
// days do not become one. It refuses too much rather than too little.

var (
	// smallWords may be missing from a merged text. The list is short on
	// purpose: "was", "from", "his" and "may" change what a note says. The last
	// line is Hindi and Telugu in Latin letters.
	smallWords = wordSet(`a an the and but of to in on at for with as into it its this that these those here there so than then also
		be been being do does i we you who which what when where
		hai hain ka ki ke ko ne mein me pe par bhi toh lo ku kuda oka`)
	sameWord = map[string]string{"are": "is", "am": "is", "have": "has", "won't": "will", "can't": "can", "cannot": "can"}

	// steady words say that a thing is so for good, and passing ones that it
	// happened, or is so for now.
	steady = wordSet(`live lives prefer prefers like likes love loves hate hates own owns use uses work works speak speaks belong belongs
		always usually every allergic vegetarian vegan favourite favorite birthday
		pasand rehta rehti rehte rahta rahti rahte untadu untundi untaru`)
	passing = wordSet(`was were had did went met came got gave took told said made brought spoke wrote paid sent saw began left lost won ran
		will meeting call visit trip again now currently soon
		tha thi gaya gayi gaye kiya kiye hua hui huye mila mili diya liya aaya aayi bola bheja
		ayindi ayyindi vachadu vachindi vacharu chesadu chesindi chesaru velladu vellindi vellaru cheppadu cheppindi cheppara icchadu konnadu`)
	articles = wordSet(`a an the his her their my our your`)

	// dateStamp is a date in brackets that a text begins with.
	dateStamp = regexp.MustCompile(`^\s*\[\s*(\d{4}[-/]\d{2}[-/]\d{2}|\d{1,2}[ -][A-Za-z]{3,9}\.?(?:[ ,-]+\d{4})?|[A-Za-z]{3,9}\.? \d{1,2}(?:, ?| )\d{4})[^\]\n]{0,24}\]\s*`)
	headerDay = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`)
)

// stampOf takes a leading date stamp off a text.
func stampOf(text string) (stamp, rest string) {
	at := dateStamp.FindStringIndex(text)
	if at == nil {
		return "", text
	}
	return strings.TrimSpace(text[:at[1]]), text[at[1]:]
}

// stem is a word without its plural or -ing. -ed stays: it tells the past.
func stem(w string) string {
	if !latin(w) || strings.ContainsFunc(w, func(r rune) bool { return !unicode.IsLetter(r) }) {
		return w
	}
	switch {
	case len(w) > 4 && strings.HasSuffix(w, "ies"):
		w = w[:len(w)-3] + "y"
	case len(w) > 4 && slices.ContainsFunc([]string{"ses", "xes", "zes", "ches", "shes"}, func(s string) bool { return strings.HasSuffix(w, s) }):
		w = w[:len(w)-2]
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is"):
		w = w[:len(w)-1]
	case len(w) > 5 && strings.HasSuffix(w, "ing"):
		w = w[:len(w)-3]
	}
	if len(w) > 3 {
		w = strings.TrimSuffix(w, "e")
	}
	if n := len(w); n > 3 && w[n-1] == w[n-2] && !strings.ContainsRune("aeiou", rune(w[n-1])) {
		w = w[:n-1]
	}
	return w
}

// content is what a text says, word by word in its order, as two texts are
// compared by it.
func content(ts []token) (out []string) {
	for i, t := range ts {
		w := strings.ReplaceAll(t.low, "’", "'")
		if day := dateWord(t, ts, i); day != "" {
			out = append(out, day)
			if n := len(out); n > 1 && i > 0 && strings.ContainsAny(ts[i-1].low[:1], "0123456789") && len(out[n-2]) <= 2 {
				out[n-1], out[n-2] = out[n-2], out[n-1] // 3 November is November 3
			}
			continue
		}
		not := negations[w] || strings.HasSuffix(w, "n't")
		if same := sameWord[w]; same != "" {
			w = same
		} else if strings.HasSuffix(w, "n't") {
			w = strings.TrimSuffix(w, "n't")
			if same := sameWord[w]; same != "" {
				w = same
			}
		} else if not {
			w = ""
		}
		switch {
		case w == "" || smallWords[w]:
		case numberWords[w] != "":
			out = append(out, numberWords[w])
		case strings.ContainsFunc(w, unicode.IsDigit):
			out = append(out, number(w))
		default:
			out = append(out, stem(w))
		}
		if not {
			out = append(out, "not")
		}
	}
	return out
}

// reordered reports the same words in another order.
func reordered(a, b []string) bool {
	return len(a) == len(b) && !slices.Equal(a, b) && slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// loses says what of an original's words a merged text does not have, or not
// in the original's order: who owes whom is in nothing but the order.
func loses(merged, original []string) string {
	missing := map[string]bool{}
	for _, w := range original {
		if !slices.Contains(merged, w) {
			missing[w] = true
		}
	}
	if len(missing) > 0 {
		return "the merged text lacks " + strconv.Itoa(len(missing)) + " word(s) of an original"
	}
	i := 0
	for _, w := range merged {
		if i < len(original) && original[i] == w {
			i++
		}
	}
	if i < len(original) {
		return "the merged text has the words of an original in another order"
	}
	return ""
}

// lasting reports a text that plainly says what is so for good. In doubt it is
// not.
func lasting(text string) bool {
	ts, ok := tokens(text), false
	for i, t := range ts {
		w := t.low
		before := ""
		if i > 0 {
			before = ts[i-1].low
		}
		is := before == "is" || before == "are" || before == "am"
		if passing[w] || states[w] || relative[w] || len(w) > 4 && strings.HasSuffix(w, "ed") && !strings.HasSuffix(w, "eed") && !is {
			return false
		}
		ok = ok || steady[w] || is && articles[w]
	}
	return ok
}

// dayOf is the day a note is about, as far as is known: its text's own stamp,
// the date of its section, or that of its document.
func dayOf(n memory.MergeNote) string {
	if day := ownDay(n); day != "" {
		return day
	}
	if n.OccurredAt.IsZero() || n.Stood != nil && n.Stood.Header != "" {
		return "" // a header without a date: the document's is another section's
	}
	return n.OccurredAt.Format("2006-01-02")
}

// ownDay is the day a note itself is dated, not its document.
func ownDay(n memory.MergeNote) string {
	if stamp, _ := stampOf(n.Text); stamp != "" {
		if m := isoDate.FindString(strings.ReplaceAll(stamp, "/", "-")); m != "" {
			return m
		}
		return strings.ToLower(stamp)
	}
	if n.Stood != nil {
		if d := headerDay.FindString(n.Stood.Header); d != "" {
			return d
		}
	}
	return ""
}

// twoEvents reports notes that may tell of two events: they are of two days, or
// of a day not known, and not both plainly say what is so for good.
func twoEvents(a, b memory.MergeNote) bool {
	x, y := dayOf(a), dayOf(b)
	if a.File != "" && a.File == b.File && (ownDay(a) == "" || ownDay(b) == "") {
		x = "" // one date for the whole document says nothing of its sections
	}
	return (x == "" || x != y) && !(lasting(a.Text) && lasting(b.Text))
}

// stamped is a merged text with the date stamp its originals call for: that of
// the note whose words it has, else the newest note's. The model does not
// choose it.
func stamped(fact string, notes []memory.MergeNote) string {
	_, fact = stampOf(fact)
	newest, same := "", ""
	var at, sameAt string
	for _, n := range notes {
		stamp, rest := stampOf(n.Text)
		day := dayOf(n)
		if stamp != "" && (newest == "" || day > at) {
			newest, at = stamp, day
		}
		if memory.SameFact(rest, fact) && (same == "" || day > sameAt) {
			same, sameAt = n.Text, day
		}
	}
	if same != "" {
		return same
	}
	return strings.TrimSpace(newest + " " + fact)
}

// fileOf is the document a merged note goes to: that of most of its originals,
// else of the oldest. Empty in the local store, which has no documents.
func fileOf(notes []memory.MergeNote) (file string) {
	count, oldest := map[string]int{}, map[string]memory.MergeNote{}
	for _, n := range notes {
		f, _, _ := strings.Cut(n.Handle, "#")
		if !strings.Contains(f, "/") || !strings.HasSuffix(f, ".md") {
			continue
		}
		count[f]++
		if o, ok := oldest[f]; !ok || n.OccurredAt.Before(o.OccurredAt) {
			oldest[f] = n
		}
		if file == "" || count[f] > count[file] || count[f] == count[file] && oldest[f].OccurredAt.Before(oldest[file].OccurredAt) {
			file = f
		}
	}
	return file
}
