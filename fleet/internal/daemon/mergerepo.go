package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// Every merge-pipeline git runs in fleetd's own bare clone of a repo, under the state dir: agents can write the shared
// code's .git (its refs, its config), so what the pipeline diffs, checks and pushes never comes from there unchecked.

// hardened are the settings every fetch between fleetd's clone and the shared code runs with: no hooks, monitors,
// submodules or background gc, and every object checked.
var hardened = []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "transfer.fsckObjects=true",
	"-c", "fetch.recurseSubmodules=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
	"-c", "core.alternateRefsCommand=true"}

// only lets one command use url's transport, and no other (runGit reads it).
func only(url string) []string {
	return []string{"-c", "protocol." + safegit.URLProtocol(url) + ".allow=always"}
}

// fetchArgs is a hardened fetch from src of refspecs, over src's transport alone; src's own upload-pack setting never applies.
func fetchArgs(src string, refspecs ...string) []string {
	args := append(append(only(src), hardened...), "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules",
		"--upload-pack=git-upload-pack", "--end-of-options", src)
	return append(args, refspecs...)
}

// cloneLock serialises the fetches into one repo's clone.
func (f *Fleet) cloneLock(repo string) *sync.Mutex {
	f.merges.mu.Lock()
	defer f.merges.mu.Unlock()
	if f.merges.clones == nil {
		f.merges.clones = map[string]*sync.Mutex{}
	}
	if f.merges.clones[repo] == nil {
		f.merges.clones[repo] = &sync.Mutex{}
	}
	return f.merges.clones[repo]
}

// cloneDir is fleetd's own clone of repo.
func (f *Fleet) cloneDir(repo string) string { return filepath.Join(f.mergesDir(), repo+".git") }

// pushName is the remote whose URL fleetd's clone keeps: the base is pushed there and fetched from there, by URL.
const pushName = "push"

// clone is fleetd's clone of repo, made on first use, and its push remote's URL ("" for none). The URL is read from
// the canonical repo once, when the clone is made, and kept in the clone's own config from then on.
func (f *Fleet) clone(ctx context.Context, repo string) (dir, url string, err error) {
	if repo == "" || repo != filepath.Base(repo) || strings.HasPrefix(repo, ".") {
		return "", "", fmt.Errorf("repo %q is no directory name", repo)
	}
	dir = f.cloneDir(repo)
	if _, err := os.Stat(filepath.Join(dir, "config")); err != nil {
		if err := f.makeClone(ctx, repo, dir); err != nil {
			_ = os.RemoveAll(dir)
			return "", "", fmt.Errorf("fleetd's clone of %s: %w", repo, err)
		}
	}
	out, err := f.git(ctx, dir, "config", "--get", "remote."+pushName+".url")
	if err != nil {
		return dir, "", nil
	}
	return dir, strings.TrimSpace(out), nil
}

