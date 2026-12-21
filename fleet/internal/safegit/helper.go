package safegit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
)

// HelperArg is the argument that makes a program that calls ServeHelper
// first run git through the gate for a shell script, and exit:
// <program> __safegit -C <dir> <git args>, or --git-dir=<dir> in place of
// -C <dir>.
const HelperArg = "__safegit"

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

func run(dir string, extra, args []string) int {
	cmd, err := Command(context.Background(), dir, extra, args...)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 128
	}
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
