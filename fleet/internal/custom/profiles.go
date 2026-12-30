package custom

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
)

// Profile is a kind of chat with a fleet agent: which agents take it, what
// they are told and what Claude Code may use there.
type Profile struct {
	About  string   `yaml:"about,omitempty"`
	Agents []string `yaml:"agents"` // names, or patterns
	// Trusted lets the profile name agents that are not sandboxes.
	Trusted bool `yaml:"trusted,omitempty"`
	// Brief is the agent's instruction: a file beside customize.yaml.
	Brief string `yaml:"brief,omitempty"`
	// Persona false leaves out fleet.yaml's persona, which goes before the brief.
	Persona *bool    `yaml:"persona,omitempty"`
	Model   string   `yaml:"model,omitempty"`
	Repos   []string `yaml:"repos,omitempty"` // under the code directory
	// MoreRepos are those a chat may open while it runs (more.go).
	MoreRepos MoreRepos `yaml:"more_repos,omitempty"`
	// Exclude leaves files of the repos out, by name or path, beside DefaultExclude's.
	Exclude []string `yaml:"exclude,omitempty"`
	// Tools is what Claude Code may use; DefaultTools when it is not set.
	Tools []string `yaml:"tools,omitempty"`
	// Idle is how long after its last word a chat is ended, or put to sleep (Keeps); DefaultIdle.
	Idle string `yaml:"idle,omitempty"`
	// Slots is how many chats of the profile may be at work at once on each
	// of its agents, beside the agent's own work; 1 when it is not set.
	Slots int `yaml:"slots,omitempty"`
	// Keep is how long after its last word a chat is ended that sleeps after Idle (Keeps); DefaultKeep.
	Keep string `yaml:"keep,omitempty"`
	// Lend names secrets of fleetd that Commands may be given, for one turn at a time.
	Lend     []string           `yaml:"lend,omitempty"`
	Commands map[string]Command `yaml:"commands,omitempty"`
	// Devpod runs each chat in a temporary container of its own (docs/DEVPODS.md), in place of Agents.
	Devpod bool `yaml:"devpod,omitempty"`
	// People are the only logins that may use the profile, admins too, beside
	// the right that a group gives; everybody who has that right when it is not set.
	People []string `yaml:"people,omitempty"`
	// Closed takes no new chats, and nobody is offered the profile; those that are there go on.
	Closed bool `yaml:"closed,omitempty"`
}

// For says that the profile's People leave a login in.
func (p Profile) For(login string) bool {
	return len(p.People) == 0 || slices.ContainsFunc(p.People, func(l string) bool { return strings.EqualFold(l, login) })
}

// Folder is a folder of files served read-only.
type Folder struct {
	Dir  string `yaml:"dir"`  // beside customize.yaml
	Path string `yaml:"path"` // where it is served: /tool
}

// DefaultExclude is files that often hold a secret, left out of every profile.
// Data files with secret or credentials in their path, dumps and files with a key in their
// text are left out as well, and examples of such files are not (internal/agentchat).
var DefaultExclude = []string{
	".env*", "*.env", ".npmrc", ".netrc", ".pypirc", ".pgpass", ".htpasswd", ".docker/config.json", "kubeconfig", "wp-config.php",
	"*.pem", "*.key", "id_rsa*", "id_ed25519*", "id_ecdsa*", "*.p12", "*.pfx", "*.p8", "*.ppk", "*.jks", "*.keystore", "*.ovpn",
	"*.tfstate*", "*.tfvars", "*service-account*.json", "serviceAccountKey.json", "*firebase-adminsdk*",
}

// DefaultTools only read.
var DefaultTools = []string{"Read", "Grep", "Glob"}

// ChatTools are the tools a profile can give.
var ChatTools = []string{"Read", "Grep", "Glob", "WebSearch", "WebFetch", "Bash"}

