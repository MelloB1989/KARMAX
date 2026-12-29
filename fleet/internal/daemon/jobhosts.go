package daemon

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/safegit"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// dockerHosts runs jobs for real: sched's argv on fleetd's machine against
// each host's docker, and a tar of the worktree out of the agent's container.
type dockerHosts struct{ f *Fleet }

// packer writes a tar on w and says how it exited.
type packer func(w io.Writer) (target.Result, error)

// packLocal runs a pack argv on fleetd's machine.
func packLocal(ctx context.Context, argv []string) packer {
	return func(w io.Writer) (target.Result, error) {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		var stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr, cmd.WaitDelay = w, &stderr, target.WaitDelay
		err := cmd.Run()
		if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
			return target.Result{Exit: ee.ExitCode(), Stderr: stderr.String()}, nil
		}
		return target.Result{Stderr: stderr.String()}, err
	}
}

// packGitLocal tars a dir on fleetd's machine as packScript would in a
// container, its git run through safegit: a checkout's tracked and
// untracked files, ignored ones left out; otherwise all but .git and deps.
// The tar is written in Go, so no tar's flags (GNU's or bsdtar's) matter.
func packGitLocal(ctx context.Context, dir string) packer {
	return func(w io.Writer) (target.Result, error) {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return target.Result{}, err
		}
		defer root.Close()
		var names []string
		if _, err := root.Lstat(".git"); err == nil {
			var list bytes.Buffer
			for _, args := range [][]string{{"ls-files", "-z", "-c", "--"}, {"ls-files", "-z", "-o", "--exclude-standard", "--"}} {
				cmd, err := safegit.Command(ctx, dir, nil, args...)
				if err != nil {
					return target.Result{}, err
				}
				var stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &list, &stderr
				if err := cmd.Run(); err != nil {
					return target.Result{}, fmt.Errorf("git %s: %w: %s", args[0], err, clip(strings.TrimSpace(stderr.String()), 300))
				}
			}
			for n := range strings.SplitSeq(list.String(), "\x00") {
				if n != "" {
					names = append(names, n)
				}
			}
		} else {
			err := fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
				switch {
				case err != nil:
					return err
				case p == ".":
					return nil
				case d.Name() == ".git" || p == "node_modules" || p == ".venv":
					if d.IsDir() {
						return fs.SkipDir
					}
					return nil
				}
				names = append(names, p)
				return nil
			})
			if err != nil {
				return target.Result{}, err
			}
		}
		tw := tar.NewWriter(w)
		for _, n := range names {
			if err := ctx.Err(); err != nil {
				return target.Result{}, err
			}
			if err := tarEntry(tw, root, n); err != nil {
				return target.Result{}, err
			}
		}
		return target.Result{}, tw.Close()
	}
}

// tarEntry writes one file, dir or symlink of root to tw; one gone meanwhile
// is left out, as is anything else (a socket, a fifo).
func tarEntry(tw *tar.Writer, root *os.Root, name string) error {
	fi, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		link, err := root.Readlink(name)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		return writeHeader(tw, fi, link, name)
	case fi.IsDir():
		return writeHeader(tw, fi, "", name+"/")
	case !fi.Mode().IsRegular():
		return nil
	}
	f, err := root.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	defer f.Close()
	if fi, err = f.Stat(); err != nil {
		return err
	}
	if !fi.Mode().IsRegular() { // swapped for something else since the Lstat
		return nil
	}
	if err := writeHeader(tw, fi, "", name); err != nil {
		return err
	}
	if _, err := io.CopyN(tw, f, fi.Size()); err != nil {
		return fmt.Errorf("%s changed while it was read: %w", name, err)
	}
	return nil
}

func writeHeader(tw *tar.Writer, fi fs.FileInfo, link, name string) error {
	hdr, err := tar.FileInfoHeader(fi, link)
	if err != nil {
		return err
	}
	hdr.Name = name
	return tw.WriteHeader(hdr)
}

// maxTarTrail is how much may follow a tar's end marker: GNU tar pads to a record.
const maxTarTrail = 1 << 20

