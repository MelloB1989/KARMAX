package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

var viewName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)

// viewRuns caches each command's last result for views.min_every, so many
// TUIs refreshing one view run it once; one run per command at a time.
type viewRuns struct {
	mu   sync.Mutex
	runs map[string]*viewRunEntry
}

type viewRunEntry struct {
	mu  sync.Mutex
	res *fleetapi.ViewRunResult
}

// ViewRun runs a view's command on fleetd's machine, in the project's repo
// dir, once the operator approved its hash. ask files the approval of a new
// or changed command (never for a guest); until it is approved the result
// says waiting, with the command.
func (f *Fleet) ViewRun(ctx context.Context, in fleetapi.ViewRun, by string, ask bool, now time.Time) (*fleetapi.ViewRunResult, error) {
	p, err := f.db.Project(in.Project)
	if err != nil {
		return nil, notFoundProject(err)
	}
	if err := checkViewRun(in); err != nil {
		return nil, err
	}
	dir := filepath.Join(f.cfg.Code, p.Repo)
	files := viewFiles(dir, in.Argv)
	hash := fleetapi.ViewCommandHash(p.ID, in.View, in.Argv, files...)
	res := &fleetapi.ViewRunResult{Hash: hash, Command: fleetapi.CommandLine(in.Argv)}
	f.expire(now)
	as, err := f.db.ApprovalsFor(ledger.ApprovalView, hash)
	if err != nil {
		return nil, err
	}
	approved := false
	for _, a := range as {
		if a.State == ledger.Approved {
			approved = true
			break
		}
	}
	if !approved {
		for _, a := range as {
			switch a.State {
			case ledger.Pending:
				res.State, res.Approval = fleetapi.ViewRunWaiting, a.ID
				return res, nil
			case ledger.Denied:
				res.State, res.Approval, res.Note = fleetapi.ViewRunDenied, a.ID, a.Note
				return res, nil
			}
		}
		res.State = fleetapi.ViewRunWaiting
		if ask {
			if res.Approval, err = f.askView(ctx, *p, in, hash, files, by, now); err != nil {
				return nil, err
			}
		}
		return res, nil
	}

	e := f.viewEntry(hash)
	e.mu.Lock()
	defer e.mu.Unlock()
	if c := e.res; c != nil && now.Sub(c.At) < f.cfg.Views.MinEvery {
		return c, nil
	}
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = f.cfg.Views.CommandTimeout
	}
	timeout = min(timeout, fleetapi.ViewRunMax)
	out, truncated, err := f.runView(ctx, dir, in.Argv, timeout)
	res.State, res.Output, res.Truncated, res.At = fleetapi.ViewRunOK, out, truncated, now
	if err != nil {
		res.Error = err.Error()
	}
	e.res = res
	return res, nil
}

func checkViewRun(in fleetapi.ViewRun) error {
	if !viewName.MatchString(in.View) {
		return fmt.Errorf("%w: view %q: want a view's name", ErrBadInput, in.View)
	}
	if len(in.Argv) == 0 || strings.TrimSpace(in.Argv[0]) == "" {
		return fmt.Errorf("%w: the command is empty", ErrBadInput)
	}
	n := 0
	for _, a := range in.Argv {
		n += len(a)
		if strings.ContainsRune(a, 0) {
			return fmt.Errorf("%w: the command holds a NUL byte", ErrBadInput)
		}
	}
	if n > fleetapi.ViewRunMaxArgBytes || len(in.Argv) > 256 {
		return fmt.Errorf("%w: the command is longer than %d KiB", ErrBadInput, fleetapi.ViewRunMaxArgBytes>>10)
	}
	if in.Timeout < 0 || in.Timeout > fleetapi.ViewRunMax {
		return fmt.Errorf("%w: timeout %s: want at most %s", ErrBadInput, in.Timeout, fleetapi.ViewRunMax)
	}
	return nil
}

func (f *Fleet) viewEntry(hash string) *viewRunEntry {
	f.views.mu.Lock()
	defer f.views.mu.Unlock()
	if f.views.runs == nil {
		f.views.runs = map[string]*viewRunEntry{}
	}
	e := f.views.runs[hash]
	if e == nil {
		e = &viewRunEntry{}
		f.views.runs[hash] = e
	}
	return e
}

