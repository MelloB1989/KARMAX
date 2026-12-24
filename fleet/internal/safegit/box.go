package safegit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// Box is the git sandbox: a long-lived container that git for untrusted
// repos runs in, through docker exec. It has no network and no secrets,
// sees the untrusted dirs read-only at the same path, and writes only its
// own /tmp.
type Box struct {
	Name   string   // the container; DefaultBox when empty
	Image  string   // the agent image, which has git
	Docker []string // the docker CLI that reaches fleetd's own host; [docker] when empty
	User   string   // uid:gid it runs as, the code's owner's; never root
	Hide   []string // dirs under the untrusted ones it must not read: an empty tmpfs covers each
}

// DefaultBox is the box's container name.
const DefaultBox = "fleet-gitbox"

// The box's limits on one git call: its time when the context has none (and
// at most MaxBoxTime), and how much of its stdout and stderr come back.
const (
	BoxTimeout = 2 * time.Minute
	MaxBoxTime = 10 * time.Minute
	MaxOutput  = 64 << 20
	MaxStderr  = 64 << 10
)

// boxCheckEvery is how long the box is taken to be up after it was seen up.
const boxCheckEvery = 30 * time.Second

func (b Box) name() string {
	if b.Name == "" {
		return DefaultBox
	}
	return b.Name
}

func (b Box) docker() []string {
	if len(b.Docker) == 0 {
		return []string{"docker"}
	}
	return slices.Clone(b.Docker)
}

// untrusted is whether git in r runs in the box: r's work tree, git dir or
// common dir is under an untrusted dir.
func (o Options) untrusted(r repo) bool {
	for _, p := range []string{r.root, r.gitDir, r.common} {
		if p != "" && under(p, o.Untrusted) {
			return true
		}
	}
	return false
}

func under(p string, roots []string) bool {
	ps := []string{filepath.Clean(p)}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		ps = append(ps, real)
	}
	for _, root := range roots {
		rs := []string{filepath.Clean(root)}
		if real, err := filepath.EvalSymlinks(root); err == nil {
			rs = append(rs, real)
		}
		for _, p := range ps {
			for _, r := range rs {
				if p == r || strings.HasPrefix(p, r+string(filepath.Separator)) {
					return true
				}
			}
		}
	}
	return false
}

// hostWrite is whether args is plumbing that writes the repo and reads no
// filter, driver or other program from its config (the -c overrides turn
// off the rest): it runs on this host even for an untrusted repo, as the
// box cannot write the repo.
func hostWrite(args []string) bool {
	i := 0
	for i+1 < len(args) && args[i] == "-c" {
		i += 2
	}
	if i >= len(args) {
		return false
	}
	switch args[i] {
	case "update-ref", "symbolic-ref":
		return true
	case "worktree":
		return i+1 < len(args) && slices.Contains([]string{"remove", "unlock", "prune"}, args[i+1])
	}
	return false
}

// boxLook is held by the one that looks after the box; the others wait for
// it no longer than their own context.
var boxLook = make(chan struct{}, 1)

var boxState struct {
	sync.Mutex
	spec string
	seen time.Time
}

