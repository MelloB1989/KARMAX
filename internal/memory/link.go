package memory

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Linking a change to the answer it ends. A change is often worded otherwise
// than what it changes ("Kite now stages on birch" against "The staging host
// of Kite is alder"), so likeness of words alone misses it. Two keys find it
// as well: what it is about (the people, projects, systems and things named
// in it) and the kind of question it answers (who, where, when, how much,
// which version, how it stands). A held answer that shares both is shown to
// the model beside those like it in words; at most askedLinked of them, so a
// claim costs one model call whatever the size of memory, and only when there
// is something to set it against.

const askedLinked = 6 // held answers shown for sharing a subject and a kind of question

// questionKind is the kind of question a claim answers, worked out in code
// from its value and the words of its question.
type questionKind string

const (
	kindWhen    questionKind = "when"
	kindAmount  questionKind = "amount"
	kindVersion questionKind = "version"
	kindCount   questionKind = "count"
	kindWho     questionKind = "who"
	kindWhere   questionKind = "where"
	kindStatus  questionKind = "status"
	kindOther   questionKind = "other"
)

var (
	isoDate    = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	amountRe   = regexp.MustCompile(`(?i)(?:[$€£]|\b(?:eur|usd|gbp|inr|rs)\b)\s*\d|\d\s*(?:k|m)?\s*(?:eur|usd|gbp|inr|euros?|dollars?)\b`)
	versionRe  = regexp.MustCompile(`(?i)\bv?\d+\.\d+(?:\.\d+)+\b|\bversion\s+\d`)
	whenWords  = []string{"date", "day", "deadline", "when", "go live", "go-live", "launch", "due", "starts", "start", "ends", "until"}
	whoWords   = []string{"who", "owner", "contact", "lead", "manager", "runs", "handled by", "carrier", "supplier", "vendor", "receives", "responsible"}
	whereWords = []string{"where", "place", "location", "host", "office", "room", "dock", "address", "site", "server", "kiln", "stored", "hangs"}
	countWords = []string{"how many", "number of", "count", "size", "headcount"}
	statusWord = []string{"status", "state", "progress", "blocked", "waiting"}
)

// kindOf is a claim's kind of question.
func kindOf(what, value string) questionKind {
	w := " " + normal(what) + " "
	has := func(words []string) bool {
		return slices.ContainsFunc(words, func(x string) bool { return strings.Contains(w, " "+normal(x)+" ") })
	}
	switch {
	case has(statusWord):
		return kindStatus
	case versionRe.MatchString(value) || strings.Contains(w, " version "):
		return kindVersion
	case isoDate.MatchString(dated(value)) || has(whenWords):
		return kindWhen
	case amountRe.MatchString(value) || strings.Contains(w, " budget ") || strings.Contains(w, " price ") || strings.Contains(w, " cost "):
		return kindAmount
	case has(countWords):
		return kindCount
	case has(whereWords):
		return kindWhere
	case has(whoWords):
		return kindWho
	}
	return kindOther
}

// namedIn are the things a claim names: its subject, and every run of
// capitalised words in its text that does not start a sentence alone.
func namedIn(about, text string) []string {
	var out []string
	add := func(s string) {
		if n := normal(s); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	add(about)
	for _, s := range Sentences(text) {
		var run []string
		flush := func() {
			if len(run) > 0 {
				add(strings.Join(run, " "))
			}
			run = nil
		}
		for i, w := range strings.Fields(s) {
			word := strings.Trim(w, ".,;:!?\"'()")
			r, _ := utf8.DecodeRuneInString(word)
			if word == "" || !unicode.IsUpper(r) || i == 0 && !capitalName(word) {
				flush()
				continue
			}
			run = append(run, word)
			if strings.ContainsAny(w, ".,;:!?") {
				flush()
			}
		}
		flush()
	}
	return out
}

// capitalName is a word at the start of a sentence that is a name all the
// same: it is not a common word of the start of a sentence.
func capitalName(w string) bool {
	switch strings.ToLower(w) {
	case "the", "a", "an", "we", "i", "our", "they", "their", "it", "its", "from", "for", "from now on", "now", "this", "that",
		"these", "those", "after", "before", "since", "until", "on", "in", "at", "by", "with", "no", "not", "please", "today",
		"tomorrow", "yesterday", "budget", "orders", "deliveries", "samples", "met", "reminder", "between", "team", "leads":
		return false
	}
	return true
}

// shareName reports two lists of names with one in common, whole or as the
// first words of the other ("Kite" and "Kite release").
func shareName(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y || strings.HasPrefix(y, x+" ") || strings.HasPrefix(x, y+" ") {
				return true
			}
		}
	}
	return false
}

// linked are the held questions that share a name and the kind of question
// with a claim, newest first, at most askedLinked.
func (sp *space) linked(t telling) []*question {
	kind := kindOf(t.What, t.Value)
	if kind == kindOther {
		return nil // no kind to go by: likeness alone
	}
	names := namedIn(sp.meant(t.About, 0), t.Text)
	var out []*question
	for _, id := range sp.ids() {
		q := sp.questions[id]
		if len(q.said) == 0 || q.id == t.Question {
			continue
		}
		s := q.said[len(q.said)-1]
		if kindOf(s.What, s.Value) != kind || !shareName(names, append(namedIn(sp.meant(s.About, 0), s.Text), q.names...)) {
			continue
		}
		out = append(out, q)
	}
	newest := func(q *question) time.Time { return q.said[len(q.said)-1].At }
	slices.SortStableFunc(out, func(a, b *question) int { return newest(b).Compare(newest(a)) })
	return out[:min(len(out), askedLinked)]
}

// acted keeps an outsider's claim past its 30 days once somebody on the
// operator's side said something of the same subject while it stood: they
// acted on it ("We ordered 40 of them"). It stays marked as their claim.
func (sp *space) acted(q *question) {
	for _, v := range q.values {
		if !v.claim || v.until.IsZero() || len(v.said) == 0 {
			continue
		}
		subject := v.said[0].Subject
		for _, id := range sp.ids() {
			p := sp.questions[id]
			if p == nil || !slices.ContainsFunc(p.said, func(x telling) bool {
				return x.Subject == subject && !x.Outsider && x.At.After(v.from) && x.At.Before(v.until)
			}) {
				continue
			}
			v.until = time.Time{}
			break
		}
	}
}

// nearSame reports two texts that say the same in nearly the same words: the
// same numbers, and nine in ten of the words of either in the other.
func nearSame(a, b string) bool {
	a, b = prefixRe.ReplaceAllString(a, ""), prefixRe.ReplaceAllString(b, "")
	if !slices.Equal(numbersIn(a), numbersIn(b)) {
		return false
	}
	x, y := map[string]bool{}, map[string]bool{}
	for _, w := range wordsIn(a) {
		x[w] = true
	}
	for _, w := range wordsIn(b) {
		y[w] = true
	}
	if len(x) == 0 || len(y) == 0 {
		return false
	}
	both := 0
	for w := range x {
		if y[w] {
			both++
		}
	}
	return 10*both >= 9*len(x) && 10*both >= 9*len(y)
}
