//go:build !linux && !darwin

package desk

// rawTTY is linux's and darwin's alone: elsewhere no program is kept, only the shell.
func rawTTY(tty string) bool { return false }
