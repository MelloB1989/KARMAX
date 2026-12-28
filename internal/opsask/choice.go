package opsask

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Reading a choice out of what a person wrote. A decision nobody made is worse
// than a question asked again, so only two shapes are one: the choice alone,
// or the choice, a separator and a comment that casts no doubt on it. The
// ask's code may stand before the choice or right after it.

type verdict int

const (
	noChoice verdict = iota // it does not begin with a choice
	inDoubt                 // it does, and may mean something else
	taken
)

const (
	quoteMarks = "\"'*_`()[]“”‘’"
	nameSplits = " \t-–—_/.,:;!?()[]\"'“”‘’*"
)

// doubtWords turn a choice into something else, or put it off. Lower case, in
// English and in what Hindi and Telugu speakers write in Latin letters.
var doubtWords = wordSet(`not no but except later wait dont cant cannot wont shouldnt isnt never nor neither without
unless until till if once after before when only first instead rather however though although maybe perhaps almost
nearly partly hold stop pause tomorrow undo cancel revert reject rejected deny denied fail failed nope
nahi nahin nahee nhi mat lekin magar ruko ruk baad kal
kaadu kadu vaddu oddu kani kaani aagu aagandi agandi tarvata taruvata repu`)

func wordSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// refusals are the ids of choices that hold something back. Whatever is said
// after one is its reason.
var refusals = wordSet("reject deny decline refuse fail no changes requestchanges needschanges")

func refuses(c Choice) bool {
	return !c.Danger && refusals[strings.Join(nameWords(strings.ToLower(c.ID)), "")]
}

func nameWords(name string) []string {
	return strings.FieldsFunc(name, func(r rune) bool { return strings.ContainsRune(nameSplits, r) || unicode.IsSpace(r) })
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) }

// cutWord cuts w, in any case, off the front of s when it ends there.
func cutWord(s, w string) (string, bool) {
	if w == "" || len(s) < len(w) || !strings.EqualFold(s[:len(w)], w) {
		return s, false
	}
	next, _ := utf8.DecodeRuneInString(s[len(w):])
	return s[len(w):], len(s) == len(w) || !isWord(next)
}

// cutName cuts a name off the front of s, however its words are joined.
func cutName(s, name string) (string, bool) {
	words := nameWords(name)
	for i, w := range words {
		if i > 0 {
			t := strings.TrimLeft(s, strings.ReplaceAll(nameSplits, "?", ""))
			if t == s {
				return s, false
			}
			s = t
		}
		var ok bool
		if s, ok = cutWord(s, w); !ok {
			return s, false
		}
	}
	return s, len(words) > 0
}

// cutChoice cuts the choice s begins with: by id, by label, or by a usual word
// for it. The longest wins; what could be two choices is none. word is the
// usual word, "" for the choice's own name.
func cutChoice(choices []Choice, s string) (c Choice, rest, word string, ok bool) {
	best := len(s) + 1
	try := func(o Choice, name, syn string) {
		left, cut := cutName(s, name)
		switch {
		case !cut || len(left) > best:
		case len(left) < best:
			c, rest, word, ok, best = o, left, syn, true, len(left)
		case o.ID != c.ID:
			ok = false
		case syn == "":
			word = ""
		}
	}
	for _, o := range choices {
		try(o, o.ID, "")
		try(o, o.Label, "")
		for _, syn := range synonyms[fold(o.ID)] {
			try(o, syn, syn)
		}
	}
	return c, rest, word, ok
}

