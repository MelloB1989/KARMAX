// Package approvalwords is about the words of an approval: whether a person
// who reads them reads what they say.
package approvalwords

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// Clean is a text about an approval as it may leave for a person: as it is
// read, and with no password in it.
func Clean(text string) string {
	return karmahelper.CleanContent(comms.Plain(safety.MaskCommands(comms.Plain(text))))
}

// Verbatim reports whether text has every one of parts byte for byte.
func Verbatim(text string, parts ...string) bool {
	return !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(text, strings.TrimSpace(part)) })
}

// AsTheySeem reports whether parts can be shown to a person byte for byte, and
// have no word that Odd names: only then is a yes to them one to what they say.
func AsTheySeem(parts ...string) bool {
	text := strings.Join(parts, "\n")
	return !Odd(text) && Verbatim(Clean(text), parts...)
}

// Letters that look alike across alphabets can make a command, an address or
// a path read as another. Such a word is marked where an approval is shown,
// and a plain yes does not approve it.

// OddMark stands before a word that mixes alphabets.
const OddMark = "⚠"

// OddNote says what the marks are.
const OddNote = "MARKED: words after " + OddMark + " mix letters of different alphabets, which can look like other letters."

// scripts are the alphabets told apart; a letter of none is "other".
var scripts = []struct {
	name  string
	table *unicode.RangeTable
}{
	{"latin", unicode.Latin}, {"cyrillic", unicode.Cyrillic}, {"greek", unicode.Greek}, {"armenian", unicode.Armenian},
	{"georgian", unicode.Georgian}, {"cherokee", unicode.Cherokee}, {"coptic", unicode.Coptic}, {"devanagari", unicode.Devanagari},
	{"arabic", unicode.Arabic}, {"hebrew", unicode.Hebrew}, {"han", unicode.Han}, {"hiragana", unicode.Hiragana},
	{"katakana", unicode.Katakana}, {"hangul", unicode.Hangul}, {"thai", unicode.Thai},
}

func scriptOf(r rune) string {
	for _, s := range scripts {
		if unicode.Is(s.table, r) {
			return s.name
		}
	}
	return "other"
}

// oddWord reports a word with letters of more than one alphabet, or a word of
// a command, an address or a path with a letter that is not plain ASCII.
func oddWord(w string) bool {
	technical := strings.ContainsAny(w, "./@:\\=_~$%&|<>") || strings.HasPrefix(w, "-")
	seen := ""
	for _, r := range w {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			continue
		}
		if technical && r > unicode.MaxASCII {
			return true
		}
		if !unicode.IsLetter(r) {
			continue
		}
		if s := scriptOf(r); seen == "" {
			seen = s
		} else if s != seen {
			return true
		}
	}
	return false
}

// Odd reports whether text has such a word.
func Odd(text string) bool {
	return slices.ContainsFunc(strings.Fields(text), oddWord)
}

// MarkOdd marks every such word in text.
func MarkOdd(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		j := i
		for j < len(text) && !unicode.IsSpace(rune(text[j])) {
			_, n := utf8.DecodeRuneInString(text[j:])
			if r, _ := utf8.DecodeRuneInString(text[j:]); unicode.IsSpace(r) {
				break
			}
			j += n
		}
		if w := text[i:j]; w != "" && oddWord(w) {
			b.WriteString(OddMark)
		}
		b.WriteString(text[i:j])
		if j < len(text) {
			r, n := utf8.DecodeRuneInString(text[j:])
			b.WriteRune(r)
			j += n
		}
		i = j
	}
	return b.String()
}
