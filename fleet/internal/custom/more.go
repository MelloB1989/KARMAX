package custom

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
)

// MoreRepos are repos that a profile's chats may open while they run, beside
// Repos, which are laid out at the start (internal/agentchat, repos.go).
type MoreRepos struct {
	// Names are repos, or "*" for every one in the code folder. One that is
	// not there is fetched when it is first asked for, and only when it is
	// written out here.
	Names []string `yaml:"names"`
	// Except are names or patterns of those that are never opened, in any case of letters.
	Except []string `yaml:"except,omitempty"`
	// About is a line about a repo, for the list that the model is given.
	About map[string]string `yaml:"about,omitempty"`
}

// OpenRepo is the tool that opens one of them: no command can have its name.
const OpenRepo = "open_repo"

const maxAbout = 200

// aRepo is a repo right in the code folder: a slash or a dot first would lead elsewhere.
var aRepo = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,99}$`)

// attachedFolder is where a chat's attached files lie, beside its repos: one
// laid out there or put away would take them with it.
const attachedFolder = "files"

// overAttached says that a repo would lie in the folder of the attached files.
func overAttached(repo string) bool {
	first, _, _ := strings.Cut(path.Clean(repo), "/")
	return first == attachedFolder
}

const noFilesRepo = "%s: a repo called %q cannot be in a chat: the folder of that name holds the files that people attach. Rename the repo's folder, or leave it out"

// PlainRepo says a name is one plain folder's.
func PlainRepo(name string) bool { return aRepo.MatchString(name) && !strings.Contains(name, "..") }

// HasMore says that the profile's chats may open repos.
func (p Profile) HasMore() bool { return len(p.MoreRepos.Names) > 0 }

// Written are the names that are written out, sorted, without those excepted and those of Repos.
func (p Profile) Written() (out []string) {
	for _, n := range p.MoreRepos.Names {
		if n != "*" && p.opens(n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// More are the repos a chat of the profile may open, here being those in the code folder.
func (p Profile) More(here []string) []string {
	out := p.Written()
	if slices.Contains(p.MoreRepos.Names, "*") {
		for _, n := range here {
			if p.opens(n) {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (p Profile) opens(name string) bool {
	return PlainRepo(name) && name != attachedFolder && !slices.ContainsFunc(p.Repos, func(r string) bool { return r == name || strings.HasPrefix(r, name+"/") }) &&
		!slices.ContainsFunc(p.MoreRepos.Except, func(x string) bool { return fold(x, name) })
}

func fold(pattern, name string) bool {
	ok, err := path.Match(strings.ToLower(pattern), strings.ToLower(name))
	return ok || err != nil
}

func (c Config) checkMore(p Profile, at string, bad func(key, format string, a ...any)) {
	if !c.written(at + ".more_repos") {
		return
	}
	for _, k := range []string{"names", "except"} {
		if (k == "names" || c.written(at+".more_repos."+k)) && !c.written(at+".more_repos."+k+".0") {
			bad("more_repos."+k, "more_repos: %s is empty", k)
		}
	}
	for _, n := range p.MoreRepos.Names {
		if n != "*" && !PlainRepo(n) {
			bad("more_repos.names", "more_repos: %q: want the plain name of a folder right under the code directory, or \"*\"", n)
		} else if overAttached(n) {
			bad("more_repos.names", noFilesRepo, "more_repos", n)
		}
	}
	for _, x := range p.MoreRepos.Except {
		if _, err := path.Match(x, ""); err != nil || strings.TrimSpace(x) == "" {
			bad("more_repos.except", "more_repos: except: %q is no name or pattern", x)
		}
	}
	for _, n := range slices.Sorted(maps.Keys(p.MoreRepos.About)) {
		if a := p.MoreRepos.About[n]; strings.ContainsAny(a, "\r\n") || len(a) > maxAbout || !PlainRepo(n) {
			bad("more_repos.about."+n, "more_repos: about: %q: want a repo's name and one line of at most %d bytes", n, maxAbout)
		}
	}
	if _, ok := p.Commands[OpenRepo]; ok {
		bad("commands."+OpenRepo, "commands: %s is the tool of more_repos", OpenRepo)
	}
}

// checkReaders wants every entry that gives a profile with more repos to say
// which ones, where no extension is asked: left out, it would give them all.
func (c Config) checkReaders(r allow.Rule) (errs []error) {
	if r.API != allow.AgentsChat || r.Repos != nil || c.RepoRights != "" {
		return nil
	}
	for _, n := range slices.Sorted(maps.Keys(c.Profiles)) {
		if c.Profiles[n].HasMore() && allow.Has(r.Profiles, n) {
			errs = append(errs, fmt.Errorf(`profile %s has more_repos, so this entry needs repos, the ones its people may read ("*" for all); or let an extension say it with repo_rights`, n))
		}
	}
	return errs
}

// Unknown is what a profile names that is not there: here are the repos in the
// code folder, there says whether one of Repos is, and fetched that others can
// be fetched, which makes a name that is written out one to come.
func (c Config) Unknown(here []string, there func(repo string) bool, fetched bool) (warn []string, errs []error) {
	for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
		p, at, later := c.Profiles[name], "profiles."+name, 0
		for i, r := range p.Repos {
			if !there(r) {
				errs = append(errs, fmt.Errorf("%sprofiles.%s: repos: there is no repo %q in the code folder", c.line(fmt.Sprintf("%s.repos.%d", at, i)), name, r))
			}
		}
		for i, n := range p.MoreRepos.Names {
			switch {
			case n == "*" || slices.Contains(here, n):
			case fetched:
				later++
			default:
				errs = append(errs, fmt.Errorf("%sprofiles.%s: more_repos: there is no repo %q in the code folder, and fleet.yaml has no chat_fetch to get it by",
					c.line(fmt.Sprintf("%s.more_repos.names.%d", at, i)), name, n))
			}
		}
		for i, x := range p.MoreRepos.Except {
			if slices.ContainsFunc(append(slices.Clone(here), p.MoreRepos.Names...), func(n string) bool { return fold(x, n) }) {
				continue
			}
			where := c.line(fmt.Sprintf("%s.more_repos.except.%d", at, i))
			if fetched { // it may be named before it is here
				warn = append(warn, fmt.Sprintf("%sprofiles.%s: more_repos: except: %q is no repo that is here: look for a slip, for one that is misspelt can be opened", where, name, x))
			} else {
				errs = append(errs, fmt.Errorf("%sprofiles.%s: more_repos: except: there is no repo %q", where, name, x))
			}
		}
		if later > 0 {
			warn = append(warn, fmt.Sprintf("%sprofiles.%s: more_repos: %d of the names are not in the code folder: each is fetched when it is first asked for", c.line(at+".more_repos.names"), name, later))
		}
	}
	return warn, errs
}
