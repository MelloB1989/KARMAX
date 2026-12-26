package memory

import (
	"strings"
	"testing"
)

// GitLoom's metadata line stays with its section when a document is split
// and written back, and is in no fact's words, hash or comparison.
func TestAFactMetaLineGoesWithItsSection(t *testing.T) {
	doc := "Omar Haddad, colleague.\n\n## 2026-12-01 — Omar Haddad leads payments\n<!-- fact kind=profile id=a1 -->\nOmar Haddad leads payments.\n\n## 2026-12-02 — Omar Haddad likes tea\nOmar Haddad likes tea."
	facts := splitFacts(doc)
	if len(facts) != 3 || facts[1].meta != "<!-- fact kind=profile id=a1 -->" || facts[1].body != "Omar Haddad leads payments." {
		t.Fatalf("%+v", facts)
	}
	back := joinFacts(facts)
	if again := splitFacts(back); len(again) != 3 || again[1] != facts[1] || !strings.Contains(back, "payments\n<!-- fact kind=profile id=a1 -->\n\nOmar") {
		t.Fatalf("written back as\n%s", back)
	}
	if factHash(facts[1].text()) != factHash("Omar Haddad leads payments.") ||
		factHash("<!-- fact kind=profile id=b2 -->\nOmar Haddad leads payments.") != factHash("Omar Haddad leads payments.") {
		t.Fatal("the metadata line is part of the hash")
	}
	// Removing another fact keeps the line under its own section.
	kept, ok := removeFacts(doc, []string{"Omar Haddad likes tea."})
	if !ok || !strings.Contains(kept, "## 2026-12-01 — Omar Haddad leads payments\n<!-- fact kind=profile id=a1 -->\n\nOmar Haddad leads payments.") {
		t.Fatalf("%v\n%s", ok, kept)
	}
	// Correcting the fact keeps the line with it.
	fixed, ok := replaceFacts(doc, []string{"Omar Haddad leads payments."}, "Omar Haddad leads billing.", "2026-12-03 — Omar Haddad leads billing")
	if !ok || !strings.Contains(fixed, "## 2026-12-03 — Omar Haddad leads billing\n<!-- fact kind=profile id=a1 -->\n\nOmar Haddad leads billing.") {
		t.Fatalf("%v\n%s", ok, fixed)
	}
	if strings.Contains(WithoutFactMeta(doc), "<!-- fact") || !strings.Contains(WithoutFactMeta(doc), "Omar Haddad leads payments.") {
		t.Fatal(WithoutFactMeta(doc))
	}
	// A comment in the middle of a body is the body's own.
	odd := "## h\nfirst line\n<!-- fact x -->"
	if f := splitFacts(odd); f[0].meta != "" {
		t.Fatalf("%+v", f)
	}
}
