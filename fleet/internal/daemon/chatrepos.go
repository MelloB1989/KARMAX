package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
)

// chatRepo is a repo of the code folder that a chat may be given, as it is now.
// The folder is one that agents write to: a repo that is a link, or whose .git
// is a link or a file that names another place, would give a chat what somebody
// else's name is for.
type chatRepo struct {
	dir   string
	parts []fs.FileInfo
}

// gitParts are what git reads a repo's commits from.
var gitParts = []string{"", ".git", ".git/objects", ".git/refs", ".git/HEAD"}

func openChatRepo(code, repo string) (r chatRepo, err error) {
	if repo == "" || strings.Contains(repo, "..") || filepath.IsAbs(repo) || strings.HasPrefix(repo, ".") {
		return r, fmt.Errorf("repo %q refused", repo)
	}
	root, err := filepath.EvalSymlinks(code) // the operator's own link, if it is one
	if err != nil {
		return r, err
	}
	r.dir = filepath.Join(root, repo)
	if real, err := filepath.EvalSymlinks(r.dir); err != nil || real != r.dir {
		return r, errors.Join(fmt.Errorf("repo %q is not a folder of its own", repo), err)
	}
	for _, p := range gitParts {
		fi, err := os.Lstat(filepath.Join(r.dir, p))
		if err != nil {
			return r, err
		}
		if want := p != ".git/HEAD"; fi.IsDir() != want || !want && !fi.Mode().IsRegular() {
			return r, fmt.Errorf("repo %q: %s is a link, or not what it is in a repo", repo, filepath.Join(repo, p))
		}
		r.parts = append(r.parts, fi)
	}
	if _, err := os.Lstat(filepath.Join(r.dir, ".git/commondir")); err == nil {
		return r, fmt.Errorf("repo %q has its commits in another folder", repo)
	}
	return r, nil
}

// noLinks refuses a repo with a link anywhere in what git reads commits from:
// a pack folder that is a link has another repo's files.
func (r chatRepo) noLinks(repo string) error {
	for _, p := range []string{".git/objects", ".git/refs", ".git/packed-refs"} {
		err := filepath.WalkDir(filepath.Join(r.dir, p), func(at string, d fs.DirEntry, err error) error {
			switch {
			case errors.Is(err, fs.ErrNotExist): // git packs, and removes what it packed
				return nil
			case err != nil:
				return err
			case !d.IsDir() && !d.Type().IsRegular():
				in, _ := filepath.Rel(r.dir, at)
				return fmt.Errorf("repo %q: %s is a link, or not what it is in a repo", repo, in)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// still says the repo is the one that was opened, not swapped for another meanwhile.
func (r chatRepo) still(code, repo string) error {
	now, err := openChatRepo(code, repo)
	if err != nil {
		return err
	}
	for i, p := range r.parts[:len(r.parts)-1] { // HEAD is written anew by a checkout
		if !os.SameFile(p, now.parts[i]) {
			return fmt.Errorf("repo %q was swapped while it was read", repo)
		}
	}
	return now.noLinks(repo)
}

// ChatRepos are the repos right in the code folder, those that a "*" of more_repos takes.
func ChatRepos(code string) (out []string) {
	ents, _ := os.ReadDir(code)
	for _, e := range ents {
		if e.IsDir() && custom.PlainRepo(e.Name()) {
			if _, err := openChatRepo(code, e.Name()); err == nil {
				out = append(out, e.Name())
			}
		}
	}
	return out
}

// CheckChatRepos is what customize.yaml's profiles name that is not there.
func CheckChatRepos(c *config.Config, conf custom.Config) (warn []string, err error) {
	if len(conf.Profiles) == 0 {
		return nil, nil
	}
	warn, errs := conf.Unknown(ChatRepos(c.Code), func(repo string) bool {
		_, err := openChatRepo(c.Code, repo)
		return err == nil
	}, c.ChatFetch.URL != "")
	return warn, errors.Join(errs...)
}

const (
	aboutFor  = 10 * time.Minute // a repo's line is kept
	aboutTime = 10 * time.Second // to read those that are not
	aboutLen  = 160              // characters
)

type repoLine struct {
	text string
	at   time.Time
}

// repoLines are the first lines of the repos' README.md, by the repo.
type repoLines struct {
	mu   sync.Mutex
	kept map[string]repoLine
}

// chatAbout is a line about each of some repos: the first of its README.
func (f *Fleet) chatAbout(ctx context.Context, repos []string) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, aboutTime)
	defer cancel()
	l, now := &f.chatLines, time.Now()
	out := map[string]string{}
	var wg sync.WaitGroup
	room := make(chan struct{}, 4)
	for _, r := range repos {
		l.mu.Lock()
		have, ok := l.kept[r]
		l.mu.Unlock()
		if ok && now.Sub(have.at) < aboutFor {
			out[r] = have.text
			continue
		}
		wg.Go(func() {
			room <- struct{}{}
			defer func() { <-room }()
			text, err := f.readmeLine(ctx, r)
			if err != nil && ctx.Err() != nil {
				return
			}
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.kept == nil {
				l.kept = map[string]repoLine{}
			}
			l.kept[r] = repoLine{text, now}
		})
	}
	wg.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range repos {
		out[r] = l.kept[r].text
	}
	return out
}

func (f *Fleet) readmeLine(ctx context.Context, repo string) (string, error) {
	dir, sha, _, still, done, err := f.chatSource(ctx, repo)
	defer done()
	if err != nil {
		return "", err
	}
	text, err := runGit(ctx, dir, "cat-file", "blob", sha+":README.md")
	if err != nil {
		return "", err
	}
	if err := still(); err != nil {
		return "", err
	}
	return agentchat.FirstLine(text, aboutLen), nil
}
