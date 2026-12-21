//go:build darwin

package desk

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// getTermios is the ioctl that reads a terminal's settings.
const getTermios = unix.TIOCGETA

// slowOpen: lsof is slow, so a tree's open files are looked at off m.mu (heldCache).
const slowOpen = true

// bootID is this boot's id and this console login's: a logout ends the desk's
// server as a restart does. The boot is the kernel's boot session uuid, else
// its boot time; the login, its loginwindow's start.
func bootID() string {
	var id string
	if s, err := unix.Sysctl("kern.bootsessionuuid"); err == nil && s != "" {
		id = strings.TrimSpace(s)
	} else if tv, err := unix.SysctlTimeval("kern.boottime"); err == nil {
		id = strconv.FormatInt(int64(tv.Sec), 10) + "." + strconv.FormatInt(int64(tv.Usec), 10)
	}
	if at, ok := loginStart(procTable().list, os.Getuid()); ok {
		id += "/login-" + strconv.FormatInt(at, 10)
	}
	return id
}

func kinfo(pid int) (*unix.KinfoProc, bool) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(k.Proc.P_pid) != pid {
		return nil, false
	}
	return k, true
}

// tableTTL is how old a process table may be when no look at the desk read it.
const tableTTL = time.Second

// table is the process table, read once per look at the desk (scanProcs).
type table struct {
	list []proc
	kids map[int][]int
	at   time.Time
}

var procs struct {
	sync.Mutex
	t table
}

// scanProcs reads the process table again.
func scanProcs() {
	procs.Lock()
	defer procs.Unlock()
	procs.t = readTable()
}

// procTable is the table scanProcs read last, or a new one when that is stale.
func procTable() table {
	procs.Lock()
	defer procs.Unlock()
	if time.Since(procs.t.at) >= tableTTL {
		procs.t = readTable()
	}
	return procs.t
}

func readTable() table {
	all, _ := unix.SysctlKinfoProcSlice("kern.proc.all")
	list := make([]proc, 0, len(all))
	for _, k := range all {
		comm := k.Proc.P_comm[:]
		if i := bytes.IndexByte(comm, 0); i >= 0 {
			comm = comm[:i]
		}
		list = append(list, proc{pid: int(k.Proc.P_pid), ppid: int(k.Eproc.Ppid), uid: int(k.Eproc.Pcred.P_ruid),
			start: int64(k.Proc.P_starttime.Sec), comm: string(comm)})
	}
	return table{list: list, kids: childrenOf(list), at: time.Now()}
}

// children is pid's child processes.
func children(pid int) []int {
	return procTable().kids[pid]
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

// openUnder is the first answer match gives for a file open in root's
// tree: the whole tree's, from one lsof.
func openUnder(root int, match func(path string) string) string {
	queue, tree := []int{root}, []int(nil)
	for len(queue) > 0 && len(tree) < 64 {
		p := queue[0]
		queue = queue[1:]
		tree = append(tree, p)
		queue = append(queue, children(p)...)
	}
	for _, target := range openFiles(tree) {
		if v := match(target); v != "" {
			return v
		}
	}
	return ""
}

// openFiles is the paths of the files each of pids has open, in their
// order, as lsof sees them; none when it cannot, or takes over 3s.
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