// runArgs is docker run's arguments for the box, but its name and label.
func (b Box) runArgs(roots []string) ([]string, error) {
	if b.Image == "" {
		return nil, errors.New("git sandbox: no image")
	}
	uid, _, _ := strings.Cut(b.User, ":")
	if n, err := strconv.Atoi(uid); err != nil || n <= 0 {
		return nil, fmt.Errorf("git sandbox: user %q: want a uid:gid that is not root", b.User)
	}
	a := []string{"--restart", "unless-stopped", "--network", "none", "--read-only",
		"--tmpfs", "/tmp:rw,nosuid,nodev,size=1g,mode=1777", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", "--user", b.User, "--pids-limit", "512", "--memory", "2g"}
	for _, r := range roots {
		a = append(a, "-v", r+":"+r+":ro")
	}
	for _, h := range b.Hide {
		a = append(a, "--tmpfs", h+":ro,size=4k,mode=755")
	}
	return append(a, "--entrypoint", "sleep", b.Image, "infinity"), nil
}

// ensureBox starts the box, or starts it again when it is down or was
// made from other options.
func ensureBox(ctx context.Context, o Options) error {
	b := o.Box
	ra, err := b.runArgs(o.Untrusted)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(b.name() + "\x00" + strings.Join(ra, "\x00")))
	spec := hex.EncodeToString(sum[:8])
	select {
	case boxLook <- struct{}{}:
		defer func() { <-boxLook }()
	case <-ctx.Done():
		return fmt.Errorf("git sandbox: %w", context.Cause(ctx))
	}
	boxState.Lock()
	up := boxState.spec == spec && time.Since(boxState.seen) < boxCheckEvery
	boxState.Unlock()
	if up {
		return nil
	}
	docker := func(limit time.Duration, args ...string) (string, error) {
		limit = cut(limit)
		lctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		cmd := boxCommand(lctx, append(b.docker(), args...))
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			if lctx.Err() != nil && ctx.Err() == nil {
				return "", fmt.Errorf("git sandbox: %w", &LimitError{What: "docker " + args[0], Limit: limit})
			}
			msg, _, _ := strings.Cut(strings.TrimSpace(errb.String()), "\n")
			return "", fmt.Errorf("git sandbox: docker %s: %w: %s", args[0], err, msg)
		}
		return strings.TrimSpace(out.String()), nil
	}
	hung := func(err error) bool { return err != nil && (errors.As(err, new(*LimitError)) || ctx.Err() != nil) }
	got, err := docker(dockerLook, "inspect", "--format", `{{.State.Running}} {{index .Config.Labels "fleet.gitbox"}}`, b.name())
	if hung(err) {
		return err // not that there is no box: docker does not answer
	}
	if err != nil || got != "true "+spec {
		if _, err := docker(dockerStart, "rm", "-f", b.name()); hung(err) {
			return err
		}
		if _, err := docker(dockerStart, append([]string{"run", "-d", "--name", b.name(), "--label", "fleet.gitbox=" + spec}, ra...)...); err != nil {
			return err
		}
	}
	boxState.Lock()
	boxState.spec, boxState.seen = spec, time.Now()
	boxState.Unlock()
	return nil
}

// boxCommand is docker's client for the box, with nothing of fleetd's.
func boxCommand(ctx context.Context, argv []string) *exec.Cmd {
	cmd := target.Gentle(exec.CommandContext(ctx, argv[0], argv[1:]...), boxGrace)
	cmd.Env = Env()
	return cmd
}

// boxScript runs "$@" with a time limit ($1 seconds), and passes on at
// most $2 bytes of its stdout and $3 of its stderr; its exit status is the
// command's (141 when it was cut).
const boxScript = `t=$1 o=$2 e=$3
shift 3
err=$(mktemp) || exit 125
exec 3>&1
rc=$( { { timeout -s KILL "$t" "$@" 2>"$err" 3>&- 4>&-; echo $? >&4; } | head -c "$o" >&3; } 4>&1 )
head -c "$e" "$err" >&2
rm -f "$err"
exit "${rc:-125}"
`

// boxArgv is the docker exec command line that runs argv in the box, with
// git's environment for r and extra, and nothing of fleetd's.
func boxArgv(ctx context.Context, o Options, r repo, dir string, extra, argv []string) ([]string, error) {
	if err := ensureBox(ctx, o); err != nil {
		return nil, err
	}
	t := BoxTimeout
	if d, ok := ctx.Deadline(); ok {
		t = time.Until(d)
	}
	t = min(max(t, time.Second), MaxBoxTime)
	a := append(o.Box.docker(), "exec", "-i", "-w", "/")
	env := append(append(append([]string{"HOME=/tmp", "LC_ALL=C"}, vars()...), r.gitEnv()...), extra...)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "GIT_SSH_COMMAND=") {
			a = append(a, "-e", kv)
		}
	}
	a = append(a, o.Box.name(), "sh", "-c", boxScript, "sh",
		strconv.Itoa(int((t+time.Second-1)/time.Second)), strconv.Itoa(MaxOutput), strconv.Itoa(MaxStderr))
	return append(a, argv...), nil
}

// Scratch is a temporary index for git to write in place of a repo's, and
// in the box a temporary object dir beside the repo's, so that what git
// writes with it never reaches the repo until Keep.
type Scratch struct {
	dir     string // on this host, or in the box's /tmp
	inBox   bool
	r       repo
	repoDir string
}

