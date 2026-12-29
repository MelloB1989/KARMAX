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
	"regexp"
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
	// Commands and Patterns are the commands whose job counts as proof for the rule's job and browser checks: the
	// exact text, or a regular expression that must match the whole of it (Counts). With neither, any command does.
	Commands []string `yaml:"commands"`
	Patterns []string `yaml:"command_patterns"`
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

// Load reads each directory's rules file, in order. A directory may have none, but not all of them.
func Load(dirs []string) (Set, error) {
	var out Set
	for _, d := range dirs {
		file := filepath.Join(d, FileName)
		b, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			if _, derr := os.Stat(d); derr != nil {
				return nil, fmt.Errorf("skills library: %w", derr) // a library that went away is not one without rules
			}
			if _, derr := os.Lstat(filepath.Join(d, "rules.yml")); derr == nil {
				return nil, fmt.Errorf("%s: it is not read: name it %s", filepath.Join(d, "rules.yml"), FileName)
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
	if len(dirs) > 0 && len(out) == 0 {
		return nil, fmt.Errorf("no rule in %s: nothing would be checked", strings.Join(dirs, ", "))
	}
	return out, nil
}

// Warnings are what the rules allow and probably do not mean to.
func (s Set) Warnings() []string {
	var out []string
	for _, r := range s {
		for _, p := range r.Patterns {
			if strings.Contains(p, ".*") || strings.Contains(p, ".+") {
				out = append(out, fmt.Sprintf("rule %s: the command pattern %q takes anything in one place, also a flag that tests less", r.Name, p))
			}
		}
	}
	return out
}

// Missed says which of the rules for a repo a task of a kind may have missed, "" when none: no rule applies to it, or
// it has no kind and the repo has rules by kind.
func (s Set) Missed(repo, kind string) string {
	now, later := s.For(repo, kind)
	if kind == "" {
		var kinds []string
		for _, r := range s {
			if r.inRepo(repo) {
				kinds = append(kinds, r.Kinds...)
			}
		}
		if slices.Sort(kinds); len(kinds) > 0 {
			return fmt.Sprintf("the task has no kind, and there are rules by kind (%s)", strings.Join(slices.Compact(kinds), ", "))
		}
	}
	if len(now)+len(later) == 0 {
		return fmt.Sprintf("no rule is about the repo %q", repo)
	}
	return ""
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
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("a second YAML document (after ---) would not be read: keep every rule in the first")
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
		if r.NamesCommands() && !slices.Contains(r.Checks, CheckJob) && !slices.Contains(r.Checks, CheckBrowser) {
			bad("commands count for the checks %s and %s, and it requires neither", CheckJob, CheckBrowser)
		}
		for _, c := range r.Commands {
			if strings.TrimSpace(c) == "" {
				bad("an empty command")
			}
		}
		for _, p := range r.Patterns {
			if re, err := regexp.Compile(p); err != nil {
				bad("command pattern %q: %v", p, err)
			} else if re = regexp.MustCompile("^(?:" + p + ")$"); re.MatchString("") || re.MatchString("true") {
				bad("command pattern %q would take the command true", p)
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

// NamesCommands says the rule names the commands that count.
func (r Rule) NamesCommands() bool { return len(r.Commands)+len(r.Patterns) > 0 }

// cdPrefix is what fleetctl job run puts before a command given in a directory below the worktree's top.
var cdPrefix = regexp.MustCompile(`^cd [A-Za-z0-9_./@+-]+ && `)

// Counts says a job's command, as it was recorded, is one the rule names: one of Commands to the letter, or matched
// from end to end by one of Patterns. A command a pattern matches is a single one: with anything in it that chains,
// hides an exit code, redirects or comments out (cmd || true; cmd # x), it does not count, however loose the pattern.
func (r Rule) Counts(cmd string) bool {
	cmd = strings.TrimSpace(cmd)
	if slices.ContainsFunc(r.Commands, func(c string) bool { return strings.TrimSpace(c) == cmd }) {
		return true
	}
	if strings.ContainsAny(cdPrefix.ReplaceAllString(cmd, ""), ";|&<>()`$#\\\r\n") {
		return false
	}
	return slices.ContainsFunc(r.Patterns, func(p string) bool {
		if _, err := regexp.Compile(p); err != nil { // alone first: "a)|(b" is one only between our brackets
			return false
		}
		re, err := regexp.Compile("^(?:" + p + ")$")
		return err == nil && re.MatchString(cmd)
	})
}

// Counted is the commands the rule names, to be read by an agent.
func (r Rule) Counted() string {
	var out []string
	for _, c := range r.Commands {
		out = append(out, "`"+strings.TrimSpace(c)+"`")
	}
	for _, p := range r.Patterns {
		out = append(out, "one command that matches ^(?:"+p+")$")
	}
	return strings.Join(out, ", or ")
}

// Requiring are the rules with a check.
func (s Set) Requiring(c string) Set {
	return slices.DeleteFunc(slices.Clone(s), func(r Rule) bool { return !slices.Contains(r.Checks, c) })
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
	for _, r := range slices.Concat(now, later) {
		if r.NamesCommands() {
			b.WriteString("For rule " + r.Name + " only a job counts whose command is " + r.Counted() + ".\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
