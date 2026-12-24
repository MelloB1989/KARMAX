package memory

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Sentences are a note's sentences as the reader sees them numbered, from 1:
// every line on its own, and a line cut after ".", "!" or "?" where the next
// word starts with a capital, a digit or a quote. Blank lines are none.
func Sentences(note string) []string {
	var out []string
	for _, line := range strings.Split(note, "\n") {
		line = strings.TrimSpace(line)
		start := 0
		for i := 0; i < len(line); i++ {
			if c := line[i]; c != '.' && c != '!' && c != '?' {
				continue
			}
			j := i + 1
			for j < len(line) && strings.IndexByte(`"')`, line[j]) >= 0 {
				j++
			}
			if j >= len(line) || line[j] != ' ' {
				continue
			}
			k := j
			for k < len(line) && line[k] == ' ' {
				k++
			}
			if k >= len(line) {
				continue
			}
			r, _ := utf8.DecodeRuneInString(line[k:])
			if !unicode.IsUpper(r) && !unicode.IsDigit(r) && r != '"' && r != '\'' {
				continue
			}
			if s := strings.TrimSpace(line[start:j]); s != "" {
				out = append(out, s)
			}
			start, i = k, k-1
		}
		if s := strings.TrimSpace(line[start:]); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Numbered is a note with its sentences numbered, as the reader is shown it.
func Numbered(note string) string {
	var b strings.Builder
	for i, s := range Sentences(note) {
		b.WriteString("[" + strconv.Itoa(i+1) + "] " + s + "\n")
	}
	return b.String()
}
