//go:build !linux && !darwin

package desk

import "errors"

const slowOpen = false

// Elsewhere the desk cannot look into processes: nothing is followed, and
// every start is taken for a new boot's.

func bootID() string                            { return "" }
func children(int) []int                        { return nil }
func procStart(int) (string, bool)              { return "", false }
func fgGroup(int) (int, bool)                   { return 0, false }
func cmdline(int) []string                      { return nil }
func openUnder(int, func(string) string) string { return "" }
func scanProcs()                                {}
func procCwd(int) (string, error)               { return "", errors.ErrUnsupported }
