//go:build linux

package desk

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// getTermios is the ioctl that reads a terminal's settings.
const getTermios = unix.TCGETS

// bootID is this boot's id.
func bootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}

// children is pid's child processes, from each of its threads.
func children(pid int) []int {
	tasks, _ := filepath.Glob("/proc/" + strconv.Itoa(pid) + "/task/*/children")
	var out []int
	for _, t := range tasks {
		b, _ := os.ReadFile(t)
		for _, f := range strings.Fields(string(b)) {
			if n, err := strconv.Atoi(f); err == nil {
				out = append(out, n)
			}
		}
	}
	return out
}

// procStart is a process's start time, in clock ticks since boot (stat's
// 22nd field), as Claude Code writes it.
func procStart(pid int) (string, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')') // the name may hold spaces and parens
	if i < 0 {
		return "", false
	}
	f := strings.Fields(s[i+1:]) // state is the 3rd field: f[0]
	if len(f) < 20 {
		return "", false
	}
	return f[19], true
}

// fgGroup is the foreground process group of pid's terminal (stat's 8th field).
func fgGroup(pid int) (int, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 6 {
		return 0, false
	}
	n, err := strconv.Atoi(f[5])
	return n, err == nil
}

// cmdline is a process's argv.
func cmdline(pid int) []string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
}

// slowOpen: reading a tree's open files is cheap here, and done under m.mu.
const slowOpen = false

// scanProcs is linux's no-op: /proc is read per process.
func scanProcs() {}

// openUnder is the first answer match gives for a file open in root's tree.
func openUnder(root int, match func(path string) string) string {
	queue, seen := []int{root}, 0
	for len(queue) > 0 && seen < 64 {
		p := queue[0]
		queue = queue[1:]
		seen++
		fds, _ := os.ReadDir("/proc/" + strconv.Itoa(p) + "/fd")
		for _, fd := range fds {
			if target, err := os.Readlink("/proc/" + strconv.Itoa(p) + "/fd/" + fd.Name()); err == nil {
				if v := match(target); v != "" {
					return v
				}
			}
		}
		queue = append(queue, children(p)...)
	}
	return ""
}

// procCwd is pid's working directory.
func procCwd(pid int) (string, error) {
	return os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
}
