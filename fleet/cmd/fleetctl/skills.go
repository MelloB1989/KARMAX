package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/filexfer"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
)

// skillsCmd is `fleetctl skills`: the operator's own Claude Code skills, as
// fleetd publishes them from its machine, installed where this machine's
// Claude Code reads them.
//
//	fleetctl skills [ls] [--json]                    what is published, and what is installed here
//	fleetctl skills install <name>… | --all          install or update them
//	fleetctl skills sync                             update the ones fleetctl installed here
//	fleetctl skills rm <name>…                       remove ones fleetctl installed
//	fleetctl skills lib <project> ls|add <dir>|rm <name>  a project's library, on fleetd's machine
func skillsCmd(args []string) error {
	const use = "skills [ls] [--json] | skills install <name>… | --all [--dir D] | skills sync [--dir D] | skills rm <name>… [--dir D] | skills lib <project> ls|add <dir>|rm <name>"
	sub := "ls"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	if sub == "lib" {
		return libCmd(args)
	}
	var dir string
	var all, force, asJSON bool
	_, pos, err := flags("skills "+sub, args, func(fs *flag.FlagSet) {
		fs.StringVar(&dir, "dir", "", "")
		fs.BoolVar(&all, "all", false, "")
		fs.BoolVar(&force, "force", false, "")
		fs.BoolVar(&asJSON, "json", false, "")
	})
	if err != nil {
		return err
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		dir = filepath.Join(home, ".claude", "skills")
	}
	if sub == "rm" {
		if len(pos) == 0 {
			return errors.New("usage: fleetctl " + use)
		}
		for _, name := range pos {
			if err := removeSkill(dir, name); err != nil {
				return err
			}
			fmt.Println("removed", filepath.Join(dir, name))
		}
		return nil
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	var l fleetapi.SkillList
	if err := c.do("GET", fleetapi.PathSkills, nil, &l); err != nil {
		return err
	}
	switch sub {
	case "ls", "list":
		if asJSON {
			return json.NewEncoder(os.Stdout).Encode(l)
		}
		printSkills(os.Stdout, l.Skills, dir)
		return nil
	case "install":
		want := pos
		if all {
			want = nil
			for _, s := range l.Skills {
				want = append(want, s.Name)
			}
		}
		if len(want) == 0 {
			return errors.New("usage: fleetctl " + use)
		}
		return installSkills(c, l.Skills, want, dir, force, os.Stdout)
	case "sync":
		var want []string
		for _, s := range l.Skills {
			if _, ours := installedSum(dir, s.Name); ours {
				want = append(want, s.Name)
			}
		}
		if len(want) == 0 {
			fmt.Println("no skill here was installed by fleetctl; `fleetctl skills install <name>` or `--all` installs them")
			return nil
		}
		return installSkills(c, l.Skills, want, dir, false, os.Stdout)
	}
	return errors.New("usage: fleetctl " + use)
}

// installedSum is the sum of the copy of a skill fleetctl installed in dir;
// ours is false for a skill that is absent, or that someone else put there.
func installedSum(dir, name string) (sum string, ours bool) {
	b, err := os.ReadFile(filepath.Join(dir, name, skills.Marker))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

func printSkills(w io.Writer, list []skills.Skill, dir string) {
	if len(list) == 0 {
		fmt.Fprintln(w, "fleetd publishes no skills")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "SKILL\tHERE\tSIZE\tWHAT IT IS FOR")
	for _, s := range list {
		here := "-"
		if localSum(dir, s.Name) == s.Sum {
			here = "installed"
		} else if _, ours := installedSum(dir, s.Name); ours {
			here = "outdated"
		} else if _, err := os.Stat(filepath.Join(dir, s.Name)); err == nil {
			here = "its own copy"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.Name, here, filexfer.Size(s.Bytes), clipText(s.Description, 90))
	}
	tw.Flush()
	fmt.Fprintf(w, "`fleetctl skills install <name>…` (or --all) installs into %s; `fleetctl skills sync` updates what it installed.\n", dir)
}

// installSkills puts each wanted skill in dir as fleetd has it now, replacing
// whatever copy is there. A copy that is not exactly what fleetd publishes
// and that fleetctl did not put there as it is (edited after installing, or
// someone else's) is kept beside it, under .replaced, so nothing written by
// hand is lost. force is accepted for older scripts; replacing is the
// default.
func installSkills(c *client, list []skills.Skill, want []string, dir string, force bool, out io.Writer) error {
	by := map[string]skills.Skill{}
	for _, s := range list {
		by[s.Name] = s
	}
	for _, name := range want {
		if _, ok := by[name]; !ok {
			return fmt.Errorf("fleetd publishes no skill named %s (fleetctl skills lists them)", name)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, name := range want {
		s := by[name]
		dst := filepath.Join(dir, name)
		here := localSum(dir, name)
		if here == s.Sum {
			fmt.Fprintf(out, "%s is up to date\n", name)
			continue
		}
		kept := ""
		if _, err := os.Lstat(dst); err == nil {
			// fleetctl's own, untouched since: replaced outright. Anything
			// else (edited since, or put there by hand) is kept aside.
			if sum, ours := installedSum(dir, name); !ours || here != sum {
				var err error
				if kept, err = keepAside(dir, name); err != nil {
					return fmt.Errorf("%s: keeping the copy that is there: %w", name, err)
				}
			}
		}
		if err := fetchSkill(c, s, dir); err != nil {
			if kept != "" {
				_ = os.Rename(kept, dst) // nothing new arrived: put it back
			}
			return fmt.Errorf("%s: %w", name, err)
		}
		fmt.Fprintf(out, "installed %s (%d files, %s) in %s\n", name, s.Files, filexfer.Size(s.Bytes), dst)
		if kept != "" {
			fmt.Fprintf(out, "  the copy that was there differed from it and is kept in %s\n", kept)
		}
	}
	return nil
}

// fetchSkill downloads one skill beside its place and swaps it in whole: a
// Claude Code reading the directory never sees half of one.
func fetchSkill(c *client, s skills.Skill, dir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	resp, err := c.open(ctx, "GET", fleetapi.PathSkills+"/"+url.PathEscape(s.Name), nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	gz, err := gzip.NewReader(filexfer.Limit(resp.Body, skills.DefaultMaxBytes))
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(dir, ".fleet-skill-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := filexfer.Extract(tmp, gz); err != nil {
		return err
	}
	got := filepath.Join(tmp, s.Name)
	if _, err := os.Stat(filepath.Join(got, "SKILL.md")); err != nil {
		return errors.New("what fleetd sent is not a skill (no SKILL.md)")
	}
	sum := s.Sum
	if h := resp.Header.Get(fleetapi.HeaderSkillSum); h != "" {
		sum = h // what was packed, should it have changed since the list
	}
	if err := os.WriteFile(filepath.Join(got, skills.Marker), []byte(sum+"\n"), 0o644); err != nil {
		return err
	}
	dst := filepath.Join(dir, s.Name)
	old := filepath.Join(tmp, "old")
	if err := os.Rename(dst, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(got, dst); err != nil {
		_ = os.Rename(old, dst) // put back what was there
		return err
	}
	return nil
}

// localSum is the sum of the skill in dir as it is now, by the same rule
// fleetd sums what it publishes; "" when there is none there.
func localSum(dir, name string) string {
	s, err := (&skills.Registry{Dirs: []string{dir}}).Get(name)
	if err != nil {
		return ""
	}
	return s.Sum
}

// keepAside moves the skill in dir out of the way, into dir/.replaced, and
// says where it went.
func keepAside(dir, name string) (string, error) {
	aside := filepath.Join(dir, ".replaced")
	if err := os.MkdirAll(aside, 0o755); err != nil {
		return "", err
	}
	to := filepath.Join(aside, name+"-"+time.Now().Format("20060102-150405"))
	if err := os.Rename(filepath.Join(dir, name), to); err != nil {
		return "", err
	}
	return to, nil
}

// removeSkill deletes a skill fleetctl installed, and only such a one.
func removeSkill(dir, name string) error {
	if !skills.Name.MatchString(name) {
		return fmt.Errorf("%q is not a skill's name", name)
	}
	if _, ours := installedSum(dir, name); !ours {
		return fmt.Errorf("%s was not installed by fleetctl (or is not there): it is left alone", filepath.Join(dir, name))
	}
	return os.RemoveAll(filepath.Join(dir, name))
}

// skillNames is --skill's names, split at commas, each once.
func skillNames(want []string) []string {
	var out []string
	for _, w := range want {
		for _, n := range strings.Split(w, ",") {
			if n = strings.TrimSpace(n); n != "" && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

// libCmd is `skills lib <project> ls|add <dir>|rm <name>`: a lead's skills
// library for a project, in projects.skills_dir on fleetd's machine. Full
// scope only.
func libCmd(args []string) error {
	const use = "skills lib <project> ls | add <dir> | rm <name>"
	if len(args) < 2 {
		return errors.New("usage: fleetctl " + use)
	}
	project, sub, pos := args[0], args[1], args[2:]
	if !skills.Name.MatchString(project) {
		return fmt.Errorf("%q is not a project's name", project)
	}
	if scope, err := whoScope(); err != nil {
		return err
	} else if scope != "full" {
		return fmt.Errorf("a project's skills library is the lead's: it needs the full scope (yours is %s)", scope)
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	dir := filepath.Join(cfg.Projects.SkillsDir, project)
	switch {
	case sub == "ls" && len(pos) == 0:
		printLib(os.Stdout, dir)
		return nil
	case sub == "add" && len(pos) == 1:
		name, err := libAdd(dir, pos[0])
		if err != nil {
			return err
		}
		fmt.Printf("added %s to %s's library (%s)\n", name, project, filepath.Join(dir, name))
		return nil
	case sub == "rm" && len(pos) == 1:
		if err := libRm(dir, pos[0]); err != nil {
			return err
		}
		fmt.Printf("removed %s from %s's library\n", pos[0], project)
		return nil
	}
	return errors.New("usage: fleetctl " + use)
}

func printLib(w io.Writer, dir string) {
	list := (&skills.Registry{Dirs: []string{dir}}).List()
	if len(list) == 0 {
		fmt.Fprintf(w, "no skills in %s\n", dir)
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "SKILL\tFILES\tSIZE\tWHAT IT IS FOR")
	for _, s := range list {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\n", s.Name, s.Files, filexfer.Size(s.Bytes), clipText(s.Description, 90))
	}
	tw.Flush()
}

// libAdd copies the skill at src into the library dir under its directory's
// name, replacing one of that name whole.
func libAdd(dir, src string) (string, error) {
	src, err := filepath.Abs(src)
	if err != nil {
		return "", err
	}
	name := filepath.Base(src)
	from := &skills.Registry{Dirs: []string{filepath.Dir(src)}}
	if _, err := from.Get(name); err != nil {
		return "", fmt.Errorf("%s is not a skill: want a directory named as the skill, holding a SKILL.md with front matter", src)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(dir, ".add-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(from.Pack(name, pw)) }()
	gz, err := gzip.NewReader(pr)
	if err == nil {
		err = filexfer.Extract(tmp, gz)
	}
	pr.CloseWithError(err)
	if err != nil {
		return "", err
	}
	dst := filepath.Join(dir, name)
	if err := os.Rename(dst, filepath.Join(tmp, "old")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return name, os.Rename(filepath.Join(tmp, name), dst)
}

// libRm removes a skill from the library dir.
func libRm(dir, name string) error {
	if !skills.Name.MatchString(name) {
		return fmt.Errorf("%q is not a skill's name", name)
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("no skill %s in %s", name, dir)
	}
	return os.RemoveAll(filepath.Join(dir, name))
}
