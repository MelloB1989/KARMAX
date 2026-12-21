package safegit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrUnsafeRepo is what every refusal of the gate wraps.
var ErrUnsafeRepo = errors.New("unsafe repo")

// UnsafeRepoError is the gate's refusal: the repo's git dir and why.
type UnsafeRepoError struct {
	Repo   string
	Reason string
}

func (e *UnsafeRepoError) Error() string {
	return fmt.Sprintf("git: refusing %s: %s", e.Repo, e.Reason)
}

func (e *UnsafeRepoError) Unwrap() error { return ErrUnsafeRepo }

// AlertEvery is how often one repo is alerted on.
const AlertEvery = time.Hour

type verdict struct {
	stamp string
	Status
}

var gate = struct {
	sync.Mutex
	seen    map[string]verdict
	alerted map[string]time.Time
	gen     int // bumped when what is trusted may have changed
}{seen: map[string]verdict{}, alerted: map[string]time.Time{}}

// Retrusted drops every kept verdict: call it when a repo's trust changes.
func Retrusted() {
	gate.Lock()
	gate.gen++
	gate.Unlock()
}

// Check passes dir when its repo's config names no program and points
// nowhere outside it, or names only what the operator trusted; it reads the
// config with git config --file, which runs nothing. A verdict is kept until
// a file it read, or the trust, changes.
func Check(dir string) error {
	st := Inspect(dir)
	switch {
	case st.Err != nil:
		if ue := (*UnsafeRepoError)(nil); errors.As(st.Err, &ue) {
			alert(ue.Repo, ue.Reason, false)
		}
	case st.Warn != "":
		alert(st.Repo, st.Warn, true)
	}
	return st.Err
}

// Status is the gate's verdict on a repo, for Check and for a listing.
type Status struct {
	Repo  string // the common git dir
	State string // clean | trusted | untrusted | changed | refused
	Err   error  // nil when git may run
	Warn  string // a planted hook, which never runs
}

// Inspect is the gate's verdict on dir's repo, without alerting.
func Inspect(dir string) Status {
	gitDir, common, err := locate(dir)
	if err != nil {
		return Status{Repo: dir, State: "refused", Err: err}
	}
	files := configFiles(common)
	gate.Lock()
	gen := gate.gen
	gate.Unlock()
	stamp := fmt.Sprint(gen, ";", stampOf(append(slices.Clone(files), filepath.Join(gitDir, "commondir"),
		filepath.Join(common, "hooks"), filepath.Join(common, "objects", "info", "alternates"))))
	gate.Lock()
	v, ok := gate.seen[common]
	gate.Unlock()
	if !ok || v.stamp != stamp {
		v = verdict{stamp: stamp, Status: inspect(common, files)}
		gate.Lock()
		gate.seen[common] = v
		gate.Unlock()
	}
	return v.Status
}

// alert says a reason for a repo once an hour; a new reason is said at once.
func alert(repo, reason string, warn bool) {
	now, key := time.Now(), fmt.Sprint(warn, repo, reason)
	gate.Lock()
	last, ok := gate.alerted[key]
	if ok && now.Sub(last) < AlertEvery {
		gate.Unlock()
		return
	}
	gate.alerted[key] = now
	gate.Unlock()
	a := current().Alert
	if warn {
		a = current().Warn
	}
	if a != nil {
		a(repo, reason)
	}
}

// locate is dir's git dir and common dir, found the way git finds them
// (a .git dir or file up the tree, or dir a bare repo), without running git.
func locate(dir string) (gitDir, common string, err error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	for p := abs; ; p = filepath.Dir(p) {
		dot := filepath.Join(p, ".git")
		if fi, err := os.Stat(dot); err == nil {
			if fi.IsDir() {
				gitDir = dot
			} else if gitDir, err = readGitFile(dot); err != nil {
				return "", "", err
			}
			break
		}
		if isGitDir(p) {
			gitDir = p
			break
		}
		if filepath.Dir(p) == p {
			return "", "", fmt.Errorf("git: %s is not in a git repository", dir)
		}
	}
	common = gitDir
	if b, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		common = strings.TrimSpace(string(b))
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitDir, common)
		}
		if !isGitDir(common) {
			return "", "", &UnsafeRepoError{Repo: gitDir, Reason: "commondir is not a git dir"}
		}
	}
	return filepath.Clean(gitDir), filepath.Clean(common), nil
}

func readGitFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	d, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return "", fmt.Errorf("git: %s is not a gitdir file", path)
	}
	d = strings.TrimSpace(d)
	if !filepath.IsAbs(d) {
		d = filepath.Join(filepath.Dir(path), d)
	}
	if !isGitDir(d) {
		return "", fmt.Errorf("git: %s points at %s, not a git dir", path, d)
	}
	return d, nil
}

