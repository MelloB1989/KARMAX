package safegit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// HelperArg is the argument that makes a program that calls ServeHelper
// first run git through the gate for a shell script, and exit:
// <program> __safegit -C <dir> <git args>, or --git-dir=<dir> in place of
// -C <dir>. The gate is its parent's: the helper asks the process that
// started the script (HelperEnv) for the command, which that process's
// Options shape, and runs it.
const HelperArg = "__safegit"

// helperSock is the environment variable that names the parent's socket.
const helperSock = "FLEET_SAFEGIT_SOCK"

// TempEnv names the temporary directory fleetd made for a script's run: the
// only place the helper takes a GIT_INDEX_FILE from.
const TempEnv = "FLEET_SAFEGIT_TMP"

// passed are the variables of the script's the helper gives git: a temporary
// index (rescues snapshot with one), and who a rescue commit is by.
var passed = []string{"GIT_INDEX_FILE", "GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"}

// passEnv is the script's passed variables, or why one is refused: an index
// not directly in TempEnv's directory, a name or email with a control
// character. A refused one is never dropped: git would use the repo's own
// index.
func passEnv() ([]string, error) {
	var out []string
	for _, k := range passed {
		v, ok := os.LookupEnv(k)
		if !ok {
			continue
		}
		if k == "GIT_INDEX_FILE" {
			if err := tempIndex(v); err != nil {
				return nil, err
			}
		} else if strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return nil, fmt.Errorf("safegit: %s holds a control character", k)
		}
		out = append(out, k+"="+v)
	}
	return out, nil
}

// tempIndex checks an index path is a file directly in TempEnv's directory,
// itself in no git dir.
func tempIndex(p string) error {
	tmp := os.Getenv(TempEnv)
	if tmp == "" || !filepath.IsAbs(tmp) || !filepath.IsAbs(p) {
		return fmt.Errorf("safegit: GIT_INDEX_FILE %q is not in fleetd's temporary directory", p)
	}
	rt, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		return fmt.Errorf("safegit: %s: %w", TempEnv, err)
	}
	rd, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil || rd != rt || slices.Contains(strings.Split(rt, string(filepath.Separator)), ".git") {
		return fmt.Errorf("safegit: GIT_INDEX_FILE %q is not in fleetd's temporary directory", p)
	}
	if fi, err := os.Lstat(p); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("safegit: GIT_INDEX_FILE %q is no file", p)
	}
	return nil
}

var serving atomic.Bool

// ServeHelper is the first call of a program's main: when os.Args asks for
// the helper, it runs it and exits; else it marks the program as one that
// serves it.
func ServeHelper() {
	serving.Store(true)
	if len(os.Args) < 2 || os.Args[1] != HelperArg {
		return
	}
	os.Exit(helper(os.Args[2:]))
}

// HelperArgv is the argv a script runs git with, through the gate: this
// program's own helper, or false when it does not serve one (git then fails,
// and the script must take that as git refusing).
func HelperArgv() []string {
	if !serving.Load() {
		return []string{"false"}
	}
	self, err := os.Executable()
	if err != nil {
		return []string{"false"}
	}
	return []string{self, HelperArg}
}

func helper(args []string) int {
	var dir string
	switch {
	case len(args) >= 2 && args[0] == "-C":
		dir, args = args[1], args[2:]
	case len(args) >= 1 && strings.HasPrefix(args[0], "--git-dir="):
		dir, args = strings.TrimPrefix(args[0], "--git-dir="), args[1:]
	}
	var extra []string
	if len(args) > 0 && args[0] == "--no-optional-locks" {
		extra, args = []string{"GIT_OPTIONAL_LOCKS=0"}, args[1:]
	}
	if dir == "" || len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "safegit: want -C <dir> or --git-dir=<dir>, then a git command")
		return 2
	}
	env, err := passEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	extra = append(extra, env...)
	return run(dir, extra, append(seeAll(dir), args...))
}

// seeAll is the -c pairs that keep the repo's config from hiding a change
// from a script that may delete the work tree: an exec bit, an edit of the
// same size and time, and a name that differs from a tracked one only in
// case. The last only where dir holds a .git that is not also .GIT: on a file
// system that does not tell them apart no such file can be, and git without
// core.ignoreCase would call a clean work tree dirty.
func seeAll(dir string) []string {
	c := []string{"-c", "core.fileMode=true", "-c", "core.checkStat=default"}
	lower, err := os.Stat(filepath.Join(dir, ".git"))
	if err != nil {
		return c
	}
	if upper, err := os.Stat(filepath.Join(dir, ".GIT")); err == nil && os.SameFile(lower, upper) {
		return c
	}
	return append(c, "-c", "core.ignoreCase=false")
}

// helperReq is what the helper asks its parent; helperPlan is the answer.
type helperReq struct {
	Dir   string   `json:"dir"`
	Extra []string `json:"extra"`
	Args  []string `json:"args"`
	// Stopped says the plan it was given ran past this limit and was stopped.
	Stopped time.Duration `json:"stopped,omitempty"`
}

type helperPlan struct {
	Argv  []string      `json:"argv"`
	Env   []string      `json:"env"`
	Err   string        `json:"err"`
	Limit time.Duration `json:"limit"` // how long it may run
	Grace time.Duration `json:"grace"` // and how long it has to stop
	Box   bool          `json:"box"`   // it runs in the box, which has a limit of its own
}

