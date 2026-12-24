//go:build linux

package ship

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// These tests start and kill many processes, some of which are made to outlive
// what started them. So the whole of it runs in a systemd scope with a limit on
// processes, memory and time, which ends all of it even when this process, or
// the connection it was started from, is gone. Where there is no systemd, the
// number of processes of this user is limited instead. Without a limit that is
// seen to be there, nothing runs.
const (
	limitName  = "SHIP_TEST_LIMIT" // what was set: "scope", or a number for RLIMIT_NPROC
	limitTasks = 500
	nproc      = 6 // RLIMIT_NPROC
)

func TestMain(m *testing.M) {
	if set := os.Getenv(limitName); set != "" { // by the process that started this one, or so it says
		if err := limited(set); err != nil {
			fmt.Fprintln(os.Stderr, "these tests do not run without a limit:", err)
			os.Exit(1)
		}
		os.Exit(m.Run())
	}
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		os.Setenv("XDG_RUNTIME_DIR", fmt.Sprintf("/run/user/%d", os.Getuid()))
	}
	scope := func(unit string, args ...string) *exec.Cmd {
		return exec.Command("systemd-run", append([]string{"--user", "--scope", "--quiet", "--collect", "--unit=" + unit,
			"-p", fmt.Sprintf("TasksMax=%d", limitTasks), "-p", "MemoryMax=4G", "-p", "RuntimeMaxSec=660", "--"}, args...)...)
	}
	unit := fmt.Sprintf("ship-test-%d", os.Getpid())
	out, err := scope(unit+"-try", "/bin/true").CombinedOutput()
	if err == nil {
		fmt.Fprintf(os.Stderr, "limit in force: a systemd scope of its own, %d processes, 4G, 660 s\n", limitTasks)
		runtime.LockOSThread() // Pdeathsig is for the thread
		cmd := scope(unit, os.Args...)
		cmd.Env = append(os.Environ(), limitName+"=scope")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		err := cmd.Run()
		_ = exec.Command("systemctl", "--user", "kill", "--signal=KILL", unit+".scope").Run() // whatever a test left
		if cmd.ProcessState == nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if code := cmd.ProcessState.ExitCode(); code >= 0 {
			os.Exit(code)
		}
		os.Exit(1)
	}
	limit := uint64(mine() + limitTasks) // of the whole user, so those there are count
	set := strconv.FormatUint(limit, 10)
	if err := syscall.Setrlimit(nproc, &syscall.Rlimit{Cur: limit, Max: limit}); err != nil || limited(set) != nil {
		fmt.Fprintln(os.Stderr, "these tests do not run without a limit:", err, limited(set))
		os.Exit(1)
	}
	os.Setenv(limitName, set)
	fmt.Fprintf(os.Stderr, "limit in force: RLIMIT_NPROC %s, which other packages' tests count towards too; no systemd scope: %v %s\n", set, err, out)
	os.Exit(m.Run())
}

// limited looks whether the limit that was set is there.
func limited(set string) error {
	if set != "scope" {
		var l syscall.Rlimit
		if err := syscall.Getrlimit(nproc, &l); err != nil || strconv.FormatUint(l.Cur, 10) != set {
			return fmt.Errorf("RLIMIT_NPROC is %d, not %q: %v", l.Cur, set, err)
		}
		return nil
	}
	group, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return err
	}
	_, path, _ := strings.Cut(strings.TrimSpace(string(group)), "::")
	tasks, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", path, "pids.max"))
	if err != nil {
		return err
	}
	if n, err := strconv.Atoi(strings.TrimSpace(string(tasks))); err != nil || n > limitTasks {
		return fmt.Errorf("%s may have %s processes", path, strings.TrimSpace(string(tasks)))
	}
	return nil
}

// mine counts the threads of this user.
func mine() (n int) {
	tasks, _ := filepath.Glob("/proc/[0-9]*/task/[0-9]*")
	for _, dir := range tasks {
		if info, err := os.Stat(dir); err == nil && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Getuid()) {
			n++
		}
	}
	return n
}

func TestTheseTestsAreLimited(t *testing.T) {
	set := os.Getenv(limitName)
	t.Logf("%s=%s", limitName, set)
	if err := limited(set); set == "" || err != nil {
		t.Errorf("no limit: %v", err)
	}
	if limited("1") == nil || limited("") == nil {
		t.Error("a limit that is not there is believed")
	}
}
