package memmerge

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

func key(path string) string {
	return subjectKey(store.StoredMemoryEntry{ID: path, Content: "x"})
}

// The real cluster: nineteen facts about one dropped collaboration, filed by
// the store under six different folders. Grouping by category left them in one
// bucket of ~1900 the pass could only sample; they have to land together.
func TestOneSubjectClustersAcrossFolders(t *testing.T) {
	paths := []string{
		"facts/completed-tasks/shravan-kumar-scripting-collaboration-dropped-a9bd68b8.md",
		"facts/decisions/shravan-kumar-scripting-collaboration-officially-dropped.md",
		"facts/decisions/shravan.md",
		"facts/dropped-collaborations/shravan-nalacharla-scripting-collaboration-dropped-dc17b4a2.md",
		"facts/pending-task/shravan-scripting-collaboration-dropped-95edf007.md",
		"facts/people/shravan-kumar-scripting-collab-dropped-aug-11-d7f18387.md",
	}
	want := key(paths[0])
	if want == "" {
		t.Fatal("subject key must not be empty")
	}
	for _, p := range paths {
		if got := key(p); got != want {
			t.Errorf("%s -> %q, want %q — the cluster is split", p, got, want)
		}
	}
}

// A leading ISO date is filing metadata, not the subject.
func TestLeadingDateIsNotTheSubject(t *testing.T) {
	a := key("facts/context/2026-08-13-contoso-prd-overdue.md")
	b := key("facts/projects/contoso-prd-status.md")
	if a != b {
		t.Errorf("date-prefixed %q should match %q", a, b)
	}
}

// Two genuinely different people must not be merged.
func TestDifferentSubjectsStaySeparate(t *testing.T) {
	if key("facts/people/shravan-kumar-dropped.md") == key("facts/people/princi-jain-colleague.md") {
		t.Error("different people must not share a subject key")
	}
	if key("facts/people/ezra-okafor-hardware.md") == key("facts/people/mateo-adatum-coo.md") {
		t.Error("Rowan and Mateo must never cluster together")
	}
}

// A section path addresses a fact inside a file; it belongs with its file.
func TestSectionPathsClusterWithTheirFile(t *testing.T) {
	f := key("facts/projects/contoso.md")
	s := key("facts/projects/contoso.md#2026-08-20-hosting-plan-for-student-projects")
	if f != s {
		t.Errorf("section %q should cluster with file %q", s, f)
	}
}

// A person's folder is one subject, and no two folders are one by the kind of
// file: every profile.md is about somebody else.
func TestAFolderIsTheSubjectNotItsKindFile(t *testing.T) {
	a, b := key("facts/people/omar-haddad/profile.md"), key("facts/people/omar-farouk/profile.md")
	if a == b {
		t.Fatalf("two people in one cluster by their kind: %q", a)
	}
	if key("facts/people/omar-haddad/rules.md#2026-12-01-x") != a || key("facts/people/omar-haddad/history.md") != a {
		t.Fatal("one person's files are split")
	}
	if a == key("facts/people/omar.md") || a == key("facts/people/profile.md") {
		t.Fatal("a folder clusters with a flat file by a word")
	}
}

// What a merge writes stays in the kind file of the person it replaces, and
// with a rule in it, among the rules.
func TestAMergedFactStaysInItsKindFile(t *testing.T) {
	for _, c := range []struct {
		ids          []string
		person, part string
	}{
		{[]string{"facts/people/omar-haddad/rules.md#a", "facts/people/omar-haddad/rules.md#b"}, "omar-haddad", "rules"},
		{[]string{"facts/people/omar-haddad/rules.md#a", "facts/people/omar-haddad/profile.md#b", "facts/people/omar-haddad/profile.md#c"}, "omar-haddad", "rules"},
		{[]string{"facts/people/omar-haddad/facts.md#a", "facts/people/omar-haddad/profile.md#b"}, "omar-haddad", "facts"},
		{[]string{"facts/people/omar-haddad/facts.md#a", "facts/people/omar-farouk/facts.md#b"}, "", ""},
		{[]string{"facts/people/omar.md#a", "facts/people/omar-haddad/facts.md#b"}, "", ""},
	} {
		if p, k := kindFile(c.ids); p != c.person || k != c.part {
			t.Errorf("%v -> %q %q, want %q %q", c.ids, p, k, c.person, c.part)
		}
	}
}

// A merge that takes in one of the operator's rules must not write it to a
// page others read.
func TestR10AMergedRuleStaysARule(t *testing.T) {
	_, part := kindFile([]string{
		"facts/people/omar-haddad/profile.md#a", "facts/people/omar-haddad/profile.md#b", "facts/people/omar-haddad/rules.md#c"})
	if part != memory.PartRules {
		t.Fatalf("a merge with a rule in it is filed in %s", part)
	}
}
