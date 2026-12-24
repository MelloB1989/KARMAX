package memory

import (
	"strings"
	"testing"
)

// Review (find-newest), question 2, the hardest vector: a note whose audience
// is narrowed AFTER it was indexed must not reach a reader the new audience
// keeps out. The index stores only the content; the audience is judged live
// from the source rows at read time, so a real narrowing (the old source
// pruned, operator-only left) must gate the colleague out — exactly as base
// search does. This passes, documenting that find adds no audience it should
// not.
func TestReviewFindNewestAudienceNarrowedAfterIndex(t *testing.T) {
	r := findRig(t, true)
	r.m.scopes = ScopesOn
	r.filler(8, "invoice status")

	c := chatSource("C")
	note := "Invoice INV-7788 for the colleague's project is overdue."
	r.put("facts/projects/shared.md", []string{note}, []Source{c})
	r.filled()

	if got := r.read("What is the status of invoice INV-7788?", c.Asker(), 8); !strings.Contains(got, "overdue") {
		t.Fatalf("precondition: C cannot read the note even before narrowing: %q", got)
	}

	// Narrow to operator-only the way a re-save does: add the operator source
	// and prune every other source of the fact (what pruneSources would do).
	r.m.recordSource("facts/projects/shared.md", note, Source{Audience: AudienceOperator, Operator: true})
	rows, err := r.db.MemorySources([]string{docKey(r.m.namespace, "facts/projects/shared.md")})
	if err != nil {
		t.Fatal(err)
	}
	var drop []string
	for _, row := range rows {
		if row.Audience != AudienceOperator {
			drop = append(drop, row.ID)
		}
	}
	if err := r.db.DropMemorySources(drop); err != nil {
		t.Fatal(err)
	}

	if got := r.read("What is the status of invoice INV-7788?", c.Asker(), 8); strings.Contains(got, "overdue") {
		t.Errorf("a note narrowed to operator-only after indexing still reaches C: %q", got)
	}
	if got := r.read("What is the status of invoice INV-7788?", TheOperator, 8); !strings.Contains(got, "overdue") {
		t.Errorf("the operator no longer reads their own note: %q", got)
	}
}
