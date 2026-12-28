package rules

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const file = `rules:
  - name: every-task
    skills: [repo-map]
    core: ["Take the test command from CI."]
  - name: migration
    repos: ["shop/*"]
    kinds: [migration]
    paths: ["db/**"]
    skills: [safe-migration]
    core: ["Add first, remove later."]
    checks: [tests, report]
    base: master
`

func TestRulesAreChosenByRepoKindAndPath(t *testing.T) {
	s, err := Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	names := func(s Set) string {
		var out []string
		for _, r := range s {
			out = append(out, r.Name)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct{ repo, kind, now, later string }{
		{"shop/api", "migration", "every-task migration", ""},
		{"shop/api", "", "every-task", "migration"},
		{"shop/api", "frontend", "every-task", "migration"},
		{"blog", "migration", "every-task", ""},
	} {
		now, later := s.For(c.repo, c.kind)
		if names(now) != c.now || names(later) != c.later {
			t.Errorf("%s %s: now %q later %q", c.repo, c.kind, names(now), names(later))
		}
	}
	now, later := s.For("shop/api", "")
	b := Brief(now, later)
	for _, want := range []string{"- Take the test command", "Read these skills before your first edit: ~/.claude/skills/repo-map/SKILL.md",
		"If you change db/**: first read ~/.claude/skills/safe-migration/SKILL.md. Checked then: tests, report.", "Check tests: "} {
		if !strings.Contains(b, want) {
			t.Errorf("no %q in:\n%s", want, b)
		}
	}
	if later[0].Skills[0] != "safe-migration" || now[0].Skills[0] != "repo-map" {
		t.Fatal("Brief changed the rules")
	}
	if Brief(nil, nil) != "" {
		t.Fatal("words with no rules")
	}
	is := func(p, n string) bool { return p == "db/**" && strings.HasPrefix(n, "db/") }
	if got := later.Touched([]string{"README.md", "db/1.sql"}, is); len(got) != 1 {
		t.Fatalf("touched: %+v", got)
	}
	if got := later.Touched([]string{"README.md"}, is); len(got) != 0 {
		t.Fatalf("touched: %+v", got)
	}
}

func TestARuleThatWouldNotWorkIsRefused(t *testing.T) {
	for name, in := range map[string]string{
		"unknown field":  "rules: [{name: a, skill: [x]}]",
		"unknown check":  "rules: [{name: a, kinds: [k], checks: [test]}]",
		"checks for all": "rules: [{name: a, checks: [tests]}]",
		"nothing":        "rules: [{name: a, kinds: [k]}]",
		"no name":        "rules: [{skills: [x]}]",
		"twice":          "rules: [{name: a, skills: [x]}, {name: a, skills: [x]}]",
		"bad glob":       "rules: [{name: a, paths: ['db/[x'], skills: [x]}]",
		"half stars":     "rules: [{name: a, paths: ['db/**.sql'], skills: [x]}]",
		"skill's name":   "rules: [{name: a, skills: ['../x']}]",
		"a long core":    "rules: [{name: a, core: [a, b, c, d, e, f]}]",
	} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}

func TestALibraryThatWentAwayIsNotOneWithoutRules(t *testing.T) {
	d := t.TempDir()
	if s, err := Load([]string{d}); err != nil || len(s) != 0 {
		t.Fatalf("%v %v", s, err)
	}
	if _, err := Load([]string{filepath.Join(d, "gone")}); err == nil {
		t.Fatal("a missing library went unnoticed")
	}
	if err := os.WriteFile(filepath.Join(d, FileName), []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	if s, err := Load([]string{d}); err != nil || len(s) != 2 || !slices.Equal(s.Kinds(), []string{"migration"}) || s.Base() != "master" {
		t.Fatalf("%v %v", s, err)
	}
}
