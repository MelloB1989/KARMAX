package tui

import "testing"

func TestCleanTextDropsEscapesAndControlBytes(t *testing.T) {
	for _, c := range []struct {
		name, in   string
		multi, log bool
		want       string
	}{
		{"conceal", "a\x1b[8mhidden\x1b[0m b", false, false, "ahidden b"},
		{"tmux passthrough", "x\x1bPtmux;\x1b\x1b]52;c;ZXZpbA==\x07\x1b\\y", false, false, "xy"},
		{"osc 8 link", "\x1b]8;;https://example.com\x1b\\click\x1b]8;;\x1b\\", false, false, "click"},
		{"osc with bel", "\x1b]0;title\x07rest", false, false, "rest"},
		{"title newline", "first\nsecond", false, false, "first"},
		{"text newline", "first\r\nsecond\b", true, false, "first\nsecond"},
		{"c1 csi", "a\u009b2Jb", true, false, "a2Jb"},
		{"tab", "a\tb", false, false, "a    b"},
		{"bell and del", "a\x07\x7fb", false, false, "ab"},
		{"wide", "日本 ✓", false, false, "日本 ✓"},
		{"log keeps sgr", "\x1b[1;32mok\x1b[0m\x1b[2J\x1b]8;;x\x1b\\", true, true, "\x1b[1;32mok\x1b[0m"},
		{"log drops cursor moves", "a\x1b[10;10Hb\x1b[?25l", true, true, "ab"},
	} {
		got := cleanText(c.in, c.multi)
		if c.log {
			got = cleanLog(c.in)
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
