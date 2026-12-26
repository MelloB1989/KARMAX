//go:build unix

package target

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// dockerLike runs a container's command here, as docker's client does: cut
// off by its context, it leaves the command running.
type dockerLike struct{}

func (dockerLike) Run(ctx context.Context, argv []string, _ io.Reader) ([]byte, error) {
	cmd := exec.Command(argv[3], argv[4:]...) // after: docker exec <name>
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case err := <-done:
		return out.Bytes(), err
	}
}

func needs(t *testing.T, cmds ...string) {
	t.Helper()
	for _, c := range cmds {
		if _, err := exec.LookPath(c); err != nil {
			t.Skip(c + " not installed (it is in the image)")
		}
	}
}

func eventually(t *testing.T, within time.Duration, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(within); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not within %v: %s", within, what)
		}
	}
}

// pids are the processes that wrote themselves down in dir; alive, those left.
func pids(dir string) (all, alive []int) {
	fs, _ := filepath.Glob(filepath.Join(dir, "pid.*"))
	for _, f := range fs {
		p, _ := strconv.Atoi(strings.TrimPrefix(filepath.Base(f), "pid."))
		all = append(all, p)
		if syscall.Kill(p, 0) == nil {
			alive = append(alive, p)
		}
	}
	return all, alive
}

// foreverScript never ends, nor do its children, one of which ignores TERM.
const foreverScript = `cd "$1"; : > "pid.$$"
sh -c ': > "pid.$$"; while :; do sleep 0.1; done' &
sh -c 'trap "" TERM; : > "pid.$$"; while :; do sleep 0.1; done' &
wait`

// Its client is cut off, yet the script and its children are gone from the
// container shortly after the deadline, the one that ignores TERM too.
func TestAReadIsGoneFromTheContainerAfterItsDeadline(t *testing.T) {
	t.Parallel()
	needs(t, "timeout", "flock")
	dir := t.TempDir()
	c := Container{Exec: []string{"docker"}, Name: "agent-01", Runner: dockerLike{}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := c.Read(ctx, filepath.Join(dir, "lock"), foreverScript, dir); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if all, alive := pids(dir); len(all) != 3 || len(alive) != 3 {
		t.Fatalf("before its limit: started %v, alive %v", all, alive)
	}
	eventually(t, readMin+8*time.Second, "the script and its children end", func() bool {
		_, alive := pids(dir)
		return len(alive) == 0
	})
}

// While one runs, its client gone or not, the next fails at once; once it is
// over the kernel has released the lock.
func TestNoTwoOfOneReadRunBesideEachOther(t *testing.T) {
	t.Parallel()
	needs(t, "timeout", "flock")
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	c := Container{Exec: []string{"docker"}, Name: "agent-01", Runner: dockerLike{}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, _ = c.Read(ctx, lock, foreverScript, dir)

	at := time.Now()
	if _, err := c.Read(context.Background(), lock, "echo hi"); !errors.Is(err, ErrReadRunning) {
		t.Fatalf("beside it: %v", err)
	}
	if d := time.Since(at); d > 3*time.Second {
		t.Errorf("it waited %v", d)
	}
	if out, err := c.Read(context.Background(), filepath.Join(dir, "other"), "echo hi"); err != nil || string(out) != "hi\n" {
		t.Errorf("another kind of read: %q %v", out, err)
	}
	eventually(t, readMin+8*time.Second, "the lock is free", func() bool {
		out, err := c.Read(context.Background(), lock, `echo "$1"`, "a b")
		return err == nil && string(out) == "a b\n"
	})
}

func TestAReadStoppedAtItsLimitSaysSo(t *testing.T) {
	t.Parallel()
	needs(t, "timeout", "flock")
	argv := ReadArgv(time.Second, filepath.Join(t.TempDir(), "lock"), "sleep 60")
	at := time.Now()
	err := exec.Command(argv[0], argv[1:]...).Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("err = %v", err)
	}
	if err = ReadErr(ee.ExitCode(), time.Since(at), time.Second, err); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "did not end in 1s") {
		t.Fatalf("err = %v", err)
	}
}

// The script's own exit status and output come through.
func TestAReadThatFailsKeepsItsStatus(t *testing.T) {
	t.Parallel()
	c := Container{Exec: []string{"docker"}, Name: "agent-01", Runner: dockerLike{}}
	out, err := c.Read(context.Background(), "", "echo some; exit 3")
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 || string(out) != "some\n" {
		t.Fatalf("%q %v", out, err)
	}
}

// macOS has no timeout command: the script runs as it is.
func TestAReadWithoutATimeoutCommand(t *testing.T) {
	t.Parallel()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	bin := t.TempDir()
	if err := os.Symlink(sh, filepath.Join(bin, "sh")); err != nil {
		t.Fatal(err)
	}
	argv := ReadArgv(time.Second, filepath.Join(bin, "lock"), `echo "$1"`, "a b")
	cmd := exec.Command(sh, argv[1:]...)
	cmd.Env = []string{"PATH=" + bin}
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "a b\n" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestReadLimit(t *testing.T) {
	t.Parallel()
	if got := ReadLimit(context.Background()); got != readMax {
		t.Errorf("no deadline: %v", got)
	}
	for left, want := range map[time.Duration]time.Duration{time.Second: readMin, 90*time.Second + 500*time.Millisecond: 90 * time.Second} {
		ctx, cancel := context.WithTimeout(context.Background(), left)
		if got := ReadLimit(ctx); got != want {
			t.Errorf("%v left: %v, want %v", left, got, want)
		}
		cancel()
	}
}
