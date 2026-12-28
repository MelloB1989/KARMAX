// Package custom is the operator's customization of a fleet: one small YAML
// file, customize.yaml, beside fleet.yaml on fleetd's host.
//
//	client:            # fleetctl's part: downloaded at install, read at every start
//	  name: Nyx
//	groups:            # fleetd's part: it never leaves the host
//	  builders:
//	    logins: [friend@example.com]
//	    access: [chat.view, chat.create, chat.send, chat.delete]
//	    dirs: [/srv/projects]
//	    user: builder
//	  developers:
//	    domain: example.com
//	    allow:
//	      - {api: agents.chat, profiles: [helpdesk]}
//	profiles:          # chats with fleet agents (profiles.go)
//	files:             # folders to download from (profiles.go)
//
// What a group can be given is internal/allow's table. An absent file is no customization.
package custom

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/who"
	"gopkg.in/yaml.v3"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
)

// File is the customization file's name, beside fleet.yaml.
const File = "customize.yaml"

// DefaultName is the name fleetctl shows when none is set.
const DefaultName = "KARMAX"

// MaxName is how many characters a name may have: the logo must fit an
// 80-column terminal.
const MaxName = 10

// Client is fleetctl's part of the file. A key a fleetctl does not know is
// ignored there, so an older one works with a newer fleet.
type Client struct {
	// Name stands where fleetctl shows KARMAX: its opening animation, its
	// title bar, its window title.
	Name string `yaml:"name,omitempty" json:"name,omitempty"`
}

// Access is one thing a group may do.
type Access string

const (
	ChatView   Access = allow.ChatView   // list chat sessions, read their messages
	ChatCreate Access = allow.ChatCreate // start one
	ChatSend   Access = allow.ChatSend   // write to one
	ChatDelete Access = allow.ChatDelete // end one
)

// Accesses is every access a group's access: list can have.
var Accesses = []Access{ChatView, ChatCreate, ChatSend, ChatDelete}

// Group is a set of people on the tailnet and what they may do. Who they are
// is what Tailscale says: a login, or a device's StableID, never its name.
type Group struct {
	Logins  []string `yaml:"logins,omitempty"`
	Devices []string `yaml:"devices,omitempty"` // StableIDs, as `fleetctl access` lists them
	// Domain is everybody whose login is of this domain, on a device of this
	// tailnet's own: never a tagged one, nor one shared from another tailnet.
	Domain string   `yaml:"domain,omitempty"`
	Access []Access `yaml:"access,omitempty"`
	// Allow is what it may do beside Access, each entry with its own limits.
	Allow []allow.Rule `yaml:"allow,omitempty"`
	// Dirs are the folders its sessions may start in (and below).
	Dirs []string `yaml:"dirs,omitempty"`
	// Sessions is which chat sessions it sees: own (default) or all.
	Sessions string `yaml:"sessions,omitempty"`
	// User is the OS user its sessions run as. Claude Code can run any
	// command, so without one the group would hold the operator's own
	// account: that must be said with AsOperator.
	User       string `yaml:"user,omitempty"`
	AsOperator bool   `yaml:"as_operator,omitempty"`

	Line int `yaml:"-"` // of its access: in the file
}

// Config is the whole file, as fleetd reads it.
type Config struct {
	Client Client           `yaml:"client"`
	Groups map[string]Group `yaml:"groups"`
	// Profiles are the chats with fleet agents, and Files the folders, that
	// groups can be given (profiles.go).
	Profiles map[string]Profile `yaml:"profiles,omitempty"`
	Files    map[string]Folder  `yaml:"files,omitempty"`
	// RepoRights names the extension that says who may read which repo in a
	// chat with an agent (ext.Extension.MayRead); without it the repos of the
	// group's entry do.
	RepoRights string `yaml:"repo_rights,omitempty"`
	// People are the names and emails of logins that have none of their own, by
	// login; "host" is whoever works at fleetd's own machine.
	People map[string]who.Entry `yaml:"people,omitempty"`
	// Rate is how many requests one login of a group may make a minute.
	Rate int `yaml:"rate,omitempty"`

	// Extensions are the settings of fleetd's extensions, by name: one that is
	// here runs. Extension reads them.
	Extensions map[string]yaml.Node `yaml:"extensions,omitempty"`

	raw   []byte         // the file
	lines map[string]int // each key's line, by its path (groups.x.allow.0.api)
}

