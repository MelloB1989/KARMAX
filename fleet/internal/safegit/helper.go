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
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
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
	return run(dir, extra, args)
}

// helperReq is what the helper asks its parent; helperPlan is the answer.
type helperReq struct {
	Dir   string   `json:"dir"`
	Extra []string `json:"extra"`
	Args  []string `json:"args"`
}

type helperPlan struct {
	Argv []string `json:"argv"`
	Env  []string `json:"env"`
	Err  string   `json:"err"`
}

func run(dir string, extra, args []string) int {
	sock := os.Getenv(helperSock)
	if sock == "" {
		fmt.Fprintln(os.Stderr, "safegit: the helper runs only under a program that serves its gate (HelperEnv)")
		return 128
	}
	c, err := net.DialTimeout("unix", sock, 10*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "safegit:", err)
		return 128
	}
	var p helperPlan
	err = json.NewEncoder(c).Encode(helperReq{Dir: dir, Extra: extra, Args: args})
	if err == nil {
		err = json.NewDecoder(io.LimitReader(c, 1<<20)).Decode(&p)
	}
	c.Close()
	switch {
	case err != nil:
		fmt.Fprintln(os.Stderr, "safegit:", err)
		return 128
	case p.Err != "" || len(p.Argv) == 0:
		fmt.Fprintln(os.Stderr, p.Err)
		return 128
	}
	cmd := exec.Command(p.Argv[0], p.Argv[1:]...)
	cmd.Env = p.Env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
			return ee.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 128
	}
	return 0
}

// HelperEnv serves the gate to the helpers a script starts: the variables
// to give the script, and stop, to call once it is done. Each helper's
// command is made here, by Command, with this process's Options.
func HelperEnv(ctx context.Context) (env []string, stop func(), err error) {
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
				serveOne(ctx, c)
			}()
		}
	}()
	return []string{helperSock + "=" + sock}, func() {
		l.Close()
		wg.Wait()
		os.RemoveAll(dir)
	}, nil
}

func serveOne(ctx context.Context, c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(BoxTimeout))
	var q helperReq
	var p helperPlan
	if err := json.NewDecoder(io.LimitReader(c, 1<<20)).Decode(&q); err != nil {
		return
	}
	// the plan outlives this call, so the box's own time limit holds, not ctx's
	cmd, err := Command(context.WithoutCancel(ctx), q.Dir, q.Extra, q.Args...)
	if err != nil {
		p.Err = err.Error()
	} else {
		p.Argv, p.Env = cmd.Args, cmd.Env
		p.Argv[0] = cmd.Path
	}
	_ = json.NewEncoder(c).Encode(p)
}
