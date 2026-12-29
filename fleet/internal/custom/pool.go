package custom

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// DefaultKeep is how long after its last word a kept chat is ended.
const DefaultKeep = 90 * 24 * time.Hour

// Command is a tool of a profile's own: a program that fleetd runs for the
// model, as a user the chat cannot look into, with secrets lent to it alone.
type Command struct {
	About string `yaml:"about,omitempty"` // what the model is told of it
	// Run is the program and its first arguments; no shell reads them.
	Run []string `yaml:"run"`
	// Secret is what the program's environment has: variable → a secret of the profile's lend.
	Secret map[string]string `yaml:"secret,omitempty"`
	// Args is a pattern that all of the model's arguments, joined by a space, must match. Without it there are none.
	Args string `yaml:"args,omitempty"`
}

const (
	maxCommands = 16
	maxArgs     = 20
	maxArg      = 2000
)

var (
	plainProgram = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
	plainSecret  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	plainEnv     = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	upwards      = regexp.MustCompile(`(?i)(^|[/\\=]|%(25)*(2f|5c))(\.|%(25)*2e){2}($|[/\\?#;]|%(25)*(2f|5c))`)
)

func isPattern(agent string) bool { return strings.ContainsAny(agent, `*?[\`) }

// Keeps says that chats of the profile are kept past their agent: they run on
// whichever agent has room, Claude Code's session is kept by fleetd, and after
// Idle they sleep. It is so for a profile that names its agents by a pattern
// or says keep; any other is as it was before there was either.
func (p Profile) Keeps() bool {
	return p.Devpod || p.Keep != "" || slices.ContainsFunc(p.Agents, isPattern)
}

// KeepOf is how long after its last word a kept chat is ended.
func (p Profile) KeepOf() time.Duration {
	if d, err := days(p.Keep); err == nil && d > 0 {
		return d
	}
	return DefaultKeep
}

// days reads a duration that may be in days: 90d.
func days(s string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		d, err := strconv.Atoi(n)
		if err != nil || d < 0 || d > 36500 {
			return 0, fmt.Errorf("%q is no number of days", s)
		}
		return time.Duration(d) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

// AgentsIn are the agents of the profile among all. A pattern is only ever
// the sandboxes it matches, unless the profile says trusted.
func (p Profile) AgentsIn(f Fleet, all []string) (out []string) {
	for _, a := range p.Agents {
		if !isPattern(a) {
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
			continue
		}
		for _, n := range all {
			if ok, _ := path.Match(a, n); !ok || slices.Contains(out, n) {
				continue
			}
			if known, sandbox := f.SandboxAgent(n); known && (sandbox || p.Trusted) {
				out = append(out, n)
			}
		}
	}
	return out
}

// Takes is nil for arguments the command may be run with. An argument has no
// space in it, so the joined text can be read in one way only; none is an
// option, which belong in Run, and none leads up out of a path.
func (c Command) Takes(args []string) error {
	if len(args) > maxArgs {
		return fmt.Errorf("at most %d arguments", maxArgs)
	}
	for _, a := range args {
		switch {
		case a == "" || len(a) > maxArg:
			return fmt.Errorf("an argument has 1 to %d bytes", maxArg)
		case strings.ContainsFunc(a, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }):
			return errors.New("an argument has no spaces and no control characters: write a space in an address as %20")
		case a[0] == '-':
			return errors.New("options cannot be given")
		case upwards.MatchString(a):
			return errors.New("no argument may have .. in its path")
		}
	}
	if c.Args == "" {
		if len(args) > 0 {
			return errors.New("it takes no arguments")
		}
		return nil
	}
	re, err := regexp.Compile(`\A(?:` + c.Args + `)\z`)
	if err != nil || !re.MatchString(strings.Join(args, " ")) {
		return fmt.Errorf("the arguments do not match %s", c.Args)
	}
	return nil
}

// checkPool is what is wrong with a profile's agents, keep, lend and commands.
func (c Config) checkPool(p Profile, at string, bad func(key, format string, a ...any)) {
	for _, a := range p.Agents {
		if _, err := path.Match(a, ""); err != nil || a == "" {
			bad("agents", "agent %q is no name and no pattern", a)
		}
	}
	if c.written(at + ".keep") {
		if d, err := days(p.Keep); err != nil || d < p.IdleOf() {
			bad("keep", "keep %q: want a duration like 90d, no shorter than idle (%s)", p.Keep, p.IdleOf())
		}
	}
	for _, k := range []string{"lend", "commands"} {
		if c.written(at+"."+k) && len(c.keys(at+"."+k)) == 0 {
			bad(k, "%s is empty", k)
		}
	}
	if len(p.Commands) > maxCommands {
		bad("commands", "commands: at most %d", maxCommands)
	}
	used := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(p.Commands)) {
		x, key := p.Commands[name], "commands."+name
		if !plainName.MatchString(name) {
			bad(key, "commands: %q: a name is lowercase letters, digits, - and _", name)
		}
		if len(x.Run) == 0 || !plainProgram.MatchString(x.Run[0]) {
			bad(key, "commands.%s: run: want [program, argument…], the program by its name alone", name)
		}
		if slices.ContainsFunc(x.Run, func(s string) bool { return strings.ContainsRune(s, 0) }) {
			bad(key, "commands.%s: run: an argument has a zero byte", name)
		}
		if _, err := regexp.Compile(x.Args); err != nil {
			bad(key, "commands.%s: args: %v", name, err)
		}
		for _, env := range slices.Sorted(maps.Keys(x.Secret)) {
			if !plainEnv.MatchString(env) || env == "PATH" || env == "HOME" || strings.HasPrefix(env, "LD_") {
				bad(key, "commands.%s: secret: %q cannot be the variable of one", name, env)
			}
			if s := x.Secret[env]; !slices.Contains(p.Lend, s) {
				bad(key, "commands.%s: secret: %q is not in lend", name, s)
			} else {
				used[s] = true
			}
		}
	}
	for _, s := range p.Lend {
		if !plainSecret.MatchString(s) {
			bad("lend", "lend: %q is no secret's name", s)
		} else if !used[s] {
			bad("lend", "lend: no command uses %q, and nothing else can", s)
		}
	}
}

// anywhere are addresses that no args should take, spelt so that a pattern
// which leaves out a query, a digit, a capital or a path is found as well.
var anywhere = []string{"https://any.example.net/zq?x=1", "https://any.example.net/zq", "https://any.example.net", "http://any.example.net/zq",
	"https://example.net/", "//any.example.net/zq", "https://user@any.example.net/zq", "https://any.example.net/repos/acme/web/issues/1"}

// wide are the commands of a profile whose args let anything through.
func (p Profile) wide() (out []string) {
	for _, name := range slices.Sorted(maps.Keys(p.Commands)) {
		if slices.ContainsFunc(anywhere, func(a string) bool { return p.Commands[name].Takes([]string{a}) == nil }) {
			out = append(out, name)
		}
	}
	return out
}

// Explained is the profile's newer settings in words, "" when it has none.
func (p Profile) Explained() string {
	var out []string
	if p.Keeps() {
		which := "agents " + strings.Join(p.Agents, ", ")
		if slices.ContainsFunc(p.Agents, isPattern) && !p.Trusted {
			which += " (of a pattern, sandboxes only)"
		}
		out = append(out, which+": each answer from the one with the most room", "asleep after "+short(p.IdleOf()), "ended after "+short(p.KeepOf()))
	}
	if p.HasMore() {
		s := "may open more repos: " + strings.Join(p.MoreRepos.Names, ", ")
		if len(p.MoreRepos.Except) > 0 {
			s += " except " + strings.Join(p.MoreRepos.Except, ", ")
		}
		out = append(out, s+", of these the ones the person may read")
	}
	for _, name := range slices.Sorted(maps.Keys(p.Commands)) {
		x := p.Commands[name]
		s := "command " + name + " runs " + strings.Join(x.Run, " ")
		if x.Args != "" {
			s += " with arguments like " + x.Args
		}
		if len(x.Secret) > 0 {
			s += ", lent " + strings.Join(slices.Sorted(maps.Values(x.Secret)), ", ")
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

func short(d time.Duration) string {
	if day := 24 * time.Hour; d >= day && d%day == 0 {
		return fmt.Sprintf("%dd", d/day)
	}
	s := d.String()
	for _, z := range []string{"m0s", "h0m"} {
		if strings.HasSuffix(s, z) {
			s = strings.TrimSuffix(s, z[1:])
		}
	}
	return s
}
