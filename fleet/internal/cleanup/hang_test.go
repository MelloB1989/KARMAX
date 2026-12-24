package cleanup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// hangingGit puts a git first on PATH that runs body for `git status`, and is
// git for the rest; it returns a repo and a dir body may write to ($T).
func hangingGit(t *testing.T, body string) (repo, dir string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	repo = filepath.Join(dir, "repo")
	if out, err := exec.Command(real, "init", "-q", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nT='" + dir + "'\nfor a; do if [ \"$a\" = status ]; then\n" + body + "\nfi; done\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return repo, dir
}

func limits(t *testing.T, o safegit.Options) {
	t.Helper()
	safegit.Configure(o)
	t.Cleanup(func() { safegit.Configure(safegit.Options{}) })
}

// runs says whether the process whose number the file holds still runs.
func runs(t *testing.T, file string) bool {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	pid := strings.TrimSpace(string(b))
	n, _ := strconv.Atoi(pid)
	for range 100 {
		st, err := os.ReadFile("/proc/" + pid + "/stat")
		if syscall.Kill(n, 0) != nil || err == nil && strings.Contains(string(st), ") Z ") {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

const stubborn = `trap '' TERM; echo $$ >"$T/git"; sh -c 'echo $$ >"$1/child"; exec sleep 60' sh "$T" & while :; do sleep 0.1; done`

// A git that ignores SIGTERM is killed with its children once its limit and
// its grace are over, and the script goes no further.
func TestAGitPastItsLimitEndsTheScript(t *testing.T) {
	// Not parallel: PATH and safegit's options are the process's.
	repo, dir := hangingGit(t, stubborn)
	limits(t, safegit.Options{MaxTime: 500 * time.Millisecond})
	at := time.Now()
	out, err := RunHost(context.Background(), HostGit+`echo first; sgit -C "$1" status | cat; sleep 0.3; echo later; touch "$2/later"`, repo, dir)
	if le := (*safegit.LimitError)(nil); !errors.As(err, &le) || !strings.Contains(err.Error(), "git status in "+repo) {
		t.Fatalf("error %v, want the limit's", err)
	}
	if string(out) != "first\n" || exists(dir+"/later") {
		t.Errorf("the script went on: %q", out)
	}
	if took := time.Since(at); took > 8*time.Second {
		t.Errorf("it took %v", took)
	}
	for _, f := range []string{"git", "child"} {
		if runs(t, filepath.Join(dir, f)) {
			t.Errorf("the %s still runs", f)
		}
	}
}

// The script's own end takes a git that is well within its limit along.
func TestTheScriptsEndEndsItsGit(t *testing.T) {
	repo, dir := hangingGit(t, `echo $$ >"$T/git"; exec sleep 60`)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	at := time.Now()
	_, err := RunHost(ctx, HostGit+`sgit -C "$1" status; touch "$2/later"`, repo, dir)
	if !errors.Is(err, context.DeadlineExceeded) || exists(dir+"/later") {
		t.Errorf("error %v, went on: %v", err, exists(dir+"/later"))
	}
	if took := time.Since(at); took > 8*time.Second {
		t.Errorf("it took %v", took)
	}
	if runs(t, filepath.Join(dir, "git")) {
		t.Error("its git still runs")
	}
}

// A stopped git removes the lock it made; one that was there stays.
func TestAStoppedGitTakesItsLockWithItAndNoOther(t *testing.T) {
	repo, _ := hangingGit(t, `touch "$T/repo/.git/index.lock"; trap 'rm "$T/repo/.git/index.lock"; exit 143' TERM; while :; do sleep 0.05; done`)
	theirs := filepath.Join(repo, ".git", "HEAD.lock")
	if err := os.WriteFile(theirs, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	limits(t, safegit.Options{MaxTime: time.Second})
	if _, err := RunHost(context.Background(), HostGit+`sgit -C "$1" status`, repo); !errors.As(err, new(*safegit.LimitError)) {
		t.Fatalf("error %v", err)
	}
	if exists(filepath.Join(repo, ".git", "index.lock")) {
		t.Error("git was killed before it removed its lock")
	}
	if !exists(theirs) {
		t.Error("a lock git did not make is gone")
	}
}

// A git that is done, but left a process holding its output, does not hold
// the script; what it wrote is all there, and its answer stands.
func TestAChildHoldingGitsPipeDoesNotHoldTheScript(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("no setsid")
	}
	repo, dir := hangingGit(t, `setsid sh -c 'echo $$ >"$1/child"; exec sleep 60' sh "$T" & while [ ! -s "$T/child" ]; do sleep 0.01; done; echo clean; exit 0`)
	defer func() {
		b, _ := os.ReadFile(filepath.Join(dir, "child"))
		if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}()
	at := time.Now()
	out, err := RunHost(context.Background(), HostGit+`s=$(sgit -C "$1" status) && echo "[$s]"`, repo)
	if err != nil || string(out) != "[clean]\n" {
		t.Errorf("%q, %v", out, err)
	}
	if took := time.Since(at); took > 20*time.Second {
		t.Errorf("it took %v", took)
	}
}

// A docker that hangs is given up on, for a repo git runs in the box for.
func TestAHungDockerEndsTheScript(t *testing.T) {
	repo, dir := hangingGit(t, "exit 0")
	docker := filepath.Join(dir, "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\ntrap '' TERM\necho \"$1\" >>'"+dir+"/calls'\necho $$ >'"+dir+"/pid'\nwhile :; do sleep 0.1; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	limits(t, safegit.Options{MaxTime: 500 * time.Millisecond, Untrusted: []string{dir},
		Box: safegit.Box{Docker: []string{docker}, Image: "img", User: "1000:1000"}})
	at := time.Now()
	_, err := RunHost(context.Background(), HostGit+`sgit -C "$1" status; sgit -C "$1" status; touch "$2/later"`, repo, dir)
	if !errors.As(err, new(*safegit.LimitError)) || !strings.Contains(err.Error(), "docker inspect") || exists(dir+"/later") {
		t.Errorf("error %v, went on: %v", err, exists(dir+"/later"))
	}
	if took := time.Since(at); took > 8*time.Second {
		t.Errorf("it took %v", took)
	}
	if b, _ := os.ReadFile(dir + "/calls"); string(b) != "inspect\n" {
		t.Errorf("docker was asked %q: a hung one is not asked to remove the box", b)
	}
	if runs(t, dir+"/pid") {
		t.Error("docker still runs")
	}
}

// The end of a script leaves its helper the time to kill a git that does not
// end as asked: a helper killed first leaves that git running, and nobody to stop it.
func TestTheScriptsEndEndsAGitThatIgnoresIt(t *testing.T) {
	repo, dir := hangingGit(t, stubborn)
	limits(t, safegit.Options{MaxTime: 2 * time.Second}) // git's grace too
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for !exists(filepath.Join(dir, "child")) {
			time.Sleep(20 * time.Millisecond)
		}
		cancel()
	}()
	if _, err := RunHost(ctx, HostGit+`sgit -C "$1" status`, repo); !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	for _, f := range []string{"git", "child"} {
		if runs(t, filepath.Join(dir, f)) {
			b, _ := os.ReadFile(filepath.Join(dir, f))
			if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 1 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			t.Errorf("the %s still runs", f)
		}
	}
}

// A git the box itself stopped at its limit ends the script as one stopped here does.
func TestAGitTheBoxStoppedEndsTheScript(t *testing.T) {
	repo, dir := hangingGit(t, "exit 0")
	docker := filepath.Join(dir, "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\ncase $1 in inspect) exit 1 ;; exec) echo half; exit 137 ;; esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	limits(t, safegit.Options{Untrusted: []string{dir}, Box: safegit.Box{Docker: []string{docker}, Image: "img-stopped", User: "1000:1000"}})
	_, err := RunHost(context.Background(), HostGit+`sgit -C "$1" status; sleep 0.3; touch "$2/later"`, repo, dir)
	if !errors.As(err, new(*safegit.LimitError)) || !strings.Contains(err.Error(), "git status in "+repo) || exists(dir+"/later") {
		t.Errorf("error %v, went on: %v", err, exists(dir+"/later"))
	}
}
