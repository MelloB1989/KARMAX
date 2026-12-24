package safegit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/target"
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
// config with git config --file -, which runs nothing. A verdict is kept
// while the sha256 of every config file's bytes, and the trust, stay the same.
func Check(dir string) error {
	_, err := resolve(dir)
	return err
}

// resolve is Check, and the repo git is then told to use.
func resolve(dir string) (repo, error) {
	r, st := inspectRepo(dir)
	switch {
	case st.Err != nil:
		if ue := (*UnsafeRepoError)(nil); errors.As(st.Err, &ue) {
			alert(ue.Repo, ue.Reason, false)
		}
	case st.Warn != "":
		alert(st.Repo, st.Warn, true)
	}
	return r, st.Err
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
	_, st := inspectRepo(dir)
	return st
}

func inspectRepo(dir string) (repo, Status) {
	r, err := locate(dir)
	if err != nil {
		return r, Status{Repo: dir, State: "refused", Err: err}
	}
	refuse := func(why string) Status {
		return Status{Repo: r.common, State: "refused", Err: &UnsafeRepoError{Repo: r.common, Reason: why}}
	}
	if why := badAlternates(r.common); why != "" {
		return r, refuse(why)
	}
	files, err := readConfigs(r)
	if err != nil {
		return r, refuse(err.Error())
	}
	gate.Lock()
	stamp := fmt.Sprint(gate.gen, ";", stampOf(files))
	v, ok := gate.seen[r.common]
	gate.Unlock()
	if !ok || v.stamp != stamp {
		v = verdict{stamp: stamp, Status: inspect(r.common, files)}
		gate.Lock()
		gate.seen[r.common] = v
		gate.Unlock()
	}
	st := v.Status
	if st.Err == nil {
		st.Warn = plantedHooks(r.common)
	}
	return r, st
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

// repo is where git is told its repo is: its git dir, common dir, and work
// tree ("" for a bare repo, or a dir inside a git dir).
type repo struct {
	gitDir, common, root string
}

// gitFlags put git on r, so that it finds no other repo than the gate read.
func (r repo) gitFlags() []string {
	f := []string{"--git-dir=" + r.gitDir}
	if r.root != "" {
		f = append(f, "--work-tree="+r.root)
	}
	return f
}

// gitEnv is the environment r needs beside Env's.
func (r repo) gitEnv() []string {
	top := r.root
	if top == "" {
		top = r.common
	}
	env := []string{"GIT_CEILING_DIRECTORIES=" + filepath.Dir(top)}
	if r.gitDir != r.common {
		env = append(env, "GIT_COMMON_DIR="+r.common)
	}
	return env
}

func unsafeRepo(repo, why string, a ...any) error {
	return &UnsafeRepoError{Repo: repo, Reason: fmt.Sprintf(why, a...)}
}

// locate is dir's repo, found the way git finds it (a .git dir or file up
// the tree, or dir a git dir itself) without running git, and checked to be
// a repo git takes as it is: a .git that is not one is refused, never passed
// over for what git would fall back to.
func locate(dir string) (repo, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return repo{}, err
	}
	var r repo
	for p := abs; ; p = filepath.Dir(p) {
		dot := filepath.Join(p, ".git")
		if fi, err := os.Stat(dot); err == nil {
			r.root = p
			if fi.IsDir() {
				r.gitDir = dot
			} else if r.gitDir, err = readGitFile(dot); err != nil {
				return repo{}, err
			}
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return repo{}, unsafeRepo(dot, "unreadable: %v", errors.Unwrap(err))
		}
		if looksGitDir(p) {
			r.gitDir = p
			break
		}
		if filepath.Dir(p) == p {
			return repo{}, fmt.Errorf("git: %s is not in a git repository", dir)
		}
	}
	r.gitDir = filepath.Clean(r.gitDir)
	r.common = r.gitDir
	if b, err := readSmall(filepath.Join(r.gitDir, "commondir")); err == nil {
		if r.common, err = commonOf(r, string(b)); err != nil {
			return repo{}, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return repo{}, unsafeRepo(r.gitDir, "commondir: %v", err)
	}
	if err := valid(r); err != nil {
		return repo{}, err
	}
	return r, nil
}

// commonOf is a linked worktree's common dir: only <common>/worktrees/<id>
// may name one, it must be that <common>, and the worktree it names back
// must be r's.
func commonOf(r repo, commondir string) (string, error) {
	c := strings.TrimSpace(commondir)
	if !filepath.IsAbs(c) {
		c = filepath.Join(r.gitDir, c)
	}
	c = filepath.Clean(c)
	parent := filepath.Dir(r.gitDir)
	if filepath.Base(parent) != "worktrees" || !samePath(c, filepath.Dir(parent)) {
		return "", unsafeRepo(r.gitDir, "commondir names %s, but a worktree's git dir must be <common>/worktrees/<id>", c)
	}
	if r.root != "" {
		b, err := readSmall(filepath.Join(r.gitDir, "gitdir"))
		if err != nil {
			return "", unsafeRepo(r.gitDir, "a worktree's git dir with no gitdir: %v", err)
		}
		back := strings.TrimSpace(string(b))
		if !filepath.IsAbs(back) {
			back = filepath.Join(r.gitDir, back)
		}
		if !samePath(back, filepath.Join(r.root, ".git")) {
			return "", unsafeRepo(r.gitDir, "its gitdir names another worktree than %s", r.root)
		}
	}
	return filepath.Dir(parent), nil
}

func samePath(a, b string) bool {
	if ra, err := filepath.EvalSymlinks(a); err == nil {
		a = ra
	}
	if rb, err := filepath.EvalSymlinks(b); err == nil {
		b = rb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func readGitFile(path string) (string, error) {
	b, err := readSmall(path)
	if err != nil {
		return "", unsafeRepo(path, "%v", err)
	}
	d, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return "", unsafeRepo(path, "not a gitdir file")
	}
	d = strings.TrimSpace(d)
	if !filepath.IsAbs(d) {
		d = filepath.Join(filepath.Dir(path), d)
	}
	return d, nil
}

// looksGitDir is git's own test of a dir it may take as a git dir.
func looksGitDir(p string) bool {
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

var headRe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// valid is whether r is a repo git takes as it is: HEAD parses, and the
// common dir has objects and refs, neither a symlink.
func valid(r repo) error {
	b, err := readSmall(filepath.Join(r.gitDir, "HEAD"))
	if err != nil {
		return unsafeRepo(r.gitDir, "HEAD: %v", err)
	}
	head := strings.TrimSpace(string(b))
	if ref, ok := strings.CutPrefix(head, "ref:"); ok {
		ref = strings.TrimSpace(ref)
		if !strings.HasPrefix(ref, "refs/") || CheckRef(ref, false) != nil {
			return unsafeRepo(r.gitDir, "HEAD names no ref git takes")
		}
	} else if !headRe.MatchString(head) {
		return unsafeRepo(r.gitDir, "HEAD is neither a ref nor an object name")
	}
	for _, d := range []string{"objects", "refs"} {
		fi, err := os.Lstat(filepath.Join(r.common, d))
		switch {
		case err != nil:
			return unsafeRepo(r.common, "no %s/: not a git dir", d)
		case fi.Mode()&fs.ModeSymlink != 0:
			return unsafeRepo(r.common, "%s/ is a symlink", d)
		case !fi.IsDir():
			return unsafeRepo(r.common, "%s is not a dir", d)
		}
	}
	return nil
}

// readSmall reads a regular file of a git dir: never a FIFO or a device, and
// never more than a MiB.
func readSmall(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	if fi.Size() > 1<<20 {
		return nil, fmt.Errorf("%s is over a MiB", filepath.Base(path))
	}
	return os.ReadFile(path)
}

// configFile is a config file git may read for a repo: its path under the
// common dir, and its bytes (nil when there is none).
type configFile struct {
	rel  string
	data []byte
}

// readConfigs reads the config files of r's repo and of all its worktrees,
// r's own config.worktree among them. One that is there but cannot be read
// is a refusal, not a file passed over.
func readConfigs(r repo) ([]configFile, error) {
	paths := []string{filepath.Join(r.common, "config"), filepath.Join(r.common, "config.worktree"),
		filepath.Join(r.gitDir, "config.worktree")}
	wts, err := filepath.Glob(filepath.Join(r.common, "worktrees", "*", "config.worktree"))
	if err != nil {
		return nil, err
	}
	paths = append(paths, wts...)
	var files []configFile
	seen := map[string]bool{}
	for _, p := range paths {
		rel, err := filepath.Rel(r.common, p)
		if err != nil || seen[rel] {
			continue
		}
		seen[rel] = true
		data, err := readSmall(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return nil, fmt.Errorf("%s: unreadable config: %v", rel, err)
		}
		files = append(files, configFile{rel: rel, data: data})
	}
	return files, nil
}

// stampOf is the sha256 of each config file's bytes.
func stampOf(files []configFile) string {
	var b strings.Builder
	for _, f := range files {
		sum := sha256.Sum256(f.data)
		fmt.Fprintf(&b, "%s:%s;", f.rel, hex.EncodeToString(sum[:]))
	}
	return b.String()
}

// inspect is the gate's verdict on a repo's config.
func inspect(common string, files []configFile) Status {
	refuse := func(state, why string) Status {
		return Status{Repo: common, State: state, Err: &UnsafeRepoError{Repo: common, Reason: why}}
	}
	cur, soft, hard, err := snapshot(files)
	if err != nil {
		return refuse("refused", err.Error())
	}
	if hard != "" {
		return refuse("refused", hard+", which trust does not cover")
	}
	st := Status{Repo: common, State: "clean"}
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

// configEntries lists the key=value lines of a config file's bytes, read by
// git from stdin so that what is parsed is what was hashed; includes are not
// followed, and git runs from / so that no repo of the caller's is read.
func configEntries(data []byte) ([][2]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := target.Gentle(exec.CommandContext(ctx, "git", append(Args("config"), "--file", "-", "--no-includes", "--list", "-z")...), time.Second)
	cmd.Dir, cmd.Env, cmd.Stdin = "/", Env("GIT_CEILING_DIRECTORIES=/"), bytes.NewReader(data)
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

// maxAlternates is how deep git follows alternates of alternates.
const maxAlternates = 5

// badAlternates is why the repo's objects dir is not its own: a symlink, or
// alternates, at any depth, that point outside it; or "".
func badAlternates(common string) string {
	objects := filepath.Join(common, "objects")
	if fi, err := os.Lstat(objects); err != nil || fi.Mode()&fs.ModeSymlink != 0 {
		return "objects/ is a symlink"
	}
	root, err := filepath.EvalSymlinks(objects)
	if err != nil {
		return "objects/ cannot be resolved"
	}
	seen := map[string]bool{}
	var walk func(dir string, depth int) string
	walk = func(dir string, depth int) string {
		b, err := readSmall(filepath.Join(dir, "info", "alternates"))
		if errors.Is(err, fs.ErrNotExist) {
			return ""
		}
		if err != nil {
			return "objects/info/alternates: " + err.Error()
		}
		if depth >= maxAlternates {
			return "objects/info/alternates nest too deep"
		}
		for _, l := range strings.Split(string(b), "\n") {
			l = strings.TrimSpace(l)
			if l == "" || strings.HasPrefix(l, "#") {
				continue
			}
			if strings.HasPrefix(l, `"`) {
				return "objects/info/alternates has a quoted path"
			}
			p := l
			if !filepath.IsAbs(p) {
				p = filepath.Join(dir, p)
			}
			real, err := filepath.EvalSymlinks(p)
			if err != nil {
				real = filepath.Clean(p)
			}
			if real != root && !strings.HasPrefix(real, root+string(filepath.Separator)) {
				return "objects/info/alternates points outside the repo's objects"
			}
			if seen[real] {
				continue
			}
			seen[real] = true
			if why := walk(real, depth+1); why != "" {
				return why
			}
		}
		return ""
	}
	return walk(root, 0)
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