// DefaultRate is Rate when the file sets none.
const DefaultRate = 240

// PerMinute is Rate, or its default.
func (c Config) PerMinute() int { return cmp.Or(c.Rate, DefaultRate) }

// osUser is an OS user's name as useradd takes it: no flag, and no #uid of sudo's.
var osUser = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// Load is the file at path, checked; an absent file is an empty Config. A key
// it does not know is an error: a mistyped one must not pass for a rule.
func Load(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, err
	}
	return Parse(path, b)
}

// Parse is Load of b, the bytes of the file at path.
func Parse(path string, b []byte) (Config, error) {
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	c.raw, c.lines = b, map[string]int{}
	walk(&doc, "", 0, c.lines)
	for name, g := range c.Groups {
		for i := range g.Allow {
			g.Allow[i].Line = c.lines[fmt.Sprintf("groups.%s.allow.%d", name, i)]
		}
		g.Line = c.lines["groups."+name+".access"]
		c.Groups[name] = g
	}
	if err := c.check(filepath.Dir(path)); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// walk notes the line of every key and entry below n.
func walk(n *yaml.Node, at string, depth int, lines map[string]int) {
	if n == nil || depth > 20 {
		return
	}
	under := func(k string) string { return strings.TrimPrefix(at+"."+k, ".") }
	switch n.Kind {
	case yaml.DocumentNode:
		for _, x := range n.Content {
			walk(x, at, depth+1, lines)
		}
	case yaml.AliasNode:
		walk(n.Alias, at, depth+1, lines)
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Tag == "!!merge" {
				walk(v, at, depth+1, lines)
				continue
			}
			lines[under(k.Value)] = k.Line
			walk(v, under(k.Value), depth+1, lines)
		}
	case yaml.SequenceNode:
		for i, x := range n.Content {
			lines[under(strconv.Itoa(i))] = x.Line
			walk(x, under(strconv.Itoa(i)), depth+1, lines)
		}
	}
}

// line says where in the file a key is: the nearest one that is there.
func (c Config) line(at string) string {
	for at != "" {
		if n := c.lines[at]; n > 0 {
			return fmt.Sprintf("line %d: ", n)
		}
		i := strings.LastIndexByte(at, '.')
		at = at[:max(i, 0)]
	}
	return ""
}

// keys are those written below a path.
func (c Config) keys(at string) (out []string) {
	for k := range c.lines {
		if rest, ok := strings.CutPrefix(k, at+"."); ok && !strings.Contains(rest, ".") {
			out = append(out, rest)
		}
	}
	slices.Sort(out)
	return out
}

// written says a key is there, whatever its value.
func (c Config) written(at string) bool { _, ok := c.lines[at]; return ok }

// Empty says the file has no key at all.
func (c Config) Empty() bool { return len(c.lines) == 0 }