// unpack runs pack into a pipe and extracts the tar into stage.
func unpack(stage string, lim untarLimits, pack packer) (untarred, error) {
	pr, pw := io.Pipe()
	type result struct {
		u   untarred
		err error
	}
	unpacked := make(chan result, 1)
	go func() {
		u, err := untar(pr, stage, lim)
		if err == nil {
			var n int64
			if n, err = io.CopyN(io.Discard, pr, maxTarTrail); err == nil && n == maxTarTrail {
				err = fmt.Errorf("more than %d bytes follow the tar's end", maxTarTrail)
			} else if errors.Is(err, io.EOF) {
				err = nil
			}
		}
		pr.CloseWithError(err)
		unpacked <- result{u, err}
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
	return u.u, err
}

func (d *dockerHosts) Ship(ctx context.Context, agent, dir string, h sched.Host, sc sched.Config, jobID, image string) (shipped, error) {
	cp := d.f.cfg.Compute
	stage := filepath.Join(d.f.cfg.StateDir, "jobs", jobID)
	if err := os.RemoveAll(stage); err != nil {
		return shipped{}, err
	}
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return shipped{}, err
	}
	defer os.RemoveAll(stage)
	pctx, cancel := context.WithTimeout(ctx, cp.ShipTimeout)
	defer cancel()
	lim := untarLimits{MaxBytes: cp.MaxShipBytes, MaxFiles: cp.MaxShipFiles, Deny: cp.ShipDeny}
	var pack packer
	if agent == fleetdAgent { // fleetd's own job: the dir is on this machine
		pack = packGitLocal(pctx, dir)
	} else {
		argv := packArgs(dir, d.f.worktreeRoots(agent))
		pack = func(w io.Writer) (target.Result, error) { return d.f.box(agent).Rsh(pctx, argv, nil, w) }
	}
	u, err := unpack(stage, lim, pack)
	if err != nil {
		return shipped{}, fmt.Errorf("pack %s in %s: %w", dir, agent, err)
	}
	out := shipped{Skipped: u.Skipped}
	j, err := d.f.db.GetJob(jobID)
	if err != nil {
		return out, err
	}
	sent, err := dropDepDirs(stage)
	if err != nil {
		return out, err
	}
	// From here on only stage counts, fleetd's own copy: what becomes of the worktree meanwhile changes nothing.
	out.From = d.f.shippedFrom(pctx, agent, dir, j.Repo, stage, cp.ShipDeny)
	if !d.f.takesPrivate(h.Name) && (len(j.Secrets) > 0 || !out.From.Only || !slices.Contains(cp.PublicRepos, out.From.Repo)) {
		return out, errPrivateCode
	}
	argv, err := sc.RsyncTo(h, jobID, stage)
	if err != nil {
		return out, err
	}
	rctx, rcancel := context.WithTimeout(ctx, cp.ShipTimeout+time.Duration(float64(u.Bytes)/(cp.ShipMBps*1e6)*float64(time.Second)))
	defer rcancel()
	if _, err := run(rctx, argv, nil); err != nil {
		return out, fmt.Errorf("ship to %s: %w", h.Name, err)
	}
	// The record speaks of the files the job has, so they are counted there, whatever rsync says of itself.
	if argv, err = sc.CountArgs(h, jobID); err != nil {
		return out, err
	}
	said, err := run(rctx, argv, nil)
	if err != nil {
		return out, fmt.Errorf("count the files shipped to %s: %w", h.Name, err)
	}
	if got := strings.TrimSpace(string(said)); got != strconv.Itoa(sent) {
		why := fmt.Sprintf("the host has %s files, and %d were sent", clip(got, 20), sent)
		d.f.Log("job %s on %s: %s", jobID, h.Name, why)
		if out.From.Clean == nil || *out.From.Clean { // files that differ stay the agent's to put right
			out.From.Clean, out.From.NotCompared = nil, why
		}
	}
	if !d.f.cfg.Cache.On() {
		return out, nil
	}
	mounts, err := sc.CacheKey(os.DirFS(stage), image, jobID)
	if err != nil {
		return out, err
	}
	for _, m := range mounts {
		argv, err := sc.CacheInArgs(h, jobID, m)
		if err != nil {
			return out, err
		}
		if _, err := run(rctx, argv, nil); err != nil {
			return out, fmt.Errorf("restore %s cache on %s: %w", m.Tool, h.Name, err)
		}
	}
	out.Mounts = mounts
	return out, nil
}

// dropDepDirs removes the dependency dirs at any depth of dir, which come from the cache, and counts the files and links left.
func dropDepDirs(dir string) (files int, err error) {
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files++
			return nil
		}
		if p != dir && sched.InDepDir(d.Name()+"/") {
			if err := os.RemoveAll(p); err != nil {
				return err
			}
			return fs.SkipDir
		}
		return nil
	})
	return files, err
}