// askView files the approval of a view's command, for the operator alone,
// and tells them.
func (f *Fleet) askView(ctx context.Context, p ledger.Project, in fleetapi.ViewRun, hash string, files []string, by string, now time.Time) (int64, error) {
	args, _ := json.Marshal(map[string]any{"view": in.View, "argv": in.Argv, "dir": p.Repo, "files": files})
	cmd := fleetapi.CommandLine(in.Argv)
	ttl := f.cfg.Merge.ApprovalTTL
	if ttl <= 0 {
		ttl = 72 * time.Hour
	}
	requester := firstNonEmpty(p.Lead, "fleetd")
	id, err := f.db.AddApproval(ledger.Approval{Agent: requester, Tool: "view.command", Args: args,
		Reason: fmt.Sprintf("view %s of project %s runs on fleetd's host, in %s: %s (shown to %s)", in.View, p.ID, p.Repo, clip(cmd, 500), by),
		At:     now, Expires: now.Add(ttl), Kind: ledger.ApprovalView, Project: p.ID, Ref: hash})
	if err != nil {
		return 0, err
	}
	f.event("", "fleet.view_approval", "", map[string]any{"project": p.ID, "view": in.View, "approval": id})
	covers := ""
	if len(files) > 0 {
		covers = fmt.Sprintf("\nIt covers these files as they are now (a change asks again): %s", clip(strings.Join(filePaths(files), ", "), 500))
	}
	f.alert(ctx, "fleetd", fmt.Sprintf("Project %s: view %s wants to run a command on fleetd's host, in %s:\n%s%s\n"+
		"Only you may decide: fleetctl approve %d, or fleetctl deny %d --reason \"<why>\".", p.ID, in.View, p.Repo, clip(cmd, 1000), covers, id, id))
	return id, nil
}

// buildFiles are the files a build tool reads its recipes from.
var buildFiles = map[string][]string{
	"make": {"Makefile", "makefile", "GNUmakefile"},
	"just": {"justfile", "Justfile", ".justfile"},
	"npm":  {"package.json"},
	"pnpm": {"package.json"},
	"yarn": {"package.json"},
}

// viewFiles is "path sha256" of every repo file the command may run: each
// argv element, or word of one (an sh -c script), that is a regular file
// inside dir (no .., no symlink out), and the recipes of a build tool it
// starts. A file it names later, or a change to one, changes the hash.
func viewFiles(dir string, argv []string) []string {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer root.Close()
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimPrefix(filepath.ToSlash(p), "./")
		if p == "" || seen[p] || len(seen) >= 256 || !fs.ValidPath(p) {
			return
		}
		seen[p] = true
		st, err := root.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			return
		}
		fh, err := root.Open(p)
		if err != nil {
			return
		}
		defer fh.Close()
		h := sha256.New()
		if _, err := io.Copy(h, fh); err != nil {
			return
		}
		out = append(out, p+" "+hex.EncodeToString(h.Sum(nil)))
	}
	for _, a := range argv {
		add(a)
		for _, w := range strings.FieldsFunc(a, func(r rune) bool { return strings.ContainsRune(" \t\n;&|()<>'\"`", r) }) {
			add(w)
		}
	}
	tool := filepath.Base(argv[0])
	if tool == "sh" || tool == "bash" {
		for _, a := range argv[1:] {
			for _, w := range strings.FieldsFunc(a, func(r rune) bool { return strings.ContainsRune(" \t\n;&|()", r) }) {
				for _, b := range buildFiles[filepath.Base(w)] {
					add(b)
				}
			}
		}
	}
	for _, b := range buildFiles[tool] {
		add(b)
	}
	sort.Strings(out)
	return out
}

func filePaths(files []string) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i], _, _ = strings.Cut(f, " ")
	}
	return out
}

// runView runs argv in dir with a scrubbed environment, never as root,
// keeping at most fleetapi.ViewRunMaxOutput of its output.
func (f *Fleet) runView(ctx context.Context, dir string, argv []string, timeout time.Duration) ([]byte, bool, error) {
	if err := safegit.Check(dir); err != nil {
		return nil, false, fmt.Errorf("the repo's git config is not safe to run in: %v", err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = safegit.ChildEnv(viewEnv())
	cmd.WaitDelay = 2 * time.Second
	if err := sandboxView(cmd); err != nil {
		return nil, false, err
	}
	out, stderr := &capBuf{max: int(min(f.cfg.Views.MaxOutputBytes, fleetapi.ViewRunMaxOutput))}, &capBuf{max: 2 << 10}
	cmd.Stdout, cmd.Stderr = out, stderr
	err := cmd.Run()
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return nil, false, fmt.Errorf("timed out after %s", timeout)
	case err != nil:
		if s := strings.TrimSpace(stderr.b.String()); s != "" {
			return nil, false, fmt.Errorf("%v: %s", err, clip(s, 500))
		}
		return nil, false, err
	}
	return out.b.Bytes(), out.over, nil
}

// viewEnv is the little of fleetd's environment a view's command gets: no
// FLEET_*, tokens, keys or secrets, only where programs are and the locale.
func viewEnv() []string {
	env := []string{"PATH=" + firstNonEmpty(os.Getenv("PATH"), "/usr/local/bin:/usr/bin:/bin"), "LANG=C.UTF-8", "TERM=dumb", "NO_COLOR=1"}
	if os.Geteuid() == 0 {
		return append(env, "HOME=/nonexistent", "USER=nobody")
	}
	for _, k := range []string{"HOME", "USER", "TZ"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// capBuf keeps the first max bytes written to it.
type capBuf struct {
	b    bytes.Buffer
	max  int
	over bool
}

func (c *capBuf) Write(p []byte) (int, error) {
	if room := c.max - c.b.Len(); len(p) > room {
		c.b.Write(p[:max(0, room)])
		c.over = true
		return len(p), nil
	}
	return c.b.Write(p)
}