// check is what is wrong with c, all of it; dir is where the file is.
func (c Config) check(dir string) error {
	var errs []error
	if c.Client.Name != "" && CleanName(c.Client.Name) != c.Client.Name {
		errs = append(errs, fmt.Errorf("client.name %q: 1 to %d letters, digits, spaces or dashes", c.Client.Name, MaxName))
	}
	if c.written("rate") && c.Rate < 1 {
		errs = append(errs, fmt.Errorf("%srate: want 1 or more requests a minute", c.line("rate")))
	}
	if _, ok := c.Extensions[c.RepoRights]; !ok && c.written("repo_rights") {
		errs = append(errs, fmt.Errorf("%srepo_rights %q: want the name of an extension that is under extensions:", c.line("repo_rights"), c.RepoRights))
	}
	lower := map[string]string{}
	for _, login := range slices.Sorted(maps.Keys(c.People)) {
		bad := c.People[login].Check()
		if low := strings.ToLower(login); login != who.Host && !strings.Contains(login, "@") {
			bad = fmt.Errorf("want a login as Tailscale has it, or %s", who.Host)
		} else if other, twice := lower[low]; twice {
			bad = fmt.Errorf("the same login as %s", other)
		} else {
			lower[low] = login
		}
		if bad != nil {
			errs = append(errs, fmt.Errorf("%speople.%s: %w", c.line("people."+login), login, bad))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Groups)) {
		g, at := c.Groups[name], "groups."+name
		badAt := func(key, format string, a ...any) {
			errs = append(errs, fmt.Errorf("%sgroups.%s: %s", c.line(at+key), name, fmt.Sprintf(format, a...)))
		}
		bad := func(format string, a ...any) { badAt("", format, a...) }
		if name == "admin" || name == "guest" {
			bad("the name is fleetd's own")
		}
		if len(g.Logins)+len(g.Devices) == 0 && g.Domain == "" {
			bad("no logins and no devices")
		}
		if c.written(at + ".domain") {
			if err := checkDomain(g.Domain); err != nil {
				badAt(".domain", "%v", err)
			}
		}
		for _, l := range g.Logins {
			if !strings.Contains(l, "@") || strings.ContainsAny(l, "*? ") {
				bad("login %q: want a full Tailscale login, no wildcard", l)
			}
		}
		for _, k := range []string{"logins", "devices", "access", "allow", "dirs"} {
			// Files from before allow: and domain: may have them, and mean none.
			if (c.written(at+".allow") || c.written(at+".domain")) && c.written(at+"."+k) && !c.written(at+"."+k+".0") {
				badAt("."+k, "%s is empty", k)
			}
		}
		if len(g.Access)+len(g.Allow) == 0 {
			bad("no access")
		}
		for i, r := range g.Allow {
			key := ".allow." + strconv.Itoa(i)
			for _, err := range append(r.Check(c.keys(at+key)), c.named(r)...) {
				badAt(key, "%v", err)
			}
		}
		for _, a := range g.Access {
			if !slices.Contains(Accesses, a) {
				badAt(".access", "access %q: want one of %v; any other API is given with allow:", a, Accesses)
			}
		}
		if g.Sessions != "" && g.Sessions != "own" && g.Sessions != "all" {
			bad("sessions %q: want own or all", g.Sessions)
		}
		for _, d := range g.Dirs {
			if !filepath.IsAbs(d) || filepath.Clean(d) != d {
				bad("dir %q: want a clean absolute path", d)
			}
		}
		if g.User != "" {
			me, err := user.Current()
			switch {
			case !osUser.MatchString(g.User) || g.User == "root":
				bad("user %q: want the name of a plain OS user", g.User)
			case err == nil && me.Username == g.User:
				bad("user %q is fleetd's own: that is as_operator: true", g.User)
			}
		}
		if slices.Contains(g.Access, ChatCreate) && len(g.Dirs) == 0 {
			bad("chat.create needs dirs")
		}
		if slices.Contains(g.Access, ChatCreate) || slices.Contains(g.Access, ChatSend) ||
			slices.ContainsFunc(g.Allow, func(r allow.Rule) bool { return r.API == allow.DeskCreate }) {
			if (g.User == "") == !g.AsOperator {
				bad("a session can run any command: name the OS user it runs as (user), or set as_operator: true")
			}
		}
	}
	errs = append(errs, c.checkProfiles(dir)...)
	errs = append(errs, c.checkFiles(dir)...)
	return errors.Join(errs...)
}

// checkDomain refuses what would let in more people than one organization's.
func checkDomain(d string) error {
	if !domain.MatchString(d) {
		return fmt.Errorf("domain %q: want one like example.com, no wildcard", d)
	}
	if slices.Contains(anybodys, strings.ToLower(d)) {
		return fmt.Errorf("domain %q: anybody can have a login there; name the logins", d)
	}
	return nil
}

var (
	domain   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$`)
	anybodys = []string{"gmail.com", "googlemail.com", "outlook.com", "hotmail.com", "live.com", "yahoo.com", "icloud.com", "me.com", "proton.me", "protonmail.com"}
)

// OfDomain says a login is of a domain.
func OfDomain(login, domain string) bool {
	if strings.ContainsFunc(login, func(r rune) bool { return r > 127 }) { // folding takes some for ASCII letters
		return false
	}
	user, d, ok := strings.Cut(login, "@")
	return ok && domain != "" && user != "" && strings.EqualFold(d, domain)
}

// CleanName is name as fleetctl may show it: letters, digits, spaces and
// dashes of ASCII, at most MaxName; "" when nothing is left. A name comes over
// the network, so nothing else of it reaches a terminal.
func CleanName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == ' ' || r == '-' {
			b.WriteRune(r)
		}
	}
	s := strings.TrimSpace(b.String())
	if len(s) > MaxName {
		s = strings.TrimSpace(s[:MaxName])
	}
	return s
}
