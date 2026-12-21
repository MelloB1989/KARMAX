//go:build !linux && !darwin

package desk

import "errors"

// Elsewhere the desk cannot look into processes: nothing is followed, and
// every start is taken for a new boot's.

func bootID() string               { return "" }
func children(int) []int           { return nil }
func procStart(int) (string, bool) { return "", false }
func fgGroup(int) (int, bool)      { return 0, false }
func cmdline(int) []string         { return nil }
func openFiles([]int) []string     { return nil }
func procCwd(int) (string, error)  { return "", errors.ErrUnsupported }
