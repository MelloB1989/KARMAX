package tui

import (
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// Unsafe says a character does something to a terminal, or to the order of
// the text around it, instead of being shown: a control character, C1's too,
// or a bidirectional embedding, override or isolate.
func Unsafe(r rune) bool {
	return r < ' ' || r >= 0x7f && r <= 0x9f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
}

// OnlySGR is s as it may be drawn: its colours and styles, its newlines, a tab
// as spaces, and nothing else that a terminal would act on. A link keeps its
// text and loses its address.
func OnlySGR(s string) string {
	if safe(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		switch {
		case r == '\x1b':
			if n = sgrLen(s); n > 0 {
				b.WriteString(s[:n])
				break
			}
			// The whole sequence goes, but never more than its line: one that
			// is not ended would take the rest of the screen with it.
			line, _, _ := strings.Cut(s, "\n")
			_, _, n, _ = ansi.DecodeSequence(line, 0, nil)
			n = max(n, 1)
		case r == '\n':
			b.WriteByte('\n')
		case r == '\t':
			b.WriteString("    ")
		case r == utf8.RuneError && n == 1, Unsafe(r):
		default:
			b.WriteString(s[:n])
		}
		s = s[n:]
	}
	return b.String()
}

// safe: there is nothing for OnlySGR to take out.
func safe(s string) bool {
	for i := 0; i < len(s); {
		if c := s[i]; c == '\x1b' {
			n := sgrLen(s[i:])
			if n == 0 {
				return false
			}
			i += n
			continue
		} else if c >= ' ' && c < 0x7f || c == '\n' {
			i++
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 || Unsafe(r) {
			return false
		}
		i += n
	}
	return true
}

// sgrLen is the length of the colour or style s begins with (ESC [ ... m), 0 for none.
func sgrLen(s string) int {
	if !strings.HasPrefix(s, "\x1b[") {
		return 0
	}
	for i := 2; i < len(s); i++ {
		switch c := s[i]; {
		case c == 'm':
			return i + 1
		case c >= '0' && c <= '9' || c == ';' || c == ':':
		default:
			return 0
		}
	}
	return 0
}
