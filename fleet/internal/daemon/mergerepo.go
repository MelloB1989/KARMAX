package daemon

import (
	"cmp"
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

// only lets one command use the transport proto, and no other (runGit reads it).
func only(proto string) []string {
	return []string{"-c", "protocol." + proto + ".allow=always"}
}

// fetchArgs is a hardened fetch from src of refspecs, over proto alone; src's own upload-pack setting never applies.
func fetchArgs(proto, src string, refspecs ...string) []string {
	args := append(append(only(proto), hardened...), "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules",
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

// remote is where repo's base is fetched from and pushed to: fleet.yaml's push remote, by URL, its transport and the
// environment that carries its token. A shared repo's own remotes are never read; with none set, merges are refused.
type remote struct {
	url, proto string
	env        []string
}

var errNoPushRemote = errors.New("no push remote: set merge.push_remote (or merge.push_remotes.<repo>) in fleet.yaml to an ssh://, user@host:path or https:// URL")

func (f *Fleet) pushRemote(repo string) (remote, error) {
	u := f.cfg.Merge.PushURL(repo)
	if u == "" {
		return remote{}, fmt.Errorf("%w: repo %s: %w", ErrConflict, repo, errNoPushRemote)
	}
	if f.merges.fileRemotes && filepath.IsAbs(u) {
		return remote{url: u, proto: "file"}, nil // tests only
	}
	proto, err := safegit.URLProtocol(u)
	if err != nil {
		return remote{}, fmt.Errorf("%w: repo %s: push remote: %v", ErrConflict, repo, err)
	}
	rem := remote{url: u, proto: proto}
	if name := f.cfg.Merge.PushTokenEnv; name != "" && proto == "https" {
		tok := os.Getenv(name)
		if tok == "" {
			return remote{}, fmt.Errorf("%w: repo %s: push remote: %s, its token's variable, is empty", ErrConflict, repo, name)
		}
		rem.env = safegit.TokenEnv(u, cmp.Or(f.cfg.Merge.PushTokenUser, "x-access-token"), tok)
	}
	return rem, nil
}

// remoteGit is git with args, a fetch from or push to rem, with rem's token in its environment.
func (f *Fleet) remoteGit(ctx context.Context, dir string, rem remote, args ...string) (string, error) {
	if len(rem.env) == 0 {
		return f.git(ctx, dir, args...)
	}
	return runGitEnv(ctx, dir, rem.env, args...)
}

// clone is fleetd's clone of repo, made on first use, and repo's push remote.
func (f *Fleet) clone(ctx context.Context, repo string) (string, remote, error) {
	if repo == "" || repo != filepath.Base(repo) || strings.HasPrefix(repo, ".") {
		return "", remote{}, fmt.Errorf("repo %q is no directory name", repo)
	}
	rem, err := f.pushRemote(repo)
	if err != nil {
		return "", remote{}, err
	}
	dir, err := f.cloneOf(ctx, repo)
	return dir, rem, err
}

// cloneOf is fleetd's clone of repo, made on first use.
func (f *Fleet) cloneOf(ctx context.Context, repo string) (string, error) {
	mu := f.cloneLock(repo)
	mu.Lock()
	defer mu.Unlock()
	dir := f.cloneDir(repo)
	if _, err := os.Stat(filepath.Join(dir, "config")); err != nil {
		if err := f.makeClone(ctx, dir); err != nil {
			_ = os.RemoveAll(dir)
			return "", fmt.Errorf("fleetd's clone of %s: %w", repo, err)
		}
	}
	return dir, nil
}

func (f *Fleet) makeClone(ctx context.Context, dir string) error {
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
	for _, kv := range [][2]string{{"transfer.fsckObjects", "true"}, {"user.name", "fleetd"}, {"user.email", "fleetd@localhost"}} {
		if _, err := f.git(ctx, dir, "config", kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}

// baseRef holds a base's commit in fleetd's clone, as fetched.
func baseRef(base string) string { return "refs/fleet/base/" + base }

// incomingRef holds a task's branch in fleetd's clone, as fetched.
func incomingRef(task string) string {
	sum := sha256.Sum256([]byte(task))
	return "refs/fleet/incoming/" + hex.EncodeToString(sum[:8])
}

// fetchBase fetches the base into fleetd's clone from the push remote, and returns the clone and the base's commit.
// Any failure fails: a stale base is never used.
func (f *Fleet) fetchBase(ctx context.Context, repo, base string) (string, string, error) {
	dir, rem, err := f.clone(ctx, repo)
	if err != nil {
		return "", "", err
	}
	if err := safegit.CheckBranch(base); err != nil {
		return "", "", err
	}
	mu := f.cloneLock(repo)
	mu.Lock()
	_, err = f.remoteGit(ctx, dir, rem, fetchArgs(rem.proto, rem.url, "+refs/heads/"+base+":"+baseRef(base))...)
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
	dir, rem, err := f.clone(ctx, repo)
	if err != nil {
		return "", "", err
	}
	if err := safegit.CheckBranch(branch); err != nil {
		return "", "", err
	}
	spec := "+refs/heads/" + branch + ":" + incomingRef(task)
	mu := f.cloneLock(repo)
	mu.Lock()
	_, err = f.git(ctx, dir, fetchArgs("file", f.repoDir(repo), spec)...)
	if err != nil {
		_, err = f.remoteGit(ctx, dir, rem, fetchArgs(rem.proto, rem.url, spec)...)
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

// pushBase pushes result to the base at the push remote, over its transport alone, only while that base is still the
// commit fleetd checked.
func (f *Fleet) pushBase(ctx context.Context, dir string, rem remote, base, checked, result string) error {
	_, err := f.remoteGit(ctx, dir, rem, append(only(rem.proto), "push", "--porcelain", "--no-verify", "--force-with-lease=refs/heads/"+base+":"+checked,
		"--end-of-options", rem.url, result+":refs/heads/"+base)...)
	return err
}

// advanceCanonical brings a pushed base into the canonical repo by a hardened fetch from fleetd's clone, never a
// checkout there: its origin/<base> always, its local base only forward and only where nobody has it checked out.
func (f *Fleet) advanceCanonical(ctx context.Context, repo, base, ref string) error {
	canon := f.repoDir(repo)
	if err := f.advanceOrigin(ctx, repo, base, ref); err != nil {
		return err
	}
	if f.checkedOut(ctx, canon, base) {
		return fmt.Errorf("%s is checked out in the canonical repo: it is not moved there (git merge --ff-only in that checkout)", base)
	}
	_, err := f.git(ctx, canon, fetchArgs("file", f.cloneDir(repo), ref+":refs/heads/"+base)...)
	return err
}

// advanceOrigin moves the canonical repo's origin/<base> to ref of fleetd's clone.
func (f *Fleet) advanceOrigin(ctx context.Context, repo, base, ref string) error {
	_, err := f.git(ctx, f.repoDir(repo), fetchArgs("file", f.cloneDir(repo), "+"+ref+":refs/remotes/origin/"+base)...)
	return err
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
