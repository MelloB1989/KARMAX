package selfcare

import (
	"os"
	"strings"
	"testing"
)

func TestThePromptIsAddedOnlyWhenSwitchedOn(t *testing.T) {
	for _, v := range []string{"", "0", "off", "maybe"} { // switches-same: on and true are on
		t.Setenv("KARMAX_SELFCHECK", v)
		for _, p := range []string{"", "You are X.\n"} {
			if got := AppendPrompt(p); got != p {
				t.Errorf("KARMAX_SELFCHECK=%q turned %q into %q", v, p, got)
			}
		}
	}
	t.Setenv("KARMAX_SELFCHECK", "1")
	if got := AppendPrompt(""); !strings.HasPrefix(got, "**You maintain yourself.**") {
		t.Errorf("without a prompt of its own: %q", got)
	}
	if got := AppendPrompt("You are X.\n"); !strings.HasPrefix(got, "You are X.\n\n**You maintain yourself.**") {
		t.Errorf("after a prompt: %q", got)
	}
}

// The words are the design's, which the operator agreed to.
func TestThePromptIsTheOneInTheDesign(t *testing.T) {
	doc, err := os.ReadFile("../../docs/superpowers/specs/2026-12-23-memory-and-work-items-design.md")
	if err != nil {
		t.Fatal(err)
	}
	var quoted []string
	for _, l := range strings.Split(string(doc), "\n") {
		if q, ok := strings.CutPrefix(l, ">"); ok {
			quoted = append(quoted, q)
		}
	}
	words := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	if !strings.Contains(words(strings.Join(quoted, "\n")), words(prompt)) {
		t.Error("the prompt and section 7 of the design differ")
	}
}
