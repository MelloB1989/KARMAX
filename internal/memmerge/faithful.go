package memmerge

import (
	"maps"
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
	// smallWords may be missing from a merged text, or be added to it. The list
	// is short on purpose: who gave whom, whose, where and when are often in a
	// small word only ("to", "of", "when", "been"; "ne", "ko", "ku", "lo"). "do"
	// and "does" are here for "does not eat", whose "not" is counted by itself.
	smallWords = wordSet(`a an the and but also do does hai hain bhi toh`)
	sameWord   = map[string]string{"are": "is", "am": "is", "have": "has", "won't": "will", "can't": "can", "cannot": "can"}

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

// invented counts the words of a merged text that no original has, or that it
// has more often than any one original.
func invented(merged []string, of []string) (n int) {
	most := map[string]int{}
	for _, t := range of {
		has := map[string]int{}
		for _, w := range content(tokens(t)) {
			has[w]++
			most[w] = max(most[w], has[w])
		}
	}
	for _, w := range merged {
		if most[w]--; most[w] < 0 {
			n++
		}
	}
	return n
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

// fullDates are the days a text names in full, with month and year. Its stamp
// is not one of them: that tells when it was written. A date in figures only
// (3/11/2026) may be read two ways and does not count.
func fullDates(text string) map[string]bool {
	out := map[string]bool{}
	ts := tokens(text)
	numeral := func(i, most int) string {
		if i < 0 || i >= len(ts) {
			return ""
		}
		w := number(ts[i].low)
		if n, err := strconv.Atoi(w); err != nil || n < 1 || n > most || most > 31 && len(w) != 4 {
			return ""
		}
		return w
	}
	for i, t := range ts {
		month := dateWord(t, ts, i)
		if !slices.Contains(months, month) {
			continue
		}
		day, year := numeral(i-1, 31), numeral(i+1, 9999) // 3 November 2026
		if day == "" && i > 1 && ts[i-1].low == "of" {
			day = numeral(i-2, 31)
		}
		if d := numeral(i+1, 31); d != "" { // November 3, 2026
			day, year = d, numeral(i+2, 9999)
		}
		if day != "" && year != "" {
			out[year+" "+month+" "+strings.TrimLeft(day, "0")] = true
		}
	}
	return out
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
// of a day not known, and do not both name the same full date in their text.
func twoEvents(a, b memory.MergeNote) bool {
	x, y := dayOf(a), dayOf(b)
	if a.File != "" && a.File == b.File && (ownDay(a) == "" || ownDay(b) == "") {
		x = "" // one date for the whole document says nothing of its sections
	}
	if x != "" && x == y {
		return false
	}
	named := fullDates(a.Text)
	return len(named) == 0 || !maps.Equal(named, fullDates(b.Text))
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
