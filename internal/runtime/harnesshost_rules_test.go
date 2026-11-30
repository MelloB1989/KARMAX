package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The operator's own rules reach every session KARMAX starts, and survive the
// brief being rebuilt from code on every start; with no file, nothing is said.
func TestTheOperatorsRulesAreInTheSharedBrief(t *testing.T) {
	dir := t.TempDir()
	if got := operatorRules(dir, nil); got != "" {
		t.Fatalf("rules with no file: %q", got)
	}
	os.WriteFile(filepath.Join(dir, operatorRulesFile), []byte("# Accounts\nNever mix the Acme and Globex calendars.\n```\n# not a heading\n```\n"), 0o600)
	rules := operatorRules(dir, nil)
	if err := writeRootBriefWith(dir, "", rules+"## Machines\n\nheavy work elsewhere"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	brief := string(b)
	for _, want := range []string{"## The operator's rules\n", "### Accounts\n", "Never mix the Acme and Globex calendars.", "# not a heading", "## Machines"} {
		if !strings.Contains(brief, want) {
			t.Errorf("the brief lacks %q", want)
		}
	}
	if strings.Index(brief, "The operator's rules") > strings.Index(brief, "## Machines") {
		t.Error("the rules come after the machines")
	}
	// Rebuilt: the same file gives the same brief.
	if err := writeRootBriefWith(dir, "", operatorRules(dir, nil)+"## Machines\n\nheavy work elsewhere"); err != nil {
		t.Fatal(err)
	}
	if b2, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md")); string(b2) != brief {
		t.Error("rebuilding changed the brief")
	}
}