// untarLimits cap what one tar may unpack; zero is no cap. Deny are names
// (globs) kept back wherever they are in a path.
type untarLimits struct {
	MaxBytes int64
	MaxFiles int
	Deny     []string
}

// untarred is what an untar took: its files' bytes, and the entries the deny-list kept back.
type untarred struct {
	Bytes   int64
	Skipped []string
}

// shipDenied reports whether a clean relative path has a .git or a denied name
// in it, ignoring case; a pattern's trailing / is dropped, one with n names is held against each n in a row, and what
// one with ! matches is not denied, unless a directory above it is.
func shipDenied(name string, pats []string) (git, deny bool) {
	es := strings.Split(strings.ToLower(name), "/")
	for i, e := range es {
		if e == ".git" {
			return true, false
		}
		hit, but := false, false
		for _, p := range pats {
			p, not := strings.CutPrefix(p, "!")
			p = strings.ToLower(strings.TrimSuffix(p, "/"))
			at := e
			if n := strings.Count(p, "/"); n > i {
				continue
			} else if n > 0 {
				at = strings.Join(es[i-n:i+1], "/")
			}
			if ok, _ := path.Match(p, at); ok {
				hit, but = hit || !not, but || not
			}
		}
		deny = deny || hit && !but
	}
	return false, deny
}

// untar unpacks a tar stream into dir. It writes only through an os.Root of
// dir: an absolute or .. name, a symlink leaving dir (once every link is
// made, following the links it passes), an entry under a symlink, and a
// device or fifo are refused, and so is a tar past lim. Anything in a .git
// is left out, and what lim.Deny names is kept back and listed.
func untar(r io.Reader, dir string, lim untarLimits) (untarred, error) {
	var u untarred
	root, err := os.OpenRoot(dir)
	if err != nil {
		return u, err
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
	for n := 1; ; n++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return u, linksStayInside(dir)
		}
		if err != nil {
			return u, err
		}
		if lim.MaxFiles > 0 && n > lim.MaxFiles {
			return u, fmt.Errorf("more than %d entries", lim.MaxFiles)
		}
		name, err := tarName(hdr.Name)
		if err != nil {
			return u, err
		}
		if name == "." {
			continue
		}
		if git, deny := shipDenied(name, lim.Deny); git || deny {
			if deny && hdr.Typeflag != tar.TypeDir {
				u.Skipped = append(u.Skipped, name)
			}
			continue
		}
		if under(name) {
			return u, fmt.Errorf("tar entry %q is under a symlink", hdr.Name)
		}
		if parent := path.Dir(name); parent != "." {
			if err := root.MkdirAll(parent, 0o755); err != nil {
				return u, err
			}
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeReg:
			u.Bytes += hdr.Size
			if lim.MaxBytes > 0 && u.Bytes > lim.MaxBytes {
				return u, fmt.Errorf("past %d bytes", lim.MaxBytes)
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
				return u, fmt.Errorf("tar entry %q links to %q, outside the tree", hdr.Name, t)
			}
			if err = root.Symlink(t, name); err == nil {
				links[name] = true
			}
		case tar.TypeLink:
			var t string
			if t, err = tarName(hdr.Linkname); err == nil {
				if git, deny := shipDenied(t, lim.Deny); git || deny { // a denied file's content under another name
					if deny {
						u.Skipped = append(u.Skipped, name)
					}
					continue
				}
				if t == "." || under(t) {
					return u, fmt.Errorf("tar entry %q hard-links to %q", hdr.Name, hdr.Linkname)
				}
				err = root.Link(t, name)
			}
		default:
			return u, fmt.Errorf("tar entry %q is of type %q: only files, dirs and links are taken", hdr.Name, hdr.Typeflag)
		}
		if err != nil {
			return u, err
		}
	}
}

// linksStayInside refuses a tree with a symlink that resolves outside it.
func linksStayInside(dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if !resolvesInside(dir, filepath.ToSlash(rel)) {
			t, _ := os.Readlink(p)
			return fmt.Errorf("tar entry %q links to %q, which resolves outside the tree", filepath.ToSlash(rel), t)
		}
		return nil
	})
}

