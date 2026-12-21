package daemon

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/sched"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// dockerHosts runs jobs for real: sched's argv on fleetd's machine against
// each host's docker, and a tar of the worktree out of the agent's container.
type dockerHosts struct{ f *Fleet }

// packScript tars a worktree on stdout: a git checkout's tracked and
// untracked files, ignored ones left out; otherwise all but .git and deps.
// Its args are the dir, how many roots follow, the roots the dir must
// resolve inside (none: anywhere), then the names never shipped untracked.
const packScript = `cd -P -- "$1" || exit 1
here=$(pwd -P) n=$2
shift 2
if [ "$n" -gt 0 ]; then
  ok=
  while [ "$n" -gt 0 ]; do case "$here/" in "$1"/?*) ok=1 ;; esac; shift; n=$((n-1)); done
  [ -n "$ok" ] || { echo "$here is not inside one of the agent's worktrees" >&2; exit 1; }
fi
if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  for p; do set -- "$@" -x "$p"; shift; done
  { git ls-files -z -c; git ls-files -z -o --exclude-standard "$@"; } | tar --null --ignore-failed-read --no-recursion -T - -cf -
else
  for p; do set -- "$@" --exclude="$p"; shift; done
  tar --exclude=./.git --exclude=./node_modules --exclude=./.venv "$@" -cf - .
fi`

// packArgs is packScript's argv for a dir.
func packArgs(dir string, roots, deny []string) []string {
	a := append([]string{"sh", "-c", packScript, "sh", dir, strconv.Itoa(len(roots))}, roots...)
	return append(a, deny...)
}

// packer writes a tar on w and says how it exited.
type packer func(w io.Writer) (target.Result, error)

// packLocal runs a pack argv on fleetd's machine.
func packLocal(ctx context.Context, argv []string) packer {
	return func(w io.Writer) (target.Result, error) {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		var stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = w, &stderr
		err := cmd.Run()
		if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
			return target.Result{Exit: ee.ExitCode(), Stderr: stderr.String()}, nil
		}
		return target.Result{Stderr: stderr.String()}, err
	}
}

// unpack runs pack into a pipe and extracts the tar into stage, returning its bytes.
func unpack(stage string, lim untarLimits, pack packer) (int64, error) {
	pr, pw := io.Pipe()
	type result struct {
		n   int64
		err error
	}
	unpacked := make(chan result, 1)
	go func() {
		n, err := untar(pr, stage, lim)
		if err == nil {
			_, err = io.Copy(io.Discard, pr) // GNU tar pads past the end marker
		}
		pr.CloseWithError(err)
		unpacked <- result{n, err}
	}()
	res, err := pack(pw)
	pw.Close()
	u := <-unpacked
	if u.err != nil {
		err = fmt.Errorf("unpack: %w", u.err)
	}
	if err == nil && res.Exit != 0 && res.Exit != 2 { // tar's 2 is a file that went away meanwhile
		err = fmt.Errorf("exit %d: %s", res.Exit, clip(strings.TrimSpace(res.Stderr), 300))
	}
	return u.n, err
}

func (d *dockerHosts) Ship(ctx context.Context, agent, dir string, h sched.Host, sc sched.Config, jobID, image string) ([]sched.CacheMount, error) {
	cp := d.f.cfg.Compute
	stage := filepath.Join(d.f.cfg.StateDir, "jobs", jobID)
	if err := os.RemoveAll(stage); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)
	pctx, cancel := context.WithTimeout(ctx, cp.ShipTimeout)
	defer cancel()
	lim := untarLimits{MaxBytes: cp.MaxShipBytes, MaxFiles: cp.MaxShipFiles}
	var pack packer
	if agent == fleetdAgent { // fleetd's own job: the dir is on this machine
		pack = packLocal(pctx, packArgs(dir, nil, cp.ShipDeny))
	} else {
		argv := packArgs(dir, d.f.worktreeRoots(agent), cp.ShipDeny)
		pack = func(w io.Writer) (target.Result, error) { return d.f.box(agent).Rsh(pctx, argv, nil, w) }
	}
	size, err := unpack(stage, lim, pack)
	if err != nil {
		return nil, fmt.Errorf("pack %s in %s: %w", dir, agent, err)
	}
	argv, err := sc.RsyncTo(h, jobID, stage)
	if err != nil {
		return nil, err
	}
	rctx, rcancel := context.WithTimeout(ctx, cp.ShipTimeout+time.Duration(float64(size)/(cp.ShipMBps*1e6)*float64(time.Second)))
	defer rcancel()
	if _, err := run(rctx, argv, nil); err != nil {
		return nil, fmt.Errorf("ship to %s: %w", h.Name, err)
	}
	if !d.f.cfg.Cache.On() {
		return nil, nil
	}
	mounts, err := sc.CacheKey(os.DirFS(stage), image, jobID)
	if err != nil {
		return nil, err
	}
	for _, m := range mounts {
		argv, err := sc.CacheInArgs(h, jobID, m)
		if err != nil {
			return nil, err
		}
		if _, err := run(rctx, argv, nil); err != nil {
			return nil, fmt.Errorf("restore %s cache on %s: %w", m.Tool, h.Name, err)
		}
	}
	return mounts, nil
}

