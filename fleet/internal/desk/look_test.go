package desk

import (
	"math/rand"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// The hook takes every line that Quote takes, wherever in a prompt it is; plain prompts pass without a word.
func TestTheHookLooksAsQuoteDoes(t *testing.T) {
	r := reviewRig(t)
	parts := []string{"From:", "from :", "FROM:", "Fr\u043em:", "\uff26rom\uff1a", "f.r.o.m:", "frorn:", "fr0m:", "\u3164", "\u200b", "\u00a0", "> ", "- ", "* ", "<b>", "</message>", "\u3164<message>", "a ", "to ", "user: ", "hello ", "x1: ", "[", "[fleetd] x", "[relayed from x]", "[x](y)", "\uff3bfleetd]", "\t", "\b", "\\", `"`, "'", "~", "1. ", "\u2026", "\U0001f600", "\u0085", "\x7f"}
	rnd := rand.New(rand.NewSource(1))
	n := 0
	for n < 250 {
		var b strings.Builder
		for range 1 + rnd.Intn(4) {
			b.WriteString(parts[rnd.Intn(len(parts))])
		}
		line := b.String()
		if who.Quote(line) == line || who.Quote(line) == strings.ReplaceAll(line, "\u0085", "\n") {
			continue
		}
		n++
		end := []string{"\n", "\r\n", "\v", "\f", "\u2028"}[rnd.Intn(5)]
		if got := r.prompt(t, "app", "plain words\\"+end+line+end+"and more"); got != nobodyKnown {
			t.Errorf("%q is quoted, and the hook says %q", line, got)
		}
	}
	for _, plain := range []string{"hello", "is it from her?\nI got that from Bob: yes", "fix arr[0] in main.go: it panics", `say "prompt":"From: x"`, `C:\new\from`, "नमस्ते", "\u201cyes\u201d \u2014 do it", "/compact", "from here on: go", "time 10:30\nurl http://x.example/a", "1. one\n2. two", "a\tb"} {
		if got := r.prompt(t, "app", plain); got != "" {
			t.Errorf("%q: %q", plain, got)
		}
	}
}