const (
	DefaultIdle = 12 * time.Hour
	devpodIdle  = 30 * time.Minute
	MaxBrief    = 64 << 10 // bytes of a brief
	maxSlots    = 8
)

var (
	plainName  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)
	plainModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	plainRepo  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*(/[A-Za-z0-9_][A-Za-z0-9._-]*)*$`)
	servedPath = regexp.MustCompile(`^/[a-z0-9][a-z0-9_-]*$`)
)

// taken are the first parts of fleetd's own paths.
var taken = []string{"/v1", "/dl", "/healthz", "/install", "/desk"}

// ToolsOf, IdleOf and SlotsOf are a profile's settings with their defaults.
func (p Profile) ToolsOf() []string {
	if p.Devpod {
		return nil // all of Claude Code's: the devpod is the bound
	}
	if p.Tools == nil {
		return DefaultTools
	}
	return p.Tools
}

func (p Profile) IdleOf() time.Duration {
	if d, err := time.ParseDuration(p.Idle); err == nil && d > 0 {
		return d
	}
	if p.Devpod {
		return devpodIdle
	}
	return DefaultIdle
}

func (p Profile) SlotsOf() int { return max(p.Slots, 1) }

// named is what an entry names that the file does not have.
func (c Config) named(r allow.Rule) (errs []error) {
	for _, p := range r.Profiles {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(c.Profiles)), func(n string) bool { return allow.Has([]string{p}, n) }) {
			errs = append(errs, fmt.Errorf("profiles: there is no profile %q", p))
		}
	}
	errs = append(errs, c.checkReaders(r)...)
	for _, f := range r.Files {
		if _, ok := c.Files[f]; !ok {
			errs = append(errs, fmt.Errorf("files: there is no folder %q", f))
		}
	}
	return errs
}

// Warnings are what is allowed and should be known.
func (c Config) Warnings() (out []string) {
	if c.RepoRights != "" {
		out = append(out, c.line("repo_rights")+"repo_rights: fleetd takes it, and a change of it, when it is restarted")
	}
	for _, name := range slices.Sorted(maps.Keys(c.Groups)) {
		g := c.Groups[name]
		for _, r := range g.Allow {
			switch at := fmt.Sprintf("line %d: groups.%s: ", r.Line, name); r.API {
			case allow.AgentsWatch:
				if r.Detail != "words" {
					out = append(out, at+"agents.watch: who has it reads the briefs, code and tool output of these agents; detail: words shows less")
				}
			case allow.AgentsSteer:
				out = append(out, at+"agents.steer: who has it makes these agents do things with the agents' rights")
				if !slices.ContainsFunc(g.Allow, func(w allow.Rule) bool { return w.API == allow.AgentsWatch }) {
					out = append(out, at+"agents.steer does nothing for agents that no agents.watch of theirs names")
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
		if slices.Contains(c.Profiles[name].Tools, "Bash") {
			out = append(out, fmt.Sprintf("%sprofiles.%s: with Bash in tools, whoever chats can have the agent's Claude login read out", c.line("profiles."+name+".tools"), name))
		}
		for _, x := range c.Profiles[name].wide() {
			out = append(out, fmt.Sprintf("%sprofiles.%s: args of the command %s let any address through, and what it is lent goes there", c.line("profiles."+name+".commands."+x), name, x))
		}
	}
	return out
}

func (c Config) checkProfiles(dir string) (errs []error) {
	for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
		p, at := c.Profiles[name], "profiles."+name
		bad := func(key, format string, a ...any) {
			errs = append(errs, fmt.Errorf("%sprofiles.%s: %s", c.line(at+"."+key), name, fmt.Sprintf(format, a...)))
		}
		if !plainName.MatchString(name) {
			bad("", "a profile's name is lowercase letters, digits, - and _")
		}
		for _, k := range []string{"agents", "repos", "tools", "exclude"} {
			if c.written(at+"."+k) && !c.written(at+"."+k+".0") {
				bad(k, "%s is empty", k)
			}
		}
		if p.Devpod {
			for _, k := range []string{"agents", "trusted", "repos", "more_repos", "exclude", "tools", "slots", "lend", "commands"} {
				if c.written(at + "." + k) {
					bad(k, "%s: a profile with devpod: true has none: each chat has a container of its own, with the access of its person", k)
				}
			}
		} else if len(p.Agents) == 0 && !c.written(at+".agents") {
			bad("agents", "no agents")
		}
		if c.written(at+".model") && !plainModel.MatchString(p.Model) {
			bad("model", "model %q: want a model's name or alias", p.Model)
		}
		for _, r := range p.Repos {
			if !plainRepo.MatchString(r) || strings.Contains(r, "..") {
				bad("repos", "repo %q: want a relative path of plain names under the code directory", r)
			} else if overAttached(r) {
				bad("repos", noFilesRepo, "repos", r)
			}
		}
		for _, t := range p.Tools {
			if !slices.Contains(ChatTools, t) {
				bad("tools", "tool %q: want some of %s", t, strings.Join(ChatTools, ", "))
			}
		}
		if c.written(at+".people") && len(p.People) == 0 { // a null entry is written, and is none
			bad("people", "people is empty: name a login, or leave people out for everybody who has the right")
		}
		for _, l := range p.People {
			if l == "" || strings.ContainsAny(l, " \t\n*,") {
				bad("people", "people: %q is no login", l)
			}
		}
		for _, x := range p.Exclude {
			if _, err := path.Match(x, ""); err != nil || strings.TrimSpace(x) == "" {
				bad("exclude", "exclude: %q is no pattern", x)
			}
		}
		if c.written(at + ".idle") {
			if d, err := time.ParseDuration(p.Idle); err != nil || d < time.Minute {
				bad("idle", "idle %q: want a duration of a minute or more, like 12h", p.Idle)
			}
		}
		if c.written(at+".slots") && (p.Slots < 1 || p.Slots > maxSlots) {
			bad("slots", "slots: want 1 to %d", maxSlots)
		}
		c.checkPool(p, at, bad)
		c.checkMore(p, at, bad)
		if c.written(at + ".brief") {
			if _, err := ReadBrief(dir, p.Brief); err != nil {
				bad("brief", "brief: %v", err)
			}
		}
	}
	return errs
}

func (c Config) checkFiles(dir string) (errs []error) {
	paths := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(c.Files)) {
		f, at := c.Files[name], "files."+name
		bad := func(key, format string, a ...any) {
			errs = append(errs, fmt.Errorf("%sfiles.%s: %s", c.line(at+"."+key), name, fmt.Sprintf(format, a...)))
		}
		if !plainName.MatchString(name) {
			bad("", "a folder's name is lowercase letters, digits, - and _")
		}
		if !servedPath.MatchString(f.Path) || slices.Contains(taken, f.Path) {
			bad("path", "path %q: want one plain name like /tool that is not fleetd's own", f.Path)
		} else if other := paths[f.Path]; other != "" {
			bad("path", "path %q is %s's already", f.Path, other)
		}
		paths[f.Path] = name
		if err := beside(f.Dir); err != nil {
			bad("dir", "dir %q: %v", f.Dir, err)
		} else if fi, err := os.Lstat(filepath.Join(dir, f.Dir)); err != nil || !fi.IsDir() {
			bad("dir", "dir %q: there is no such folder beside customize.yaml", f.Dir)
		}
	}
	return errs
}

// beside is what is wrong with the name of a thing beside customize.yaml.
func beside(name string) error {
	if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") || strings.ContainsAny(name, `/\`) {
		return errors.New("want the plain name of something beside customize.yaml")
	}
	return nil
}

// ReadBrief is a profile's instruction, from beside customize.yaml. It is no
// link, so that nobody who may write there makes a chat say another file.
func ReadBrief(dir, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	if err := beside(name); err != nil {
		return "", fmt.Errorf("%q: %w", name, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if fi, err := root.Lstat(name); err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%q: there is no such file beside customize.yaml", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxBrief+1))
	switch {
	case err != nil:
		return "", err
	case len(b) > MaxBrief:
		return "", fmt.Errorf("%q: over %d bytes", name, MaxBrief)
	case strings.TrimSpace(string(b)) == "":
		return "", fmt.Errorf("%q is empty", name)
	}
	return string(b), nil
}

// Fleet is what fleet.yaml says that customize.yaml depends on.
type Fleet interface {
	// SandboxAgent says an agent is in fleet.yaml, and whether it is a sandbox.
	SandboxAgent(name string) (known, sandbox bool)
}

// MemoryFault is why the memory rights of c do not count: fleet.yaml does not
// say whose fleet it is (boundary), or one gives more than what a company
// shares and fleet.yaml does not allow that (wide).
func (c Config) MemoryFault(boundary string, wide bool) error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(c.Groups)) {
		for _, r := range c.Groups[name].Allow {
			if r.API != allow.MemoryRecall {
				continue
			}
			at := "groups." + name
			if boundary == "" {
				errs = append(errs, fmt.Errorf("%s%s: memory.recall: fleet.yaml does not say whose fleet this is; write there memory: {boundary: acme}, with the company's name from memory.shared in karmax.yaml", c.line(at+".allow"), at))
			}
			if r.Reach != allow.ReachShared && !wide {
				errs = append(errs, fmt.Errorf("%s%s: memory.recall: reach %q is not switched on in this fleet; write reach: %s, or switch the others on with memory: {wide: true} in fleet.yaml", c.line(at+".allow"), at, r.Reach, allow.ReachShared))
			}
		}
	}
	return errors.Join(errs...)
}

// WithoutMemory is c with no right to memory in any group.
func (c Config) WithoutMemory() Config {
	groups := make(map[string]Group, len(c.Groups))
	for name, g := range c.Groups {
		g.Allow = slices.DeleteFunc(slices.Clone(g.Allow), func(r allow.Rule) bool { return r.API == allow.MemoryRecall })
		groups[name] = g
	}
	c.Groups = groups
	return c
}

// Fits is what of c does not fit the fleet: an agent it has not, or one that
// is no sandbox where the file does not say trusted: true.
func (c Config) Fits(f Fleet) error {
	var errs []error
	look := func(at, key, agent string, trusted bool) {
		known, sandbox := f.SandboxAgent(agent)
		switch {
		case !known:
			errs = append(errs, fmt.Errorf("%s%s: there is no agent %q in fleet.yaml", c.line(at+"."+key), at, agent))
		case !sandbox && !trusted:
			errs = append(errs, fmt.Errorf("%s%s: %s is no sandbox (fleet.yaml sandbox: true), so it can hold the operator's code and accounts; to use it all the same, write trusted: true there", c.line(at+"."+key), at, agent))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
		p := c.Profiles[name]
		for _, a := range p.Agents {
			if !isPattern(a) {
				look("profiles."+name, "agents", a, p.Trusted)
			}
		}
		if all, ok := f.(interface{ AgentNames() []string }); ok && slices.ContainsFunc(p.Agents, isPattern) && len(p.AgentsIn(f, all.AgentNames())) == 0 {
			errs = append(errs, fmt.Errorf("%sprofiles.%s: agents: no sandbox of fleet.yaml matches; for other agents write trusted: true", c.line("profiles."+name+".agents"), name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Groups)) {
		for i, r := range c.Groups[name].Allow {
			if r.API != allow.TasksRun {
				continue
			}
			for _, a := range r.Agents {
				if !strings.ContainsAny(a, `*?[\`) { // a pattern is only ever its sandboxes, unless trusted
					look(fmt.Sprintf("groups.%s.allow.%d", name, i), "agents", a, r.Trusted)
				}
			}
		}
	}
	return errors.Join(errs...)
}
