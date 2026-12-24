package main

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/pack"
	"github.com/MelloB1989/karmax/internal/work"
)

// What a session did, read from git: a command that says it committed may have
// failed, and one that says nothing may have pushed.

var (
	reUsesGit = regexp.MustCompile(`(?:^|[^\w.-])(?:git|gh)\s`)
	// reGoesTo finds the directories a command names for git to work in.
	reGoesTo   = regexp.MustCompile(`(?:^|[;&|(\s])(?:cd|git\s+-C)\s+("[^"]+"|'[^']+'|[^\s;&|)]+)`)
	reLogin    = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*://)[^/@]*@`)
	reChangePR = regexp.MustCompile(`(?:^|[^\w.-])gh\s+pr\s+(?:create|edit|merge|close|reopen|ready|comment|review)\b([^;&|\n]*)`)
	rePRLink   = regexp.MustCompile(`([\w.-]+/[\w.-]+)/pull/(\d+)`)
	rePRNumber = regexp.MustCompile(`(?:^|\s)#?(\d+)(?:\s|$)`)
)

// gitPlace is a repository as git describes it.
type gitPlace struct {
	dir, top, common string
	// remote is the address of the branch's remote, without any login.
	remote, branch, head string
	remotes              map[string]string // by name
}

// runGit asks git something that changes nothing, and never asks the operator.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	// A repository's own settings can name programs to run.
	c := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false", "-c", "log.showSignature=false", "-C", dir}, args...)...)
	c.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=", "LC_ALL=C")
	c.WaitDelay = 50 * time.Millisecond
	ownGroup(c)
	out, err := c.Output()
	return strings.TrimRight(string(out), "\n"), err
}

// gitAt describes the repository of dir; the zero place when there is none.
func gitAt(ctx context.Context, dir string) (p gitPlace) {
	if !filepath.IsAbs(dir) {
		return p
	}
	out, err := runGit(ctx, dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir")
	lines := strings.Split(out, "\n")
	if err != nil || len(lines) != 2 {
		return p
	}
	p.dir, p.top, p.common = dir, lines[0], lines[1]
	p.branch, _ = runGit(ctx, dir, "symbolic-ref", "--short", "-q", "HEAD")
	p.head, _ = runGit(ctx, dir, "rev-parse", "--verify", "-q", "HEAD")
	conf, _ := runGit(ctx, dir, "config", "--get-regexp", `^(remote\..*\.url|branch\..*\.remote)$`)
	p.remotes = map[string]string{}
	name := "origin"
	for _, l := range strings.Split(conf, "\n") {
		key, value, _ := strings.Cut(l, " ")
		if r, ok := strings.CutPrefix(key, "remote."); ok {
			p.remotes[strings.TrimSuffix(r, ".url")] = reLogin.ReplaceAllString(value, "$1")
		} else if key == "branch."+p.branch+".remote" {
			name = value
		}
	}
	if p.remotes[name] == "" {
		for r := range p.remotes {
			if p.remotes[name] == "" || r < name {
				name = r
			}
		}
	}
	p.remote = p.remotes[name]
	return p
}

// gitDirs are the directories a command worked in: the session's, and those
// it names.
func gitDirs(cwd, command string) []string {
	out := []string{cwd}
	for _, m := range reGoesTo.FindAllStringSubmatch(command, 5) {
		d := expandHome(strings.Trim(m[1], `"'`))
		if !filepath.IsAbs(d) {
			d = filepath.Join(cwd, d)
		}
		if d = filepath.Clean(d); !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

type gitMove struct{ hash, why string }

// moves is what git's own log says happened to ref since then, oldest first.
func (p gitPlace) moves(ctx context.Context, ref string, since time.Time) (out []gitMove) {
	log, err := runGit(ctx, p.dir, "log", "-g", "-n", "20", "--date=unix", "--format=%H%x09%gd%x09%gs", ref, "--")
	if err != nil {
		return nil
	}
	for _, l := range strings.Split(log, "\n") {
		f := strings.SplitN(l, "\t", 3)
		if len(f) != 3 {
			continue
		}
		_, at, _ := strings.Cut(strings.TrimSuffix(f[1], "}"), "@{")
		if sec, err := strconv.ParseInt(at, 10, 64); err != nil || sec < since.Unix() {
			break
		}
		out = append(out, gitMove{f[0], f[2]})
	}
	slices.Reverse(out)
	return out
}

// did is the commits made here and the branches pushed from here since then.
func (p gitPlace) did(ctx context.Context, since time.Time) (out []pack.Did) {
	for _, m := range p.moves(ctx, "HEAD", since) {
		for _, made := range []string{"commit", "cherry-pick", "revert", "merge", "am"} {
			if !strings.HasPrefix(m.why, made) {
				continue
			}
			d := pack.Did{What: pack.DidCommit, Repo: work.RemoteRepo(p.remote), Head: m.hash}
			if _, err := runGit(ctx, p.dir, "merge-base", "--is-ancestor", m.hash, "HEAD"); err == nil {
				d.Branch = p.branch
			}
			out = append(out, d)
			break
		}
	}
	// Git keeps one log for each branch of a remote it knows. Only those that
	// just changed are read.
	root := filepath.Join(p.common, "logs", "refs", "remotes")
	seen := 0
	_ = filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if seen++; err != nil || seen > 20_000 || ctx.Err() != nil {
			return fs.SkipAll
		}
		info, err := e.Info()
		if e.IsDir() || err != nil || info.ModTime().Before(since.Truncate(time.Second)) {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		remote, branch, _ := strings.Cut(filepath.ToSlash(rel), "/")
		moves := p.moves(ctx, "refs/remotes/"+remote+"/"+branch, since)
		if n := len(moves); n > 0 && strings.HasPrefix(moves[n-1].why, "update by push") {
			out = append(out, pack.Did{What: pack.DidPush, Repo: work.RemoteRepo(p.remotes[remote]), Branch: branch, Head: moves[n-1].hash})
		}
		return nil
	})
	return out
}

// pr is the pull request a command changed, when the remote has it and its
// commit is one of this repository's.
func (p gitPlace) pr(ctx context.Context, command, answer string) (pack.Did, bool) {
	m := reChangePR.FindStringSubmatch(command)
	if m == nil {
		return pack.Did{}, false
	}
	repo, number := "", ""
	if l := rePRLink.FindStringSubmatch(m[1]); l != nil {
		repo, number = l[1], l[2]
	} else if n := rePRNumber.FindStringSubmatch(m[1]); n != nil {
		number = n[1]
	} else if l := rePRLink.FindStringSubmatch(answer); l != nil {
		repo, number = l[1], l[2]
	}
	n, err := strconv.Atoi(number)
	if err != nil {
		return pack.Did{}, false
	}
	for name, url := range p.remotes {
		here := work.RemoteRepo(url)
		if here == "" || repo != "" && !strings.EqualFold(repo, here) || repo == "" && url != p.remote {
			continue
		}
		remote, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		out, err := runGit(remote, p.dir, "ls-remote", name, "refs/pull/"+number+"/head")
		cancel()
		head, _, ok := strings.Cut(out, "\t")
		if err != nil || !ok {
			continue
		}
		if _, err := runGit(ctx, p.dir, "cat-file", "-e", head+"^{commit}"); err != nil {
			continue
		}
		d := pack.Did{What: pack.DidPR, Repo: here, Head: head, PR: n}
		if head == p.head {
			d.Branch = p.branch
		}
		return d, true
	}
	return pack.Did{}, false
}