func isGitDir(p string) bool {
	if fi, err := os.Stat(filepath.Join(p, "HEAD")); err != nil || fi.IsDir() {
		return false
	}
	if _, err := os.Stat(filepath.Join(p, "commondir")); err == nil {
		return true
	}
	for _, d := range []string{"objects", "refs"} {
		if fi, err := os.Stat(filepath.Join(p, d)); err != nil || !fi.IsDir() {
			return false
		}
	}
	return true
}

// configFiles are the config files of a repo and all its worktrees.
func configFiles(common string) []string {
	files := []string{filepath.Join(common, "config"), filepath.Join(common, "config.worktree")}
	wts, _ := filepath.Glob(filepath.Join(common, "worktrees", "*", "config.worktree"))
	return append(files, wts...)
}

// stampOf is the size and mtime of each path (a dir's entries too), so a
// change to any of them is seen.
func stampOf(paths []string) string {
	var b strings.Builder
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			fmt.Fprintf(&b, "%s:-;", p)
			continue
		}
		fmt.Fprintf(&b, "%s:%d:%d:%o;", p, fi.Size(), fi.ModTime().UnixNano(), fi.Mode())
		if fi.IsDir() {
			ents, _ := os.ReadDir(p)
			for _, e := range ents {
				if ei, err := e.Info(); err == nil {
					fmt.Fprintf(&b, "%s:%d:%d:%o;", e.Name(), ei.Size(), ei.ModTime().UnixNano(), ei.Mode())
				}
			}
		}
	}
	return b.String()
}

// inspect is the gate's verdict on a repo.
func inspect(common string, files []string) Status {
	refuse := func(state, why string) Status {
		return Status{Repo: common, State: state, Err: &UnsafeRepoError{Repo: common, Reason: why}}
	}
	cur, soft, hard, err := snapshot(common, files)
	if err != nil {
		return refuse("refused", err.Error())
	}
	if hard != "" {
		return refuse("refused", hard+", which trust does not cover")
	}
	if why := badAlternates(common); why != "" {
		return refuse("refused", why)
	}
	st := Status{Repo: common, State: "clean", Warn: plantedHooks(common)}
	if soft == "" {
		return st
	}
	retrust := "; trust it with: fleetctl repo trust " + repoName(common)
	t, ok := Trust{}, false
	if look := current().Trusted; look != nil {
		t, ok = look(common)
	}
	switch {
	case !ok:
		return refuse("untrusted", soft+retrust)
	case !maps.Equal(t.Files, cur.Files):
		return refuse("changed", "config changed since it was trusted: "+diffKeys(t.Keys, cur.Keys)+retrust)
	}
	st.State = "trusted"
	return st
}

// configEntries lists one config file's key=value lines; includes are not
// followed, and git runs from / so that no repo of the caller's is read.
func configEntries(file string) ([][2]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append(Args("config"), "--file", file, "--no-includes", "--list", "-z")...)
	cmd.Dir, cmd.Env = "/", Env("GIT_CEILING_DIRECTORIES=/")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var kvs [][2]string
	for _, e := range bytes.Split(out, []byte{0}) {
		k, v, _ := strings.Cut(string(e), "\n")
		if k = strings.TrimSpace(k); k != "" {
			kvs = append(kvs, [2]string{k, v})
		}
	}
	return kvs, nil
}

// badAlternates is why objects/info/alternates points outside the repo, or "".
func badAlternates(common string) string {
	objects := filepath.Join(common, "objects")
	b, err := os.ReadFile(filepath.Join(objects, "info", "alternates"))
	if err != nil {
		return ""
	}
	root := filepath.Clean(common) + string(filepath.Separator)
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		p := l
		if !filepath.IsAbs(p) {
			p = filepath.Join(objects, p)
		}
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		if realRoot, err := filepath.EvalSymlinks(common); err == nil {
			root = realRoot + string(filepath.Separator)
		}
		if !strings.HasPrefix(filepath.Clean(p)+string(filepath.Separator), root) {
			return "objects/info/alternates points outside the repo"
		}
	}
	return ""
}

// plantedHooks names an executable hook that is not a sample; hooks never
// run (core.hooksPath=/dev/null), but one being there is worth knowing.
func plantedHooks(common string) string {
	ents, err := os.ReadDir(filepath.Join(common, "hooks"))
	if err != nil {
		return ""
	}
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".sample") || e.IsDir() {
			continue
		}
		if fi, err := e.Info(); err == nil && fi.Mode()&0o111 != 0 {
			return "hooks/" + e.Name() + " is an executable hook"
		}
	}
	return ""
}
