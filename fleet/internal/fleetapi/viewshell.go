package fleetapi

import (
	"path"
	"slices"
	"strings"
)

// Shells are the programs whose -c argument is a script.
var Shells = []string{"sh", "bash", "dash", "zsh", "ksh", "mksh", "ash", "fish"}

// ShellScriptArgs is the range [lo, hi) of argv a shell may read as shell syntax: from the first shell in argv
// (after env, nice, timeout and the like) through the script of its last -c (or -ec, -xc, …). What comes later is
// the script's positional parameters ($0, $1, …), never parsed. lo == hi when no shell runs an inline script.
func ShellScriptArgs(argv []string) (lo, hi int) {
	k := slices.IndexFunc(argv, func(a string) bool { return slices.Contains(Shells, path.Base(a)) })
	if k < 0 {
		return 0, 0
	}
	hi = k + 1
	for j := k + 1; j < len(argv); j++ {
		if a := argv[j]; strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") {
			hi = min(j+2, len(argv))
		}
	}
	return k + 1, hi
}

// ShellTemplated is the index of the first element of a shell's options or -c script that holds "{{", -1 for
// none: a view's template is never substituted into shell syntax.
func ShellTemplated(argv []string) int {
	lo, hi := ShellScriptArgs(argv)
	for i := lo; i < hi; i++ {
		if strings.Contains(argv[i], "{{") {
			return i
		}
	}
	return -1
}
