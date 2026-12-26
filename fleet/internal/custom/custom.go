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
//
// An absent file is no customization.
package custom

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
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
	ChatView   Access = "chat.view"   // list chat sessions, read their messages
	ChatCreate Access = "chat.create" // start one
	ChatSend   Access = "chat.send"   // write to one
	ChatDelete Access = "chat.delete" // end one
)

// Accesses is every access a group can be given.
var Accesses = []Access{ChatView, ChatCreate, ChatSend, ChatDelete}

// Group is a set of people on the tailnet and what they may do. Who they are
// is what Tailscale says: a login, or a device's StableID, never its name.
type Group struct {
	Logins  []string `yaml:"logins,omitempty"`
	Devices []string `yaml:"devices,omitempty"` // StableIDs, as `fleetctl access` lists them
	Access  []Access `yaml:"access"`
	// Dirs are the folders its sessions may start in (and below).
	Dirs []string `yaml:"dirs,omitempty"`
	// Sessions is which chat sessions it sees: own (default) or all.
	Sessions string `yaml:"sessions,omitempty"`
	// User is the OS user its sessions run as. Claude Code can run any
	// command, so without one the group would hold the operator's own
	// account: that must be said with AsOperator.
	User       string `yaml:"user,omitempty"`
	AsOperator bool   `yaml:"as_operator,omitempty"`
}

// Config is the whole file, as fleetd reads it.
type Config struct {
	Client Client           `yaml:"client"`
	Groups map[string]Group `yaml:"groups"`
}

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
	if err := c.Check(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Check is what is wrong with c, all of it.
func (c Config) Check() error {
	var errs []error
	if c.Client.Name != "" && CleanName(c.Client.Name) != c.Client.Name {
		errs = append(errs, fmt.Errorf("client.name %q: 1 to %d letters, digits, spaces or dashes", c.Client.Name, MaxName))
	}
	for name, g := range c.Groups {
		bad := func(format string, a ...any) {
			errs = append(errs, fmt.Errorf("groups.%s: "+format, append([]any{name}, a...)...))
		}
		if name == "admin" || name == "guest" {
			bad("the name is fleetd's own")
		}
		if len(g.Logins)+len(g.Devices) == 0 {
			bad("no logins and no devices")
		}
		for _, l := range g.Logins {
			if !strings.Contains(l, "@") || strings.ContainsAny(l, "*? ") {
				bad("login %q: want a full Tailscale login, no wildcard", l)
			}
		}
		if len(g.Access) == 0 {
			bad("no access")
		}
		for _, a := range g.Access {
			if !slices.Contains(Accesses, a) {
				bad("access %q: want one of %v", a, Accesses)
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
		if slices.Contains(g.Access, ChatCreate) || slices.Contains(g.Access, ChatSend) {
			if (g.User == "") == !g.AsOperator {
				bad("a session can run any command: name the OS user it runs as (user), or set as_operator: true")
			}
		}
	}
	return errors.Join(errs...)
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