func run(dir string, extra, args []string) int {
	req := helperReq{Dir: dir, Extra: extra, Args: args}
	p, err := askParent(req)
	switch {
	case err != nil:
		fmt.Fprintln(os.Stderr, "safegit:", err)
		return 128
	case p.Err != "" || len(p.Argv) == 0:
		fmt.Fprintln(os.Stderr, p.Err)
		return 128
	}
	// The script's end (SIGTERM to its group) ends git too, which is in a
	// group of its own.
	asked, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(asked, p.Limit)
	defer cancel()
	code, err := runPlan(ctx, p, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "safegit:", err)
	}
	over := time.Duration(0)
	switch {
	case asked.Err() != nil:
	case ctx.Err() != nil:
		over = p.Limit
	case p.Box && code == boxKilled:
		over = BoxTimeout
	}
	if over != 0 {
		// Told before this exits, so that the script does nothing with what
		// git had written by then.
		req.Stopped = over
		_, _ = askParent(req)
		fmt.Fprintln(os.Stderr, "safegit:", &LimitError{What: gitIn(dir, args), Limit: over})
		return max(code, 128)
	}
	return code
}

// runPlan runs a plan, its stdout to w, and is its exit code. It returns once
// the command has ended and what it wrote is passed on, though a process it
// started still holds the pipe.
func runPlan(ctx context.Context, p helperPlan, w io.Writer) (int, error) {
	r, pw, err := os.Pipe()
	if err != nil {
		return 128, err
	}
	defer r.Close()
	cmd := target.Gentle(exec.CommandContext(ctx, p.Argv[0], p.Argv[1:]...), p.Grace)
	cmd.Env = p.Env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, pw, os.Stderr
	err = cmd.Start()
	pw.Close()
	if err != nil {
		return 128, err
	}
	ended := make(chan struct{})
	copied := make(chan error, 1)
	go func() {
		copied <- pump(w, r, ended, pipeQuiet)
		r.Close() // w is gone: git must not wait for it
	}()
	err = cmd.Wait()
	close(ended)
	if cerr := <-copied; err == nil && cerr != nil {
		return 128, cerr
	}
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
		if code := ee.ExitCode(); code >= 0 {
			return code, nil
		}
		return 128, nil // a signal's; never 1, which some git commands answer no with
	}
	if err != nil {
		return 128, err
	}
	return 0, nil
}

// gitIn names a git command for a person.
func gitIn(dir string, args []string) string { return "git " + subcommand(args) + " in " + dir }

// askParent asks the process that serves the gate.
func askParent(q helperReq) (p helperPlan, err error) {
	sock := os.Getenv(helperSock)
	if sock == "" {
		return p, errors.New("the helper runs only under a program that serves its gate (HelperEnv)")
	}
	c, err := net.DialTimeout("unix", sock, 10*time.Second)
	if err != nil {
		return p, err
	}
	defer c.Close()
	if err := json.NewEncoder(c).Encode(q); err != nil {
		return p, err
	}
	err = json.NewDecoder(io.LimitReader(c, 1<<20)).Decode(&p)
	return p, err
}

// HelperEnv serves the gate to the helpers a script starts: the variables
// to give the script, and stop, to call once it is done. Each helper's
// command is made here, by Command, with this process's Options. Once ctx
// ends no helper gets one. over is told of each that ran past its limit
// (LimitError), before the script sees its helper end: what the script does
// next would rest on output cut short, so over should end it.
func HelperEnv(ctx context.Context, over func(error)) (env []string, stop func(), err error) {
	dir, err := os.MkdirTemp("", "safegit-helper-*")
	if err != nil {
		return nil, nil, err
	}
	sock := filepath.Join(dir, "sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		os.RemoveAll(dir)
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				serveOne(ctx, c, over)
			}()
		}
	}()
	return []string{helperSock + "=" + sock}, func() {
		l.Close()
		cancel() // a helper still asking gets no answer
		wg.Wait()
		os.RemoveAll(dir)
	}, nil
}

func serveOne(ctx context.Context, c net.Conn, over func(error)) {
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.Close() })()
	_ = c.SetDeadline(time.Now().Add(BoxTimeout))
	var q helperReq
	var p helperPlan
	if err := json.NewDecoder(io.LimitReader(c, 1<<20)).Decode(&q); err != nil || ctx.Err() != nil {
		return
	}
	if q.Stopped > 0 {
		over(&LimitError{What: gitIn(q.Dir, q.Args), Limit: q.Stopped})
		return
	}
	// The plan outlives this call: it has a limit of its own, not ctx's
	// deadline. ctx's end still ends the making of it.
	made, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	cmd, box, err := command(made, q.Dir, q.Extra, q.Args)
	if err != nil {
		p.Err = err.Error()
		if le := (*LimitError)(nil); errors.As(err, &le) {
			over(le)
		}
	} else {
		p.Argv, p.Env = cmd.Args, cmd.Env
		p.Argv[0] = cmd.Path
		p.Limit, p.Grace, p.Box = limitOf(q.Args), stopGrace, box
		if box {
			p.Limit, p.Grace = BoxTimeout+boxLate, boxGrace
		}
		p.Limit, p.Grace = cut(p.Limit), cut(p.Grace)
	}
	_ = json.NewEncoder(c).Encode(p)
}
