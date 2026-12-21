//go:build darwin

package desk

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// getTermios is the ioctl that reads a terminal's settings.
const getTermios = unix.TIOCGETA

// bootID is this boot's id: the kernel's boot session uuid, else its boot time.
func bootID() string {
	if s, err := unix.Sysctl("kern.bootsessionuuid"); err == nil && s != "" {
		return strings.TrimSpace(s)
	}
	if tv, err := unix.SysctlTimeval("kern.boottime"); err == nil {
		return strconv.FormatInt(int64(tv.Sec), 10) + "." + strconv.FormatInt(int64(tv.Usec), 10)
	}
	return ""
}

func kinfo(pid int) (*unix.KinfoProc, bool) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(k.Proc.P_pid) != pid {
		return nil, false
	}
	return k, true
}

// children is pid's child processes.
func children(pid int) []int {
	all, _ := unix.SysctlKinfoProcSlice("kern.proc.all")
	var out []int
	for _, k := range all {
		if int(k.Eproc.Ppid) == pid && k.Proc.P_pid > 0 {
			out = append(out, int(k.Proc.P_pid))
		}
	}
	return out
}

// procStart is a process's start time as Claude Code writes it on macOS:
// LC_ALL=C TZ=UTC ps -o lstart=.
func procStart(pid int) (string, bool) {
	k, ok := kinfo(pid)
	if !ok {
		return "", false
	}
	return lstart(int64(k.Proc.P_starttime.Sec)), true
}

// fgGroup is the foreground process group of pid's terminal.
func fgGroup(pid int) (int, bool) {
	k, ok := kinfo(pid)
	if !ok {
		return 0, false
	}
	return int(k.Eproc.Tpgid), true
}

// cmdline is a process's argv.
func cmdline(pid int) []string {
	b, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil
	}
	return parseProcArgs2(b)
}

// openFiles is the paths of the files each of pids has open, in their
// order, as lsof sees them; none when it cannot.
func openFiles(pids []int) []string {
	if len(pids) == 0 {
		return nil
	}
	list := make([]string, len(pids))
	for i, p := range pids {
		list[i] = strconv.Itoa(p)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "/usr/sbin/lsof", "-n", "-P", "-w", "-Fn", "-p", strings.Join(list, ",")).Output()
	return parseLsof(out, pids)
}

// procCwd is unknown here without libproc: the pane's own path stands in.
func procCwd(int) (string, error) { return "", errors.ErrUnsupported }