// resolvesInside follows a path in dir a name at a time, through each
// symlink it meets, and reports whether it stays inside dir.
func resolvesInside(dir, rel string) bool {
	var at []string
	todo := strings.Split(rel, "/")
	for hops := 0; len(todo) > 0; {
		c := todo[0]
		todo = todo[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			if len(at) == 0 {
				return false
			}
			at = at[:len(at)-1]
			continue
		}
		p := filepath.Join(append([]string{dir}, append(at, c)...)...)
		if fi, err := os.Lstat(p); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			at = append(at, c)
			continue
		}
		if hops++; hops > 40 {
			return false
		}
		t, err := os.Readlink(p)
		if err != nil || path.IsAbs(t) {
			return false
		}
		todo = append(strings.Split(t, "/"), todo...)
	}
	return true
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

func (d *dockerHosts) Follow(ctx context.Context, h sched.Host, sc sched.Config, jobID string, stdout, stderr io.Writer) (int, error) {
	lctx, stop := context.WithCancel(ctx)
	defer stop()
	logs := exec.CommandContext(lctx, h.Exec[0], append(slices.Clone(h.Exec[1:]), "logs", "-f", sched.ContainerName(jobID))...)
	logs.Stdout, logs.Stderr, logs.WaitDelay = stdout, stderr, target.WaitDelay // a child of it may keep the output open
	if err := logs.Start(); err != nil {
		return 0, err
	}
	defer func() {
		defer time.AfterFunc(d.f.logsTail, stop).Stop() // the exit code is known: a log that does not end must not hold it
		_ = logs.Wait()
	}()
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
// once it passes maxBytes or compute.max_fetch_bytes.
func (d *dockerHosts) Fetch(ctx context.Context, h sched.Host, sc sched.Config, jobID, dest string, maxBytes int64) error {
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
	lim := untarLimits{MaxBytes: cp.MaxFetchBytes, MaxFiles: cp.MaxShipFiles}
	if maxBytes > 0 && (lim.MaxBytes <= 0 || maxBytes < lim.MaxBytes) {
		lim.MaxBytes = maxBytes
	}
	_, err = unpack(dest, lim, packLocal(ctx, argv))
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

func (d *dockerHosts) Recorded(ctx context.Context, h sched.Host, sc sched.Config, jobID string) (int, bool, error) {
	argv, err := sc.RecordArgs(h, jobID)
	if err != nil {
		return 0, false, err
	}
	out, err := run(ctx, argv, nil)
	if err != nil {
		return 0, false, err
	}
	rec := strings.TrimSpace(string(out))
	if rec == "" {
		return 0, false, nil
	}
	code, err := strconv.Atoi(rec)
	if err != nil {
		return 0, false, fmt.Errorf("the job's exit record says %q", clip(rec, 100))
	}
	return code, true, nil
}

func (d *dockerHosts) Begun(ctx context.Context, h sched.Host, sc sched.Config, jobID string) (bool, error) {
	out, err := run(ctx, sched.InspectArgs(h, jobID), nil)
	if err == nil {
		st, _, err := sched.ParseInspect(string(out))
		if err != nil {
			return false, err
		}
		if st != "created" {
			return true, nil
		}
		// Without -f docker refuses one that started since.
		if _, err := run(ctx, append(slices.Clone(h.Exec), "rm", sched.ContainerName(jobID)), nil); err != nil {
			return false, err
		}
	} else if !strings.Contains(err.Error(), "No such") {
		return false, err
	}
	_, ended, err := d.Recorded(ctx, h, sc, jobID)
	return ended, err
}

func (d *dockerHosts) Stop(ctx context.Context, h sched.Host, jobID string) (bool, error) {
	_, err := run(ctx, append(slices.Clone(h.Exec), "kill", sched.ContainerName(jobID)), nil)
	if err != nil && strings.Contains(err.Error(), "is not running") {
		return false, nil
	}
	return err == nil, err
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
	c.Stdin, c.Stdout, c.Stderr, c.WaitDelay = stdin, &out, &stderr, target.WaitDelay
	start := time.Now()
	// ErrWaitDelay: it succeeded, and something it left (a shared ssh connection) still holds its output.
	if err := c.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = noAnswer{time.Since(start)}
		}
		if why := clip(strings.TrimSpace(stderr.String()), 300); why != "" {
			return out.Bytes(), fmt.Errorf("%s: %w: %s", argv[0], err, why)
		}
		return out.Bytes(), fmt.Errorf("%s: %w", argv[0], err)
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
