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
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/sched"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// dockerHosts runs jobs for real: sched's argv on fleetd's machine against
// each host's docker, and a tar of the worktree out of the agent's container.
type dockerHosts struct{ f *Fleet }

// packScript tars a worktree on stdout: a git checkout's tracked and
// untracked files, ignored ones left out; otherwise all but .git and deps.
const packScript = `cd "$1" || exit 1
if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  git ls-files -z -c -o --exclude-standard | tar --null --ignore-failed-read --no-recursion -T - -cf -
else
  tar --exclude=./.git --exclude=./node_modules --exclude=./.venv -cf - .
fi`

func (d *dockerHosts) Ship(ctx context.Context, agent, dir string, h sched.Host, sc sched.Config, jobID, image string) ([]sched.CacheMount, error) {
	stage := filepath.Join(d.f.cfg.StateDir, "jobs", jobID)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)
	pr, pw := io.Pipe()
	unpacked := make(chan error, 1)
	go func() { unpacked <- untar(pr, stage); pr.CloseWithError(io.EOF) }()
	var res target.Result
	var err error
	if agent == fleetdAgent { // fleetd's own job: the dir is on this machine
		cmd := exec.CommandContext(ctx, "sh", "-c", packScript, "sh", dir)
		var stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = pw, &stderr
		err = cmd.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res, err = target.Result{Exit: ee.ExitCode(), Stderr: stderr.String()}, nil
		}
	} else {
		res, err = d.f.box(agent).Rsh(ctx, []string{"sh", "-c", packScript, "sh", dir}, nil, pw)
	}
	pw.Close()
	if uerr := <-unpacked; err == nil && uerr != nil {
		err = fmt.Errorf("unpack the worktree: %w", uerr)
	}
	if err == nil && res.Exit != 0 && res.Exit != 2 { // tar's 2 is a file that went away meanwhile
		err = fmt.Errorf("pack %s in %s: exit %d: %s", dir, agent, res.Exit, clip(strings.TrimSpace(res.Stderr), 300))
	}
	if err != nil {
		return nil, err
	}
	argv, err := sc.RsyncTo(h, jobID, stage)
	if err != nil {
		return nil, err
	}
	if _, err := run(ctx, argv, nil); err != nil {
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
		if _, err := run(ctx, argv, nil); err != nil {
			return nil, fmt.Errorf("restore %s cache on %s: %w", m.Tool, h.Name, err)
		}
	}
	return mounts, nil
}

// untar unpacks a tar stream into dir: files, dirs and symlinks, none outside it.
func untar(r io.Reader, dir string) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(hdr.Name)
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("tar entry %q leaves the worktree", hdr.Name)
		}
		p := filepath.Join(dir, name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(p), 0o755); err == nil {
				var out *os.File
				if out, err = os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(hdr.Mode)&0o777|0o600); err == nil {
					_, err = io.Copy(out, tr)
					if cerr := out.Close(); err == nil {
						err = cerr
					}
				}
			}
		case tar.TypeSymlink:
			if err = os.MkdirAll(filepath.Dir(p), 0o755); err == nil {
				err = os.Symlink(hdr.Linkname, p)
			}
		}
		if err != nil {
			return err
		}
	}
}

func (d *dockerHosts) Start(ctx context.Context, h sched.Host, sc sched.Config, j sched.Job, image string, mounts []sched.CacheMount, env []byte) error {
	if len(env) > 0 {
		argv, err := sc.EnvFileArgs(h, j.ID)
		if err != nil {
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

func (d *dockerHosts) Follow(ctx context.Context, h sched.Host, sc sched.Config, jobID string, w io.Writer) (int, error) {
	logs := exec.CommandContext(ctx, h.Exec[0], append(slices.Clone(h.Exec[1:]), "logs", "-f", sched.ContainerName(jobID))...)
	logs.Stdout, logs.Stderr = w, w
	if err := logs.Start(); err != nil {
		return 0, err
	}
	out, werr := run(ctx, sched.WaitArgs(h, jobID), nil)
	_ = logs.Wait()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if werr != nil {
		// docker wait could not tell: the wrapper's record of it may.
		argv, err := sc.ExitArgs(h, jobID)
		if err == nil {
			out, err = run(ctx, argv, nil)
		}
		if err != nil {
			return 0, fmt.Errorf("the job's exit code was not read: %w (and %v)", werr, err)
		}
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, fmt.Errorf("docker wait said %q", clip(string(out), 100))
	}
	return code, nil
}

func (d *dockerHosts) Fetch(ctx context.Context, h sched.Host, sc sched.Config, jobID, dest string) error {
	argv, err := sc.RsyncFrom(h, jobID, dest)
	if err != nil {
		return err
	}
	_, err = run(ctx, argv, nil)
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
