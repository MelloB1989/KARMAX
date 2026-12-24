//go:build linux

package ship

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// These tests start and kill many processes, some of which are made to outlive
// what started them. So the whole of it runs in a systemd scope with a limit on
// processes, memory and time, which ends all of it even when this process, or
// the connection it was started from, is gone. Where there is no systemd, the
// number of processes of this user is limited instead.
func TestMain(m *testing.M) {
	const inside = "SHIP_TEST_INSIDE"
	if os.Getenv(inside) != "" || os.Getenv("SHIP_TEST_DISK") != "" {
		os.Exit(m.Run())
	}
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		os.Setenv("XDG_RUNTIME_DIR", fmt.Sprintf("/run/user/%d", os.Getuid()))
	}
	scope := func(unit string, args ...string) *exec.Cmd {
		return exec.Command("systemd-run", append([]string{"--user", "--scope", "--quiet", "--collect", "--unit=" + unit,
			"-p", "TasksMax=500", "-p", "MemoryMax=4G", "-p", "RuntimeMaxSec=660", "--"}, args...)...)
	}
	unit := fmt.Sprintf("ship-test-%d", os.Getpid())
	out, err := scope(unit+"-try", "/bin/true").CombinedOutput()
	if err == nil {
		fmt.Fprintln(os.Stderr, "limit in force: a systemd scope of its own, 500 processes, 4G, 660 s")
		runtime.LockOSThread() // Pdeathsig is for the thread
		cmd := scope(unit, os.Args...)
		cmd.Env = append(os.Environ(), inside+"=1")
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
	const nproc = 6 // RLIMIT_NPROC: of the whole user, so those there are count
	limit := uint64(mine() + 500)
	if err := syscall.Setrlimit(nproc, &syscall.Rlimit{Cur: limit, Max: limit}); err != nil {
		fmt.Fprintln(os.Stderr, "the number of processes cannot be limited, so these tests do not run:", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "limit in force: RLIMIT_NPROC %d, which other packages' tests count towards too; no systemd scope: %v %s\n", limit, err, out)
	os.Exit(m.Run())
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
	group, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("in %s", strings.TrimSpace(string(group)))
	_, path, _ := strings.Cut(strings.TrimSpace(string(group)), "::")
	if tasks, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", path, "pids.max")); strings.Contains(path, "/ship-test-") && err == nil {
		if strings.TrimSpace(string(tasks)) != "500" {
			t.Errorf("%s tasks", tasks)
		}
		return
	}
	var l syscall.Rlimit
	if err := syscall.Getrlimit(6, &l); err != nil || l.Cur > 1<<20 {
		t.Errorf("no limit: %+v, %v", l, err)
	}
}
