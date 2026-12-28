// Package rules reads the file that says which work gets which skills and must pass which checks: by repository, kind
// of task and paths changed. fleetd applies it when it hands a task out, and again on the change that came of it.
package rules

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/MelloB1989/karmax/fleet/internal/skills"
)

// FileName is the rules file of a library directory, beside its skills.
const FileName = "rules.yaml"

// The checks a rule can require.
const (
	CheckTests   = "tests"   // a source change brings a test, and none is switched off
	CheckBrowser = "browser" // a browser run passed on this commit
	CheckJob     = "job"     // a job of the task ended 0 on this commit
	CheckReport  = "report"  // the report names its commit, tests and proof
)

// Checks is every check a rule can require.
var Checks = []string{CheckTests, CheckBrowser, CheckJob, CheckReport}

// Rule gives work its skills and checks. It is about a repository's every task, unless it names kinds or paths: then
// about a task of one of those kinds, or a change that touches one of those paths.
type Rule struct {
	Name  string   `yaml:"name"`
	Repos []string `yaml:"repos"` // globs of the repo's path under the code directory; none is every repo
	Kinds []string `yaml:"kinds"`
	Paths []string `yaml:"paths"` // globs, ** any number of directories
	// Skills are installed in the agent; Core is the few lines of them that go into the brief itself.
	Skills []string `yaml:"skills"`
	Core   []string `yaml:"core"`
	Checks []string `yaml:"checks"`
	// Base is the branch a change in the repo is compared with, for a task of no project; default main.
	Base string `yaml:"base"`
}

// Set is the rules in force, in order.
type Set []Rule

const (
	maxFile = 256 << 10
	maxCore = 5   // lines of one rule
	maxLine = 300 // bytes of one line
)

