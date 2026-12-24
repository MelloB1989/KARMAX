//go:build unix

package target

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// gentle runs script until it has written its marker "up", ends its context,
// and returns how long Wait then took.
func gentle(t *testing.T, script string, grace time.Duration) (dir string, took time.Duration) {
	t.Helper()
	dir = t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := Gentle(exec.CommandContext(ctx, "sh", "-c", script), grace)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "up")); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the script did not start")
		}
	}
	at := time.Now()
	cancel()
	if err := cmd.Wait(); err == nil {
		t.Error("a stopped command returned no error")
	}
	return dir, time.Since(at)
}

// alive says whether the process whose number is in file still runs.
func alive(t *testing.T, file string) bool {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	for range 100 { // an orphan is a zombie until init reaps it
		st, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if syscall.Kill(pid, 0) != nil || err == nil && strings.Contains(string(st), ") Z ") {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

func TestGentleLetsACommandTidyUp(t *testing.T) {
	t.Parallel()
	dir, took := gentle(t, `touch lock; trap 'rm -f lock; exit 1' TERM; touch up; while :; do sleep 0.05; done`, 10*time.Second)
	if _, err := os.Stat(filepath.Join(dir, "lock")); err == nil {
		t.Error("the command was killed before it removed its lock")
	}
	if took > 5*time.Second {
		t.Errorf("Wait took %v for a command that stops when asked", took)
	}
}

func TestGentleKillsWhatIgnoresTheRequest(t *testing.T) {
	t.Parallel()
	dir, took := gentle(t, `trap '' TERM; sh -c 'echo $$ >child; exec sleep 60' & while [ ! -s child ]; do sleep 0.01; done; touch up; wait`, 300*time.Millisecond)
	if took < 300*time.Millisecond || took > 4*time.Second {
		t.Errorf("Wait took %v, want the grace and little more", took)
	}
	if alive(t, filepath.Join(dir, "child")) {
		t.Error("the command's child outlived it")
	}
}

func TestGentleReturnsThoughAGrandchildHoldsThePipe(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("no setsid")
	}
	dir, took := gentle(t, `setsid sh -c 'echo $$ >child; exec sleep 60' & while [ ! -s child ]; do sleep 0.01; done; touch up; wait`, 300*time.Millisecond)
	defer func() {
		b, _ := os.ReadFile(filepath.Join(dir, "child"))
		if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}()
	if took > WaitDelay+3*time.Second {
		t.Errorf("Wait took %v", took)
	}
}
