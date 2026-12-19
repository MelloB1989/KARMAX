//go:build !linux

package desk

// rawTTY is linux's alone: elsewhere no program is kept, only the shell.
func rawTTY(tty string) bool { return false }