// Load reads each directory's rules file, in order; a directory without one has none.
func Load(dirs []string) (Set, error) {
	var out Set
	for _, d := range dirs {
		file := filepath.Join(d, FileName)
		b, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			if _, derr := os.Stat(d); derr != nil {
				return nil, fmt.Errorf("skills library: %w", derr) // a library that went away is not one without rules
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		s, err := Parse(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		out = append(out, s...)
	}
	return out, nil
}

// Parse reads a rules file. An unknown field, check or a rule that would do nothing is an error: a rule that does not
// apply must not look as if it did.
func Parse(b []byte) (Set, error) {
	if len(b) > maxFile {
		return nil, fmt.Errorf("over %d bytes", maxFile)
	}
	var f struct {
		Rules Set `yaml:"rules"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	var errs []error
	seen := map[string]bool{}
	for i, r := range f.Rules {
		bad := func(format string, a ...any) {
			errs = append(errs, fmt.Errorf("rule %d (%s): %s", i+1, r.Name, fmt.Sprintf(format, a...)))
		}
		if r.Name == "" || seen[r.Name] {
			bad("needs a name of its own")
		}
		seen[r.Name] = true
		if len(r.Skills) == 0 && len(r.Checks) == 0 && len(r.Core) == 0 {
			bad("gives nothing: want skills, core or checks")
		}
		// Without this a survey of the repo, which changes nothing, would be held to a change's checks.
		if len(r.Checks) > 0 && len(r.Kinds) == 0 && len(r.Paths) == 0 {
			bad("checks need kinds or paths, or every task in the repo owes them, one that only reads too")
		}
		for _, c := range r.Checks {
			if !slices.Contains(Checks, c) {
				bad("check %q: want one of %s", c, strings.Join(Checks, ", "))
			}
		}
		for _, s := range r.Skills {
			if !skills.Name.MatchString(s) {
				bad("%q is not a skill's name", s)
			}
		}
		for _, k := range r.Kinds {
			if !skills.Name.MatchString(k) {
				bad("%q is not a kind's name", k)
			}
		}
		for _, p := range r.Repos {
			if _, err := path.Match(p, ""); err != nil || p == "" {
				bad("repo pattern %q is no glob", p)
			}
		}
		for _, p := range r.Paths {
			for _, part := range strings.Split(p, "/") {
				if _, err := path.Match(part, ""); err != nil || p == "" || part != "**" && strings.Contains(part, "**") {
					bad("path pattern %q is no glob", p)
					break
				}
			}
		}
		if len(r.Core) > maxCore {
			bad("%d core lines, at most %d: the rest belongs in the skill", len(r.Core), maxCore)
		}
		for _, l := range r.Core {
			if strings.TrimSpace(l) == "" || len(l) > maxLine || strings.ContainsAny(l, "\r\n") {
				bad("a core line is one line of 1 to %d bytes", maxLine)
			}
		}
	}
	return f.Rules, errors.Join(errs...)
}

// Kinds is every kind a rule names, sorted.
func (s Set) Kinds() []string {
	var out []string
	for _, r := range s {
		out = append(out, r.Kinds...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (r Rule) inRepo(repo string) bool {
	return len(r.Repos) == 0 || slices.ContainsFunc(r.Repos, func(p string) bool { ok, _ := path.Match(p, repo); return ok })
}

// For splits the rules of a repo for a task of a kind: those about it already, and those that will be once its change
// touches one of their paths.
func (s Set) For(repo, kind string) (now, later Set) {
	for _, r := range s {
		switch {
		case !r.inRepo(repo):
		case len(r.Kinds) == 0 && len(r.Paths) == 0, kind != "" && slices.Contains(r.Kinds, kind):
			now = append(now, r)
		case len(r.Paths) > 0:
			later = append(later, r)
		}
	}
	return now, later
}

// Touched are the rules one of paths falls under, as match reads a glob.
func (s Set) Touched(paths []string, match func(pattern, name string) bool) Set {
	var out Set
	for _, r := range s {
		if slices.ContainsFunc(r.Paths, func(p string) bool {
			return slices.ContainsFunc(paths, func(n string) bool { return match(p, n) })
		}) {
			out = append(out, r)
		}
	}
	return out
}

// Skills is every skill the rules give, each once.
func (s Set) Skills() []string { return s.each(func(r Rule) []string { return r.Skills }) }

// Checks is every check the rules require, each once.
func (s Set) Checks() []string { return s.each(func(r Rule) []string { return r.Checks }) }

func (s Set) each(of func(Rule) []string) []string {
	var out []string
	for _, r := range s {
		for _, x := range of(r) {
			if !slices.Contains(out, x) {
				out = append(out, x)
			}
		}
	}
	return out
}

// Base is the branch the rules compare a change with, "" when none says.
func (s Set) Base() string {
	for _, r := range s {
		if r.Base != "" {
			return r.Base
		}
	}
	return ""
}

var proof = map[string]string{
	CheckTests:   "a source change brings a test, or a commit trailer \"No-Tests: <reason>\"; no new .skip or .only",
	CheckBrowser: "a job on your final commit leaves the artifact browser-results.json (Playwright's json report): at least one test passed, none failed",
	CheckJob:     "the tests line of your report names a job (fleetctl job run) that ended 0 on your final commit, its worktree committed clean",
	CheckReport:  "your report has the branch with its commit, a tests line and the proof",
}

// Brief is what a task's brief says of the rules: their core lines, the skills by file (a session that runs already
// lists a new skill only some seconds later), and what is checked. "" with no rules.
func Brief(now, later Set) string {
	if len(now)+len(later) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("How this work is done here. fleetd chose this by rule, and checks the change itself against the same rules.\n")
	list := func(names []string) string {
		for i, n := range names {
			names[i] = "~/.claude/skills/" + n + "/SKILL.md"
		}
		return strings.Join(names, ", ")
	}
	for _, r := range now {
		for _, l := range r.Core {
			b.WriteString("- " + l + "\n")
		}
	}
	if s := now.Skills(); len(s) > 0 {
		b.WriteString("Read these skills before your first edit: " + list(s) + "\n")
	}
	for _, r := range later {
		b.WriteString("If you change " + strings.Join(r.Paths, ", ") + ":")
		if len(r.Skills) > 0 {
			b.WriteString(" first read " + list(slices.Clone(r.Skills)) + ".")
		}
		if len(r.Checks) > 0 {
			b.WriteString(" Checked then: " + strings.Join(r.Checks, ", ") + ".")
		}
		b.WriteString("\n")
		for _, l := range r.Core {
			b.WriteString("  - " + l + "\n")
		}
	}
	for _, c := range slices.Concat(now, later).Checks() {
		b.WriteString("Check " + c + ": " + proof[c] + ".\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