// untarLimits cap what one tar may unpack; zero is no cap.
type untarLimits struct {
	MaxBytes int64
	MaxFiles int
}

// untar unpacks a tar stream into dir and returns the bytes of its files.
// It writes only through an os.Root of dir: an absolute or .. name, a
// symlink leaving dir, an entry under a symlink, and a device or fifo are
// refused, and so is a tar past lim.
func untar(r io.Reader, dir string, lim untarLimits) (int64, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	tr := tar.NewReader(r)
	links := map[string]bool{} // symlinks made so far
	under := func(name string) bool {
		for p := name; p != "."; p = path.Dir(p) {
			if links[p] {
				return true
			}
		}
		return false
	}
	var total int64
	for n := 1; ; n++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return total, nil
		}
		if err != nil {
			return total, err
		}
		if lim.MaxFiles > 0 && n > lim.MaxFiles {
			return total, fmt.Errorf("more than %d entries", lim.MaxFiles)
		}
		name, err := tarName(hdr.Name)
		if err != nil {
			return total, err
		}
		if name == "." {
			continue
		}
		if under(name) {
			return total, fmt.Errorf("tar entry %q is under a symlink", hdr.Name)
		}
		if parent := path.Dir(name); parent != "." {
			if err := root.MkdirAll(parent, 0o755); err != nil {
				return total, err
			}
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeReg:
			total += hdr.Size
			if lim.MaxBytes > 0 && total > lim.MaxBytes {
				return total, fmt.Errorf("past %d bytes", lim.MaxBytes)
			}
			var out *os.File
			if out, err = root.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(hdr.Mode)&0o777|0o600); err == nil {
				_, err = io.Copy(out, tr)
				if cerr := out.Close(); err == nil {
					err = cerr
				}
			}
		case tar.TypeSymlink:
			t := hdr.Linkname
			if t == "" || path.IsAbs(t) || !local(path.Join(path.Dir(name), t)) {
				return total, fmt.Errorf("tar entry %q links to %q, outside the tree", hdr.Name, t)
			}
			if err = root.Symlink(t, name); err == nil {
				links[name] = true
			}
		case tar.TypeLink:
			var t string
			if t, err = tarName(hdr.Linkname); err == nil {
				if t == "." || under(t) {
					return total, fmt.Errorf("tar entry %q hard-links to %q", hdr.Name, hdr.Linkname)
				}
				err = root.Link(t, name)
			}
		default:
			return total, fmt.Errorf("tar entry %q is of type %q: only files, dirs and links are taken", hdr.Name, hdr.Typeflag)
		}
		if err != nil {
			return total, err
		}
	}
}

// tarName is a tar entry's name, relative and clean; "." for the root.
func tarName(s string) (string, error) {
	if s == "" || path.IsAbs(s) || strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("tar entry %q: want a relative path", s)
	}
	name := path.Clean(s)
	if !local(name) {
		return "", fmt.Errorf("tar entry %q leaves the tree", s)
	}
	return name, nil
}

// local reports whether a clean relative path stays inside its root.
func local(p string) bool { return p != ".." && !strings.HasPrefix(p, "../") && !path.IsAbs(p) }

func (d *dockerHosts) Start(ctx context.Context, h sched.Host, sc sched.Config, j sched.Job, image string, mounts []sched.CacheMount, env []byte) error {
	ctx, cancel := context.WithTimeout(ctx, d.f.cfg.Compute.StartTimeout)
	defer cancel()
	if len(env) > 0 {
		argv, err := sc.SecretDirArgs(h)
		if err != nil {
			return err
		}
		if _, err := run(ctx, argv, nil); err != nil {
			return fmt.Errorf("make the env file dir on %s: %w", h.Name, err)
		}
		if argv, err = sc.EnvFileArgs(h, j.ID); err != nil {
			return err
		}
		if _, err := run(ctx, argv, bytes.NewReader(env)); err != nil {
			return fmt.Errorf("write the job's env on %s: %w", h.Name, err)
		}
	}
	var ms []sched.Mount
	for _, m := range mounts {
		ms = append(ms, m.Mount())
	}
	argv, err := sc.RunArgs(h, j, image, sc.JobDir(j.ID), ms)
	if err != nil {
		return err
	}
	_, err = run(ctx, argv, nil)
	return err
}

// followBackoff is the first and the longest wait between tries to learn how a job's container ended.
var followBackoff = [2]time.Duration{time.Second, 30 * time.Second}

