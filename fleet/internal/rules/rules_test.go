package rules

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/skills"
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

func TestOnlyTheCommandsARuleNamesCount(t *testing.T) {
	s, err := Parse([]byte(`rules:
  - name: exact
    kinds: [k]
    checks: [job]
    commands: ["go test -race ./...", "cd web && npm test"]
  - name: pattern
    kinds: [k]
    checks: [job]
    command_patterns: ['go test( -race)? \./\.\.\.', 'npm (run )?test', '(cd web && )?make .*']
`))
	if err != nil {
		t.Fatal(err)
	}
	for cmd, want := range map[string][2]bool{
		"go test -race ./...":                {true, true},
		"  go test -race ./...\n":            {true, true},
		"go test ./...":                      {false, true},
		"cd web && npm test":                 {true, false},
		"cd web && make check":               {false, true},
		"cd other && make check":             {false, false},
		"make check || true":                 {false, false},
		"make check; true":                   {false, false},
		"make check\ntrue":                   {false, false},
		"make check & true":                  {false, false},
		"make $(true)":                       {false, false},
		"make `true`":                        {false, false},
		"cd web && make check && true":       {false, false},
		"true":                               {false, false},
		"true # go test -race ./...":         {false, false},
		"go test -race ./... || true":        {false, false},
		"go test -race ./...; true":          {false, false},
		"go test -race ./cart":               {false, false},
		"go test -race -run Nothing ./...":   {false, false},
		"echo go test -race ./...":           {false, false},
		"cd other && go test -race ./...":    {false, false},
		"go test -race ./... -skip Anything": {false, false},
		"":                                   {false, false},
	} {
		if got := [2]bool{s[0].Counts(cmd), s[1].Counts(cmd)}; got != want {
			t.Errorf("%q: exact, pattern = %v, want %v", cmd, got, want)
		}
	}
	if b := Brief(s, nil); !strings.Contains(b, "For rule exact only a job counts whose command is `go test -race ./...`, or `cd web && npm test`.") {
		t.Errorf("the brief does not name them:\n%s", b)
	}
	if (Rule{Patterns: []string{"a)|(?:.*"}}).Counts("true") {
		t.Error("a pattern broke out of its anchors")
	}
}

func TestWhatTheRulesMayHaveMissedIsSaid(t *testing.T) {
	s := Set{{Name: "a", Repos: []string{"shop"}, Kinds: []string{"backend"}, Paths: []string{"x/**"}, Checks: []string{CheckJob}, Patterns: []string{"go test .*"}},
		{Name: "b", Repos: []string{"docs"}, Paths: []string{"**"}}}
	for in, want := range map[[2]string]string{{"shop", "backend"}: "", {"shop", ""}: "no kind", {"Shop", ""}: "no rule is about", {"Shop", "backend"}: "no rule is about", {"docs", ""}: ""} {
		if got := s.Missed(in[0], in[1]); (got == "") != (want == "") || !strings.Contains(got, want) {
			t.Errorf("%v: %q, want %q", in, got, want)
		}
	}
	if w := s.Warnings(); len(w) != 1 || !strings.Contains(w[0], "go test .*") {
		t.Errorf("warnings: %v", w)
	}
}

func TestARuleThatWouldNotWorkIsRefused(t *testing.T) {
	for name, in := range map[string]string{
		"two documents":  "rules: []\n---\nrules: [{name: a, skills: [x]}]",
		"unknown field":  "rules: [{name: a, skill: [x]}]",
		"unknown check":  "rules: [{name: a, kinds: [k], checks: [test]}]",
		"checks for all": "rules: [{name: a, checks: [tests]}]",
		"nothing":        "rules: [{name: a, kinds: [k]}]",
		"no name":        "rules: [{skills: [x]}]",
		"twice":          "rules: [{name: a, skills: [x]}, {name: a, skills: [x]}]",
		"bad glob":       "rules: [{name: a, paths: ['db/[x'], skills: [x]}]",
		"half stars":     "rules: [{name: a, paths: ['db/**.sql'], skills: [x]}]",
		"skill's name":   "rules: [{name: a, skills: ['../x']}]",
		"no job check":   "rules: [{name: a, kinds: [k], checks: [tests], commands: [make]}]",
		"empty command":  "rules: [{name: a, kinds: [k], checks: [job], commands: ['']}]",
		"bad pattern":    "rules: [{name: a, kinds: [k], checks: [job], command_patterns: ['a)|(b']}]",
		"any command":    "rules: [{name: a, kinds: [k], checks: [job], command_patterns: ['.+']}]",
		"a long core":    "rules: [{name: a, core: [a, b, c, d, e, f]}]",
	} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}

// The library KARMAX ships: its example's rules name only skills it has, each small enough to be read whole.
func TestTheShippedLibraryHoldsWhatItsExampleNames(t *testing.T) {
	lib := filepath.Join("..", "..", "..", "packaging", "fleet", "library")
	b, err := os.ReadFile(filepath.Join(lib, "rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Parse(b)
	if err != nil || len(s.Warnings()) > 0 {
		t.Fatal(err, s.Warnings())
	}
	var have []string
	for _, k := range (&skills.Registry{Dirs: []string{lib}}).List() {
		have = append(have, k.Name)
		if fi, err := os.Stat(filepath.Join(lib, k.Name, "SKILL.md")); err != nil || fi.Size() > 6<<10 {
			t.Errorf("%s: over 6 KB, or %v", k.Name, err)
		}
	}
	named := s.Skills()
	slices.Sort(named)
	if !slices.Equal(have, named) || len(have) != 7 {
		t.Fatalf("the library has %v, its example names %v", have, named)
	}
	for _, c := range Checks {
		if !slices.Contains(s.Checks(), c) {
			t.Errorf("the example shows no %s check", c)
		}
	}
}

func TestALibraryThatWentAwayIsNotOneWithoutRules(t *testing.T) {
	d := t.TempDir()
	for name, text := range map[string]string{"": "", "rules.yaml": "# later\n", "rules.yml": file, "rules.yaml ": "rules:\n"} {
		d := t.TempDir()
		if name = strings.TrimSpace(name); name != "" {
			if err := os.WriteFile(filepath.Join(d, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if s, err := Load([]string{d}); err == nil {
			t.Errorf("%q with %q: %v and no error", name, text, s)
		}
	}
	if s, err := Load(nil); err != nil || len(s) != 0 {
		t.Fatalf("no library: %v %v", s, err)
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
