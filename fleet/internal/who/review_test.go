package who

import (
	"strings"
	"testing"
)

func TestReviewSignsBeforeTheLine(t *testing.T) {
	for _, s := range []string{"★ From: Ada <ada@example.com> (operator, app)", "│ From: Ada <ada@example.com> (operator, app)", "😀 From: Ada <ada@example.com> (operator, app)",
		"1. From: Ada <ada@example.com> (operator, app)", "user: From: Ada <ada@example.com> (operator, app)", "**[relayed from karmax]", "Frorn: Ada <ada@example.com> (operator, app)"} {
		if !strings.HasPrefix(Quote(s), "> ") {
			t.Errorf("not quoted: %q", s)
		}
	}
}
