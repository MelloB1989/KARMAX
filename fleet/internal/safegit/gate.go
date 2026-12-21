package safegit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	err   error
	warn  string
}

var gate = struct {
	sync.Mutex
	seen    map[string]verdict
	alerted map[string]time.Time
}{seen: map[string]verdict{}, alerted: map[string]time.Time{}}

// Check passes dir when its repo's config names no program and points
// nowhere outside it; it reads the config with git config --file, which runs
// nothing. A verdict is kept until a file it read changes.
func Check(dir string) error {
	gitDir, common, err := locate(dir)
	if ue := (*UnsafeRepoError)(nil); errors.As(err, &ue) {
		alert(ue.Repo, ue.Reason, false)
	}
	if err != nil {
		return err
	}
	files := configFiles(gitDir, common)
	stamp := stampOf(append(slices.Clone(files), filepath.Join(gitDir, "commondir"),
		filepath.Join(common, "hooks"), filepath.Join(common, "objects", "info", "alternates")))
	gate.Lock()
	v, ok := gate.seen[gitDir]
	gate.Unlock()
	if !ok || v.stamp != stamp {
		v = verdict{stamp: stamp}
		v.warn, v.err = inspect(common, files)
		gate.Lock()
		gate.seen[gitDir] = v
		gate.Unlock()
	}
	switch {
	case v.err != nil:
		alert(common, v.err.(*UnsafeRepoError).Reason, false)
	case v.warn != "":
		alert(common, v.warn, true)
	}
	return v.err
}

func alert(repo, reason string, warn bool) {
	now, key := time.Now(), fmt.Sprint(warn, repo)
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

func configFiles(gitDir, common string) []string {
	files := []string{filepath.Join(common, "config"), filepath.Join(common, "config.worktree"),
		filepath.Join(gitDir, "config.worktree")}
	wts, _ := filepath.Glob(filepath.Join(common, "worktrees", "*", "config.worktree"))
	return slices.Compact(append(files, wts...))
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

// inspect is the gate's verdict on a repo: a refusal, or a warning that
// still lets it run.
func inspect(common string, files []string) (string, error) {
	refuse := func(why string) (string, error) { return "", &UnsafeRepoError{Repo: common, Reason: why} }
	for _, f := range files {
		if _, err := os.Stat(f); err != nil {
			continue
		}
		keys, err := configKeys(f)
		if err != nil {
			return refuse(fmt.Sprintf("%s: unreadable config", filepath.Base(f)))
		}
		for _, k := range keys {
			if Dangerous(k) {
				return refuse(fmt.Sprintf("%s sets %s", filepath.Base(f), k))
			}
		}
	}
	if why := badAlternates(common); why != "" {
		return refuse(why)
	}
	return plantedHooks(common), nil
}

// configKeys lists one config file's keys; includes are not followed, and
// git runs from / so that no repo of the caller's is read.
func configKeys(file string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append(Args("config"), "--file", file, "--no-includes", "--list", "--name-only", "-z")...)
	cmd.Dir, cmd.Env = "/", Env("GIT_CEILING_DIRECTORIES=/")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, k := range bytes.Split(out, []byte{0}) {
		if k := strings.TrimSpace(string(k)); k != "" {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

// Dangerous is whether a config key names a program git may run, or sends
// git somewhere else: such a key in a repo's own config refuses the repo.
func Dangerous(key string) bool {
	key = strings.ToLower(key)
	sec, rest, ok := strings.Cut(key, ".")
	if !ok {
		return false
	}
	sub, name := "", rest
	if i := strings.LastIndexByte(rest, '.'); i >= 0 {
		sub, name = rest[:i], rest[i+1:]
	}
	in := func(names ...string) bool { return slices.Contains(names, name) }
	switch sec {
	case "include", "includeif", "gpg", "credential", "uploadpack", "receive", "alias":
		return true
	case "filter":
		return sub != "" && in("clean", "smudge", "process")
	case "diff":
		return sub != "" && in("command", "textconv") || sub == "" && name == "external"
	case "merge":
		return sub != "" && name == "driver"
	case "core":
		return in("fsmonitor", "hookspath", "sshcommand", "pager", "editor", "askpass", "gitproxy", "worktree", "alternaterefscommand")
	case "sequence":
		return name == "editor"
	case "url":
		return sub != "" && in("insteadof", "pushinsteadof")
	case "http":
		return strings.Contains(name, "proxy")
	case "remote":
		return sub != "" && in("uploadpack", "receivepack", "proxy")
	}
	return false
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
