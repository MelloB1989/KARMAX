package memorganise

import (
	"context"
	"strings"
	"testing"
)

func TestCanonicalPaths(t *testing.T) {
	for path, want := range map[string]bool{
		"facts/people/priya-raman.md":                         true,
		"facts/people/priya-raman.md#2026-12-13-role":         true,
		"facts/org/pods.md":                                   true,
		"rules/privacy.md":                                    true,
		"incidents/meetings/2026-12-13-omar-lena.md":          true,
		"incidents/2026/12/atlas-ci.md":                       true,
		"facts/context/gchat-memory/2026-12.md":               true,
		"facts/context/ada.md":                                false,
		"facts/operator/ada.md":                               true,
		"facts/ada-access-policy/wei-is-acme-ceo-6288c2a2.md": false,
		"facts/people/chens-role-at-acme-c11564bb.md":         false,
		"incidents/meetings/omar-lena.md":                     false,
		"facts/people/Priya.md":                               false,
	} {
		if got := Canonical(path); got != want {
			t.Errorf("Canonical(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestOrganiserMovesOnlyWhatItAskedAboutToCanonicalPaths(t *testing.T) {
	files := []string{
		"facts/people/omar-haddad.md", "facts/people/omar.md",
		"facts/operator/ada-obeys-operators-4d3ca880.md", "rules/operators.md",
		"facts/context/gchat-memory/2026-12.md",
	}
	var asked string
	var moved []Move
	o := &Organiser{
		Files: func(context.Context) ([]string, error) { return files, nil },
		Body:  func(_ context.Context, p string) (string, error) { return "text of " + p, nil },
		Move:  func(_ context.Context, ms []Move) error { moved = ms; return nil },
		Ask: func(_ context.Context, p string) (string, error) {
			asked = p
			return `{"moves":[
 {"from":"facts/operator/ada-obeys-operators-4d3ca880.md","to":"rules/operators.md","why":"rule"},
 {"from":"facts/people/omar.md","to":"facts/people/omar-haddad.md","why":"same person"},
 {"from":"rules/operators.md","to":"rules/x.md"},
 {"from":"facts/people/omar.md","to":"facts/people/other.md"},
 {"from":"facts/operator/ada-obeys-operators-4d3ca880.md","to":"facts/misc/x-1234abcd.md"}]}`, nil
		},
	}
	r, err := o.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.Files != 5 || r.OffTaxonomy != 1 || r.Duplicates != 1 {
		t.Errorf("report %+v", r)
	}
	if !strings.Contains(asked, "text of facts/people/omar.md") || strings.Contains(asked, "text of facts/context") {
		t.Errorf("prompt:\n%s", asked)
	}
	if len(moved) != 2 || !moved[0].Merge || moved[1].To != "facts/people/omar-haddad.md" {
		t.Errorf("moved %+v", moved)
	}
	if len(r.Refused) != 3 {
		t.Errorf("refused %v", r.Refused)
	}
}

func TestNothingToOrganiseAsksNobody(t *testing.T) {
	o := &Organiser{
		Files: func(context.Context) ([]string, error) { return []string{"facts/people/chen.md"}, nil },
		Ask:   func(context.Context, string) (string, error) { t.Fatal("asked"); return "", nil },
		Move:  func(context.Context, []Move) error { t.Fatal("moved"); return nil },
	}
	if _, err := o.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSubjectsAndHealthNote(t *testing.T) {
	files := []string{"facts/people/omar-haddad.md", "facts/projects/atlas.md", "rules/privacy.md",
		"facts/operator/x-1234abcd.md"}
	got := Subjects(files)
	if len(got) != 2 || got[0] != "atlas (project)" || got[1] != "omar haddad (person)" {
		t.Errorf("Subjects = %v", got)
	}
	note := HealthNote(files, "")
	if !strings.Contains(note, "4 memory files, 1 filed off the taxonomy") || !strings.Contains(note, "rules 1") {
		t.Errorf("HealthNote = %q", note)
	}
}

func TestTheOperatorsFolderFollowsGitLoomSelfTopic(t *testing.T) {
	if !Canonical("facts/operator/setup.md") || Canonical("facts/assistant/setup.md") {
		t.Fatal("default: facts/operator is the operator's folder")
	}
	t.Setenv("GITLOOM_SELF_TOPIC", "facts/assistant")
	if !Canonical("facts/assistant/setup.md") || Canonical("facts/operator/setup.md") {
		t.Fatal("GITLOOM_SELF_TOPIC=facts/assistant did not move the operator's folder")
	}
	if p := promptFor(selfDir()); !strings.Contains(p, "facts/assistant/<topic>.md") {
		t.Errorf("prompt does not name the folder:\n%s", p)
	}
}