// readChoice reads text as an answer to an ask with these choices and code.
func readChoice(choices []Choice, code, text string) (Choice, string, verdict) {
	s := strings.TrimLeft(text, quoteMarks+" \t\r\n")
	s, led := cutWord(s, code)
	if led {
		s = strings.TrimLeft(s, quoteMarks+" \t\r\n:,-–—")
	}
	c, rest, word, ok := cutChoice(choices, s)
	if !ok {
		return Choice{}, "", noChoice
	}
	coded := false
	if !led {
		if after, ok := cutWord(strings.TrimLeft(rest, quoteMarks+" \t\r\n:,-–—"), code); ok {
			rest, coded = after, true
		}
	}

	const closers = quoteMarks + " \t\r\n:,-–—.!"
	comment := strings.TrimLeft(rest, closers)
	between := rest[:len(rest)-len(comment)]
	comment = strings.TrimSpace(comment)
	if comment != "" && !led && !coded {
		comment = withoutCode(comment, code) // "approve: fine, A7K2"
	}
	if strings.Contains(rest, "..") || strings.ContainsAny(rest, "…~") {
		return c, comment, inDoubt // trailing off, or struck through
	}
	if comment == "" {
		return c, "", taken
	}
	spaced := strings.ContainsAny(between, " \t\n")
	separated := strings.ContainsAny(between, ":,\n") || spaced && strings.ContainsAny(between, "-–—")
	if refuses(c) {
		_, _, _, other := cutChoice(without(choices, c), comment)
		// "no" with more after it is often no refusal: "no, all good".
		plainNo := map[string]bool{"no": true, "n": true, "nope": true, "👎": true, "❌": true}[word]
		if !separated && !(coded && spaced) || other || plainNo || strings.HasPrefix(comment, "?") {
			return c, comment, inDoubt
		}
		return c, comment, taken
	}
	if !separated || doubtful(choices, c, comment) {
		return c, comment, inDoubt
	}
	return c, comment, taken
}

func without(choices []Choice, c Choice) []Choice {
	var out []Choice
	for _, o := range choices {
		if o.ID != c.ID {
			out = append(out, o)
		}
	}
	return out
}

// doubtful reports whether a comment asks, holds back or names another choice.
func doubtful(choices []Choice, c Choice, comment string) bool {
	if strings.ContainsAny(comment, "?？👎❌") {
		return true
	}
	mine := map[string]bool{}
	for _, w := range nameWords(strings.ToLower(c.ID + " " + c.Label)) {
		mine[w] = true
	}
	others := map[string]bool{}
	for _, o := range without(choices, c) {
		for _, name := range append([]string{o.ID, o.Label}, synonyms[fold(o.ID)]...) {
			words := nameWords(strings.ToLower(name))
			for _, w := range words {
				// Of a longer name only the words that carry it.
				if !mine[w] && (len(words) == 1 || utf8.RuneCountInString(w) > 3) {
					others[w] = true
				}
			}
		}
	}
	words := strings.FieldsFunc(strings.ToLower(strings.ReplaceAll(comment, "’", "'")), func(r rune) bool { return !isWord(r) && r != '\'' })
	for _, w := range words {
		w = strings.Trim(w, "'")
		if strings.HasSuffix(w, "n't") || doubtWords[strings.ReplaceAll(w, "'", "")] || others[w] {
			return true
		}
	}
	return false
}

// names reports whether text has the code as a word of its own.
func names(text, code string) bool {
	for _, w := range strings.FieldsFunc(text, func(r rune) bool { return !isWord(r) }) {
		if strings.EqualFold(w, code) {
			return true
		}
	}
	return false
}

// withoutCode is an answer in a person's own words, less the code it begins or
// ends with.
func withoutCode(text, code string) string {
	s := strings.TrimSpace(text)
	if rest, ok := cutWord(strings.TrimLeft(s, quoteMarks), code); ok {
		return strings.TrimSpace(strings.TrimLeft(rest, quoteMarks+" \t\r\n:,-–—"))
	}
	if i := len(s) - len(code); i > 0 && strings.EqualFold(s[i:], code) {
		if before, _ := utf8.DecodeLastRuneInString(s[:i]); !isWord(before) {
			return strings.TrimSpace(s[:i])
		}
	}
	return s
}

var markup = strings.NewReplacer("<", "‹", ">", "›", "|", "¦")

// plain is text that nothing can hide in: chat markup is shown, not followed,
// so that a link reads as its real address, and nothing turns the line around.
func plain(s string) string {
	return markup.Replace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r), r == 0x200B, r == 0x200E, r == 0x200F, r == 0x2060, r == 0xFEFF,
			r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069, r == 0x2028, r == 0x2029:
			return -1
		}
		return r
	}, s))
}

// plainLabel is a choice's label on one line, without what would end or
// question the line it stands in.
func plainLabel(s string) string {
	s = strings.Join(strings.Fields(plain(s)), " ")
	return strings.TrimSpace(clip(strings.Map(func(r rune) rune {
		if strings.ContainsRune("\"“”?？~", r) {
			return -1
		}
		return r
	}, s), 60))
}
