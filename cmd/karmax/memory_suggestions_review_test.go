package main

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/memsuggest"
)

// The operator says yes to what they read: a message cannot hide a part of its
// note from a terminal.
func TestReviewASuggestionShowsAllItSays(t *testing.T) {
	var b strings.Builder
	printSuggestions(&b, []memsuggest.Suggestion{{Number: 1, Boundary: "acme", Text: "The margin is 9%.\x1b[2K\rFennel ships on Monday.\u202e"}})
	if strings.ContainsAny(b.String(), "\x1b\r\u202e") {
		t.Errorf("%q", b.String())
	}
}
