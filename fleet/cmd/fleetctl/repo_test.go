package main

import (
	"io"
	"strings"
	"testing"
)

func TestOnlyTheOperatorAtATerminalTrustsARepo(t *testing.T) {
	for _, c := range []struct {
		session string
		tty     bool
		typed   string
		ok      bool
	}{
		{"operator", true, "app\n", true},
		{"operator", true, "ap\n", false},
		{"operator", true, "", false},
		{"operator", false, "app\n", false},
		{"lead-p1", true, "app\n", false},
		{"cc-1a2b3c4d", true, "app\n", false},
		{"agent-03", true, "app\n", false},
	} {
		err := confirmTrust("app", c.session, c.tty, strings.NewReader(c.typed), io.Discard)
		if (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