func (f *Fleet) makeClone(ctx context.Context, repo, dir string) error {
	// A bare repo laid out by hand: git init would run outside any repo the gate (safegit) has read.
	for _, d := range []string{"objects/info", "objects/pack", "refs/heads", "refs/tags"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte("[core]\n\trepositoryformatversion = 0\n\tbare = true\n"), 0o600); err != nil {
		return err
	}
	set := [][2]string{{"transfer.fsckObjects", "true"}, {"user.name", "fleetd"}, {"user.email", "fleetd@localhost"}}
	if url := f.pushURL(ctx, repo); url != "" {
		set = append(set, [2]string{"remote." + pushName + ".url", url})
	}
	for _, kv := range set {
		if _, err := f.git(ctx, dir, "config", kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}

// pushURL is merge.push_remote's URL: a URL or path as it is, a remote's name looked up in the canonical repo, "" for none.
func (f *Fleet) pushURL(ctx context.Context, repo string) string {
	name := "origin"
	if r := f.cfg.Merge.PushRemote; r != nil {
		name = *r
	}
	if name == "" {
		return ""
	}
	if strings.ContainsAny(name, ":/") {
		return name
	}
	canon := f.repoDir(repo)
	out, err := f.git(ctx, canon, "config", "--get", "remote."+name+".url")
	url := strings.TrimSpace(out)
	if err != nil || url == "" {
		return ""
	}
	if !strings.Contains(url, ":") && !filepath.IsAbs(url) {
		url = filepath.Join(canon, url)
	}
	return url
}

// baseRef holds a base's commit in fleetd's clone, as fetched.
func baseRef(base string) string { return "refs/fleet/base/" + base }

// incomingRef holds a task's branch in fleetd's clone, as fetched.
func incomingRef(task string) string {
	sum := sha256.Sum256([]byte(task))
	return "refs/fleet/incoming/" + hex.EncodeToString(sum[:8])
}

// fetchBase fetches the base into fleetd's clone, from the push remote (or, with none, from the canonical repo), and
// returns the clone and the base's commit. Any failure fails: a stale base is never used.
func (f *Fleet) fetchBase(ctx context.Context, repo, base string) (string, string, error) {
	dir, remote, err := f.clone(ctx, repo)
	if err != nil {
		return "", "", err
	}
	if err := safegit.CheckBranch(base); err != nil {
		return "", "", err
	}
	src := f.repoDir(repo)
	if remote != "" {
		src = remote
	}
	mu := f.cloneLock(repo)
	mu.Lock()
	_, err = f.git(ctx, dir, fetchArgs(src, "+refs/heads/"+base+":"+baseRef(base))...)
	mu.Unlock()
	if err != nil {
		return "", "", fmt.Errorf("fetch base %s: %w", base, err)
	}
	sha, err := f.commitOf(ctx, dir, baseRef(base))
	if err != nil {
		return "", "", fmt.Errorf("base %s: %w", base, err)
	}
	return dir, sha, nil
}

// fetchBranch fetches a task's branch into fleetd's clone as data, from the canonical repo where agents commit, else
// from the push remote, and returns the clone and the branch's commit.
func (f *Fleet) fetchBranch(ctx context.Context, repo, task, branch string) (string, string, error) {
	dir, remote, err := f.clone(ctx, repo)
	if err != nil {
		return "", "", err
	}
	if err := safegit.CheckBranch(branch); err != nil {
		return "", "", err
	}
	spec := "+refs/heads/" + branch + ":" + incomingRef(task)
	mu := f.cloneLock(repo)
	mu.Lock()
	_, err = f.git(ctx, dir, fetchArgs(f.repoDir(repo), spec)...)
	if err != nil && remote != "" {
		_, err = f.git(ctx, dir, fetchArgs(remote, spec)...)
	}
	mu.Unlock()
	if err != nil {
		return "", "", fmt.Errorf("no branch %s to fetch: %w", branch, err)
	}
	sha, err := f.commitOf(ctx, dir, incomingRef(task))
	if err != nil {
		return "", "", fmt.Errorf("branch %s: %w", branch, err)
	}
	return dir, sha, nil
}

func (f *Fleet) commitOf(ctx context.Context, dir, ref string) (string, error) {
	out, err := f.git(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if sha := strings.TrimSpace(out); err == nil && sha != "" {
		return sha, nil
	}
	return "", errors.New("no commit at " + ref)
}

// pushBase pushes result to the base at url, over url's transport alone, only while that base is still the commit
// fleetd checked.
func (f *Fleet) pushBase(ctx context.Context, dir, url, base, checked, result string) error {
	_, err := f.git(ctx, dir, append(only(url), "push", "--porcelain", "--no-verify", "--force-with-lease=refs/heads/"+base+":"+checked,
		"--end-of-options", url, result+":refs/heads/"+base)...)
	return err
}

// advanceCanonical brings a merged base into the canonical repo by a hardened fetch from fleetd's clone, never a
// checkout there: its remote-tracking base always, its local base only forward and only where nobody has it checked out.
func (f *Fleet) advanceCanonical(ctx context.Context, repo, base, ref string, remote bool) error {
	canon := f.repoDir(repo)
	if remote {
		if name := f.pushRemoteName(); name != "" && !strings.ContainsAny(name, ":/") {
			if _, err := f.git(ctx, canon, fetchArgs(f.cloneDir(repo), "+"+ref+":refs/remotes/"+name+"/"+base)...); err != nil {
				return err
			}
		}
	}
	if f.checkedOut(ctx, canon, base) {
		return fmt.Errorf("%s is checked out in the canonical repo: it is not moved there (git merge --ff-only in that checkout)", base)
	}
	_, err := f.git(ctx, canon, fetchArgs(f.cloneDir(repo), ref+":refs/heads/"+base)...)
	return err
}

func (f *Fleet) pushRemoteName() string {
	if r := f.cfg.Merge.PushRemote; r != nil {
		return *r
	}
	return "origin"
}

// checkedOut says a worktree of dir has branch checked out.
func (f *Fleet) checkedOut(ctx context.Context, dir, branch string) bool {
	out, err := f.git(ctx, dir, "worktree", "list", "--porcelain")
	if err != nil {
		return true
	}
	for _, line := range strings.Split(out, "\n") {
		if line == "branch refs/heads/"+branch {
			return true
		}
	}
	return false
}
