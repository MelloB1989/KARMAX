package memroute

import (
	"slices"
	"strings"
	"unicode"
)

// MaxCandidates is how many people one fact asks about.
const MaxCandidates = 8

// Known is a member of the directory and the names they go by.
type Known struct {
	Member string
	Names  []string
}

// Present is who was there, as directory members. Code fills it from the
// message's own ids, never from its words.
type Present struct {
	Writer    string
	Addressed []string
	InChat    []string
}

// Candidates are the members a fact may be given to: who wrote it, who was
// addressed, who is named, and who was in the chat, in that order.
//
// A name counts only when it means one person of the directory. A name that
// two have is nobody's, and so is a first name alone, even when only one has
// it today: the text may mean somebody who is not in the directory.
func Candidates(text string, at Present, directory []Known) []string {
	listed := map[string]bool{}
	for _, k := range directory {
		listed[k.Member] = k.Member != ""
	}
	var out []string
	add := func(members ...string) {
		for _, m := range members {
			if listed[m] && !slices.Contains(out, m) && len(out) < MaxCandidates {
				out = append(out, m)
			}
		}
	}
	add(at.Writer)
	add(at.Addressed...)
	add(named(text, directory)...)
	add(at.InChat...)
	return out
}

// named are the members whose full name is in the text and is theirs alone.
func named(text string, directory []Known) []string {
	owners := map[string][]string{}
	for _, k := range directory {
		for _, n := range k.Names {
			w := words(n)
			if len(w) < 2 || k.Member == "" {
				continue
			}
			full := strings.Join(w, " ")
			if !slices.Contains(owners[full], k.Member) {
				owners[full] = append(owners[full], k.Member)
			}
		}
	}
	in := " " + strings.Join(words(text), " ") + " "
	var out []string
	for full, who := range owners {
		if len(who) == 1 && strings.Contains(in, " "+full+" ") && !slices.Contains(out, who[0]) {
			out = append(out, who[0])
		}
	}
	slices.Sort(out)
	return out
}

// words are the lower-case words of a text. Marks count as letters, so that
// names in Indic scripts stay whole.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
}
