package fleetctl

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/guide"
)

// guideCmd prints the guide fleetd serves.
func guideCmd(args []string) error {
	return getAndPrint(args, "/v1/guide", func(raw json.RawMessage) error {
		var r struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		fmt.Print(r.Text)
		if !strings.HasSuffix(r.Text, "\n") {
			fmt.Println()
		}
		return nil
	})
}

// skillCmd: skill install [--dir D] [--print] [--force]. It writes the fleet
// skill, and the fleet-memory skill beside it for those fleetd gives the
// operator's memory (scope full: the operator, on a token or the tailnet;
// relay: an agent). Both are built into this binary; only who you are is
// asked of fleetd. A guest gets the fleet skill alone, and a fleet-memory
// skill fleetctl wrote earlier is removed. When fleetd cannot say, the fleet
// skill is written and fleet-memory left as it is.
func skillCmd(args []string) error {
	const use = "skill install [--dir D] [--print] [--force]"
	if len(args) == 0 || args[0] != "install" {
		return errors.New("usage: fleetctl " + use)
	}
	var dir string
	var print, force bool
	_, pos, err := flags("skill install", args[1:], func(fs *flag.FlagSet) {
		fs.StringVar(&dir, "dir", "", "")
		fs.BoolVar(&print, "print", false, "")
		fs.BoolVar(&force, "force", false, "")
	})
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return errors.New("usage: fleetctl " + use)
	}
	skills := []struct{ name, text string }{{"fleet", guide.Skill()}}
	scope, _, whoErr := whoScope()
	memory := whoErr == nil && mayUse(scope, "memory_recall")
	if memory && scope == sharedMemory {
		skills = append(skills, struct{ name, text string }{"fleet-memory", guide.SharedMemorySkill()})
	} else if memory {
		// The operator's side: their memory, and KARMAX itself, with the
		// operator's own notes (their machines, accounts and rules), which
		// fleetd keeps and this binary, shipped everywhere, never holds.
		skills = append(skills, struct{ name, text string }{"fleet-memory", guide.MemorySkill()},
			struct{ name, text string }{"karmax", guide.KarmaxSkill() + karmaxNotes()})
	}
	if print {
		for i, sk := range skills {
			if i > 0 {
				fmt.Println()
			}
			fmt.Print(sk.text)
		}
		return nil
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		dir = filepath.Join(home, ".claude", "skills")
	}
	for _, sk := range skills {
		p := filepath.Join(dir, sk.name, "SKILL.md")
		if old, err := os.ReadFile(p); err == nil && !force && !strings.HasPrefix(string(old), "---\n") {
			return fmt.Errorf("%s exists and is not a skill; pass --force to replace it", p)
		}
	}
	for _, sk := range skills {
		p := filepath.Join(dir, sk.name, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(sk.text), 0o644); err != nil {
			return err
		}
		if err := os.Chmod(p, 0o644); err != nil { // WriteFile keeps an existing file's mode
			return err
		}
		fmt.Println(p)
	}
	switch {
	case whoErr != nil:
		fmt.Fprintf(os.Stderr, "fleetctl: fleetd cannot say who you are (%v): the fleet-memory skill is left as it is\n", whoErr)
	case !memory || scope == sharedMemory: // whoever has the shared memory alone keeps their skill for it
		for name, ours := range map[string]func(string) bool{"fleet-memory": guide.IsMemorySkill, "karmax": guide.IsKarmaxSkill} {
			p := filepath.Join(dir, name, "SKILL.md")
			if memory && name == "fleet-memory" {
				continue
			}
			if old, err := os.ReadFile(p); err == nil && ours(string(old)) {
				if err := os.Remove(p); err != nil {
					return err
				}
				_ = os.Remove(filepath.Dir(p)) // only if nothing else is in it
				fmt.Printf("removed %s: it is not for scope %s\n", p, scope)
			}
		}
	}
	return nil
}

// karmaxNotes is the operator's own part of the karmax skill, as fleetd has
// it: their machines, accounts and rules. "" when there are none or fleetd
// cannot say; the skill is whole without them.
func karmaxNotes() string {
	c, err := newClient()
	if err != nil {
		return ""
	}
	var n fleetapi.KarmaxNotes
	if err := c.Do("GET", fleetapi.PathKarmaxNotes, nil, &n); err != nil {
		fmt.Fprintf(os.Stderr, "fleetctl: the operator's notes for the karmax skill could not be read (%v): it is written without them\n", err)
		return ""
	}
	t := strings.TrimSpace(n.Text)
	if t == "" {
		return ""
	}
	return "\n## The operator's setup\n\n" + guide.NotesBody(t) + "\n"
}
