// Package wordcount counts lines, words and bytes, and the most frequent words.
package wordcount

import (
	"bufio"
	"io"
	"sort"
	"strings"
	"unicode"
)

// Stats is what Count found.
type Stats struct {
	Lines int
	Words int
	Bytes int
	Freq  map[string]int // lower-cased word to how often it appears
}

// Count reads r to the end; a word is a run of letters, digits or apostrophes.
func Count(r io.Reader) (Stats, error) {
	s := Stats{Freq: map[string]int{}}
	br := bufio.NewReader(r)
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			s.Words++
			s.Freq[strings.ToLower(word.String())]++
			word.Reset()
		}
	}
	for {
		c, n, err := br.ReadRune()
		if err == io.EOF {
			flush()
			return s, nil
		}
		if err != nil {
			return s, err
		}
		s.Bytes += n
		switch {
		case c == '\n':
			s.Lines++
			flush()
		case unicode.IsLetter(c) || unicode.IsDigit(c) || c == '\'':
			word.WriteRune(c)
		default:
			flush()
		}
	}
}

// WordCount is one word and how often it appears.
type WordCount struct {
	Word  string
	Count int
}

// Top is the n most frequent words, most frequent first, ties by word.
func (s Stats) Top(n int) []WordCount {
	out := make([]WordCount, 0, len(s.Freq))
	for w, c := range s.Freq {
		out = append(out, WordCount{w, c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Word < out[j].Word
	})
	if n >= 0 && n < len(out) {
		out = out[:n]
	}
	return out
}