// NewScratch is a scratch for dir's repo, its index a copy of the repo's.
func NewScratch(ctx context.Context, dir string) (*Scratch, error) {
	r, err := resolve(dir)
	if err != nil {
		return nil, err
	}
	s := &Scratch{r: r, repoDir: dir}
	idx := filepath.Join(r.gitDir, "index")
	o := current()
	if !o.untrusted(r) {
		if s.dir, err = os.MkdirTemp("", "safegit-scratch-*"); err != nil {
			return nil, err
		}
		if err := copyRegular(idx, filepath.Join(s.dir, "index")); err != nil {
			os.RemoveAll(s.dir)
			return nil, fmt.Errorf("copy the index: %w", err)
		}
		return s, nil
	}
	s.inBox = true
	out, err := s.boxRun(ctx, "sh", "-c",
		`d=$(mktemp -d) && mkdir "$d/objects" && if [ -e "$1" ]; then [ -f "$1" ] && cp -p -- "$1" "$d/index"; fi && echo "$d"`, "sh", idx)
	if err != nil {
		return nil, fmt.Errorf("git sandbox: scratch: %w", err)
	}
	s.dir = strings.TrimSpace(string(out))
	if !strings.HasPrefix(s.dir, "/tmp/") {
		return nil, fmt.Errorf("git sandbox: scratch %q", s.dir)
	}
	return s, nil
}

// Env is git's environment for the scratch, to pass to Command.
func (s *Scratch) Env() []string {
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(s.dir, "index")}
	if s.inBox {
		env = append(env, "GIT_OBJECT_DIRECTORY="+filepath.Join(s.dir, "objects"),
			"GIT_ALTERNATE_OBJECT_DIRECTORIES="+filepath.Join(s.r.common, "objects"))
	}
	return env
}

// Keep copies the objects git wrote with the scratch into the repo: packed
// in the box, unpacked on this host by git unpack-objects, which reads no
// filter. On this host they are in the repo already.
func (s *Scratch) Keep(ctx context.Context) error {
	if !s.inBox {
		return nil
	}
	o := current()
	pack := append(append([]string{"git", "-C", s.repoDir}, s.r.gitFlags()...), Args("pack-objects", "--stdout", "-q")...)
	argv, err := boxArgv(ctx, o, s.r, s.repoDir, s.Env(), append([]string{"sh", "-c",
		`d=$1; shift; (cd "$d" && find . -type f) | sed -n 's,^\./\([0-9a-f][0-9a-f]\)/\([0-9a-f]*\)$,\1\2,p' | "$@"`,
		"sh", filepath.Join(s.dir, "objects")}, pack...))
	if err != nil {
		return err
	}
	from := boxCommand(ctx, argv)
	to := hostCommand(ctx, s.r, s.repoDir, nil, []string{"unpack-objects", "-q"})
	var ferr, terr bytes.Buffer
	from.Stderr, to.Stderr = &ferr, &terr
	if to.Stdin, err = from.StdoutPipe(); err != nil {
		return err
	}
	if err := from.Start(); err != nil {
		return err
	}
	if err := to.Run(); err != nil {
		_ = target.KillGroup(from)
		_ = from.Wait()
		return fmt.Errorf("git unpack-objects: %v: %s", err, firstLine(terr.String()))
	}
	if err := from.Wait(); err != nil {
		return fmt.Errorf("git sandbox: pack-objects: %v: %s", err, firstLine(ferr.String()))
	}
	return nil
}

// Close removes the scratch.
func (s *Scratch) Close() {
	if !s.inBox {
		os.RemoveAll(s.dir)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _ = s.boxRun(ctx, "rm", "-rf", "--", s.dir)
}

// boxRun is argv's stdout in the box.
func (s *Scratch) boxRun(ctx context.Context, argv ...string) ([]byte, error) {
	a, err := boxArgv(ctx, current(), s.r, s.repoDir, nil, argv)
	if err != nil {
		return nil, err
	}
	cmd := boxCommand(ctx, a)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%v: %s", err, firstLine(errb.String()))
	}
	return out, nil
}

// copyRegular copies a regular file and its mtime; there being none is no
// error.
func copyRegular(from, to string) error {
	fi, err := os.Stat(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", filepath.Base(from))
	}
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	return os.Chtimes(to, fi.ModTime(), fi.ModTime()) // git takes entries as new as the index for racy
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return l
}
