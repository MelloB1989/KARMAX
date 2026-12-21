package safegit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
)

// HelperArg is the argument that makes a program that calls ServeHelper
// first run git through the gate for a shell script, and exit:
// <program> __safegit -C <dir> <git args>, or --git-dir=<dir> in place of
// -C <dir>.
const HelperArg = "__safegit"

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