func (d *dockerHosts) Follow(ctx context.Context, h sched.Host, sc sched.Config, jobID string, w io.Writer) (int, error) {
	logs := exec.CommandContext(ctx, h.Exec[0], append(slices.Clone(h.Exec[1:]), "logs", "-f", sched.ContainerName(jobID))...)
	logs.Stdout, logs.Stderr = w, w
	if err := logs.Start(); err != nil {
		return 0, err
	}
	defer logs.Wait()
	return waitExit(ctx, followBackoff, func(ctx context.Context) ([]byte, error) { return run(ctx, sched.WaitArgs(h, jobID), nil) },
		func(ctx context.Context) ([]byte, error) { return run(ctx, sched.InspectArgs(h, jobID), nil) },
		func(ctx context.Context) ([]byte, error) {
			argv, err := sc.ExitArgs(h, jobID)
			if err != nil {
				return nil, err
			}
			return run(ctx, argv, nil)
		})
}

// waitExit is a container's exit code: docker wait's, else docker inspect's
// once it has exited, else, only when the container is gone, the wrapper's
// record. Anything else is retried with backoff until ctx ends: a host that
// does not answer for a while is no failed job.
func waitExit(ctx context.Context, backoff [2]time.Duration, wait, inspect, recorded func(context.Context) ([]byte, error)) (int, error) {
	delay := backoff[0]
	for {
		out, err := wait(ctx)
		if err == nil {
			if code, err := strconv.Atoi(strings.TrimSpace(string(out))); err == nil {
				return code, nil
			}
		}
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		out, err = inspect(ctx)
		switch {
		case err == nil:
			if st, code, perr := sched.ParseInspect(string(out)); perr == nil && (st == "exited" || st == "dead") {
				return code, nil
			}
		case strings.Contains(err.Error(), "No such"):
			out, rerr := recorded(ctx)
			if rerr != nil {
				return 0, fmt.Errorf("the job's container is gone and its exit code was not read: %w", rerr)
			}
			code, perr := strconv.Atoi(strings.TrimSpace(string(out)))
			if perr != nil {
				return 0, fmt.Errorf("the job's container is gone and its exit record says %q", clip(string(out), 100))
			}
			return code, nil
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(delay):
		}
		delay = min(2*delay, backoff[1])
	}
}

// Fetch unpacks a tar of the job's artifacts into dest, stopping the copy
// once it passes compute.max_fetch_bytes.
func (d *dockerHosts) Fetch(ctx context.Context, h sched.Host, sc sched.Config, jobID, dest string) error {
	argv, err := sc.FetchArgs(h, jobID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp := d.f.cfg.Compute
	_, err = unpack(dest, untarLimits{MaxBytes: cp.MaxFetchBytes, MaxFiles: cp.MaxShipFiles}, packLocal(ctx, argv))
	return err
}

func (d *dockerHosts) SaveCache(ctx context.Context, h sched.Host, sc sched.Config, jobID string, m sched.CacheMount) (int64, error) {
	argv, err := sc.CacheOutArgs(h, jobID, m)
	if err != nil {
		return 0, err
	}
	out, err := run(ctx, argv, nil)
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && ee.ExitCode() == 3 {
		return 0, errCacheNotSaved
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
}

func (d *dockerHosts) Evict(ctx context.Context, h sched.Host, sc sched.Config, es []sched.CacheEntry) error {
	argv, err := sc.EvictArgs(h, es)
	if err != nil {
		return err
	}
	_, err = run(ctx, argv, nil)
	return err
}

func (d *dockerHosts) Cleanup(ctx context.Context, h sched.Host, sc sched.Config, jobID string) error {
	argvs, err := sc.CleanupArgs(h, jobID)
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range argvs {
		if _, err := run(ctx, a, nil); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (d *dockerHosts) Containers(ctx context.Context, h sched.Host) ([]sched.Container, error) {
	out, err := run(ctx, sched.OrphanScanArgs(h), nil)
	if err != nil {
		return nil, err
	}
	return sched.ParseContainers(string(out))
}

func (d *dockerHosts) Kill(ctx context.Context, h sched.Host, container string) error {
	_, err := run(ctx, append(slices.Clone(h.Exec), "rm", "-f", container), nil)
	return err
}

// run runs argv on fleetd's machine and returns its stdout.
func run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	if len(argv) == 0 {
		return nil, errors.New("nothing to run")
	}
	var out, stderr bytes.Buffer
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Stdin, c.Stdout, c.Stderr = stdin, &out, &stderr
	if err := c.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("%s: %w: %s", argv[0], err, clip(strings.TrimSpace(stderr.String()), 300))
	}
	return out.Bytes(), nil
}

func (d *dockerHosts) JobFiles(ctx context.Context, h sched.Host, sc sched.Config) ([]string, error) {
	argv, err := sc.JobFilesArgs(h)
	if err != nil {
		return nil, err
	}
	out, err := run(ctx, argv, nil)
	if err != nil {
		return nil, err
	}
	return sched.ParseJobFiles(string(out)), nil
}
