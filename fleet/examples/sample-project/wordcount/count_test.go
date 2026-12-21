package wordcount

import (
	"reflect"
	"strings"
	"testing"
)

func TestCount(t *testing.T) {
	for _, tc := range []struct {
		in                  string
		lines, words, bytes int
	}{
		{"", 0, 0, 0},
		{"one\n", 1, 1, 4},
		{"the cat\nthe hat\n", 2, 4, 16},
		{"no newline", 0, 2, 10},
		{"don't  stop, now!\n", 1, 3, 18},
		{"héllo wörld\n", 1, 2, 14},
	} {
		s, err := Count(strings.NewReader(tc.in))
		if err != nil {
			t.Fatal(err)
		}
		if s.Lines != tc.lines || s.Words != tc.words || s.Bytes != tc.bytes {
			t.Errorf("Count(%q) = %d lines, %d words, %d bytes; want %d, %d, %d", tc.in, s.Lines, s.Words, s.Bytes, tc.lines, tc.words, tc.bytes)
		}
	}
}

func TestTop(t *testing.T) {
	s, err := Count(strings.NewReader("The cat and the hat and THE bat\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []WordCount{{"the", 3}, {"and", 2}, {"bat", 1}}
	if got := s.Top(3); !reflect.DeepEqual(got, want) {
		t.Fatalf("Top(3) = %v, want %v", got, want)
	}
	if got := s.Top(-1); len(got) != 5 {
		t.Fatalf("Top(-1) = %v, want all 5 words", got)
	}
}
