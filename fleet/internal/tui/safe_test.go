package tui

import (
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestOnlySGR(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"plain, Größe ✓\nnext":                                     "plain, Größe ✓\nnext",
		"\x1b[1;38;2;1;2;3mred\x1b[m \x1b[4:3mwave\x1b[0m":         "\x1b[1;38;2;1;2;3mred\x1b[m \x1b[4:3mwave\x1b[0m",
		"a\x1b[2Jb\x1b[10;1Hc":                                     "abc",
		"a\x1b]52;c;Zm9v\ab":                                       "ab",
		"a\x1b]0;title\x1b\\b":                                     "ab",
		"\x1b]8;;https://evil.example.com\x1b\\link\x1b]8;;\x1b\\": "link",
		"a\x1b]52;c;never ended\nnext line":                        "a\nnext line",
		"a\u009b2Jb\u0085c\x9bd":                                   "a2Jbcd",
		"a\u202eb\u2066c\u2069":                                    "abc",
		"a\rb\bc\x00\td\x7f":                                       "abc    d",
		"end\x1b":                                                  "end",
		"\x1b[?25lx\x1b[>4;1mx":                                    "xx",
	} {
		if got := OnlySGR(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func FuzzOnlySGR(f *testing.F) {
	f.Add("a\x1b\x1b[31m]52;c;x\a")
	f.Add("\x1b[3\x1b[2J1mx")
	f.Fuzz(func(t *testing.T, s string) {
		got := OnlySGR(s)
		if !safe(got) {
			t.Fatalf("%q gives %q", s, got)
		}
		for _, r := range ansi.Strip(got) {
			if r != '\n' && Unsafe(r) {
				t.Fatalf("%q gives %q", s, got)
			}
		}
	})
}
