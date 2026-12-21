package safegit

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testBox configures a box of its own for the test, over a fresh dir it
// returns: under FLEET_GITBOX_TEST_DIR, which docker's host must see at the
// same path (a remote engine does not see this machine's /tmp). It skips
// without docker or FLEET_GITBOX_TEST_IMAGE (an image with git).
func testBox(t *testing.T) string {
	t.Helper()
	image := os.Getenv("FLEET_GITBOX_TEST_IMAGE")
	if image == "" {
		t.Skip("FLEET_GITBOX_TEST_IMAGE is not set: no box tests")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker: no box tests")
	}
	dir := t.TempDir()
	if root := os.Getenv("FLEET_GITBOX_TEST_DIR"); root != "" {
		var err error
		if dir, err = os.MkdirTemp(root, "gitbox-test-*"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
	}
	name := fmt.Sprintf("fleet-gitbox-test-%d", os.Getpid())
	Configure(Options{Untrusted: []string{dir},
		Box: Box{Name: name, Image: image, User: fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())}})
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", name).Run()
		boxState.Lock()
		boxState.spec = ""
		boxState.Unlock()
		Configure(Options{})
	})
	return dir
}

// boxSees is how long a write here takes to reach the box, whose engine
// may see the dir over a network filesystem.
var boxSees = func() time.Duration {
	d, _ := time.ParseDuration(os.Getenv("FLEET_GITBOX_TEST_LAG"))
	return d
}()

// inBox is sh -c script's output in the box, and its error.
func inBox(t *testing.T, dir, script string) (string, error) {
	t.Helper()
	r, err := resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	argv, err := boxArgv(context.Background(), current(), r, dir, nil, []string{"sh", "-c", script})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	return strings.TrimSpace(out.String()), err
}

func TestTheBoxIsASandbox(t *testing.T) {
	root := testBox(t)
	dir := filepath.Join(root, "repo")
	git(t, root, "init", "-q", "-b", "main", dir)
	t.Setenv("FLEET_TEST_SECRET", "s3cret")
	if out, err := inBox(t, dir, "id -u"); err != nil || out == "0" || out == "" {
		t.Errorf("id -u in the box: %q, %v; want a uid that is not root", out, err)
	}
	if out, err := inBox(t, dir, "curl -sS -m 5 https://example.com"); err == nil {
		t.Errorf("curl in the box reached the network: %s", out)
	}
	if out, err := inBox(t, dir, "touch "+dir+"/x"); err == nil {
		t.Errorf("the box wrote the repo: %s", out)
	}
	if out, _ := inBox(t, dir, "env"); strings.Contains(out, "s3cret") {
		t.Error("fleetd's environment reached the box")
	}
	if out, err := inBox(t, dir, "head -c 100000000 /dev/zero | wc -c"); err != nil || out != "100000000" {
		t.Logf("wc in the box: %q %v", out, err)
	}
	if out, err := inBox(t, dir, "head -c 100000000 /dev/zero"); err == nil || len(out) > MaxOutput {
		t.Errorf("output past MaxOutput: %d bytes, %v", len(out), err)
	}
}

func TestGitInTheBoxReadsAndWritesNothingOfTheRepo(t *testing.T) {
	root := testBox(t)
	dir := filepath.Join(root, "repo")
	git(t, root, "init", "-q", "-b", "main", dir)
	write(t, filepath.Join(dir, "a.txt"), "hello\n")
	git(t, dir, "add", "a.txt")
	git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "one")
	head := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD"))
	write(t, filepath.Join(dir, "b.txt"), "new\n")

	ctx := context.Background()
	s, err := NewScratch(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	out := func(env []string, args ...string) string {
		cmd, err := Command(ctx, dir, env, args...)
		if err != nil {
			t.Fatal(err)
		}
		b, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return strings.TrimSpace(string(b))
	}
	out(s.Env(), "add", "-A")
	tree := out(s.Env(), "write-tree")
	if got := out(s.Env(), "diff", "--name-only", head, tree); got != "b.txt" {
		t.Fatalf("diff in the box: %q", got)
	}
	if cmd, _ := Command(ctx, dir, nil, "cat-file", "-e", tree); cmd.Run() == nil {
		t.Fatal("the box's tree is in the repo before Keep")
	}
	sha := out(append(s.Env(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.com"), "commit-tree", tree, "-p", head, "-m", "snap")
	if err := s.Keep(ctx); err != nil {
		t.Fatal(err)
	}
	out(nil, "update-ref", "refs/fleet/snap/t/1", sha, "") // on this host
	if got := git(t, dir, "rev-parse", "refs/fleet/snap/t/1^{tree}"); strings.TrimSpace(got) != tree {
		t.Fatalf("the snapshot's tree: %s, want %s", got, tree)
	}
}

// The verifier's swap loop: a clean config while the gate reads, a filter
// while git does. In the box the filter may run, but never on this host.
func TestTheSwapLoopNeverRunsOnTheHost(t *testing.T) {
	root := testBox(t)
	dir := filepath.Join(root, "repo")
	git(t, root, "init", "-q", "-b", "main", dir)
	write(t, filepath.Join(dir, ".gitattributes"), "* filter=x\n")
	write(t, filepath.Join(dir, "a.txt"), "hello\n")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "one")
	dirty(t, filepath.Join(dir, "a.txt"), "jello\n")
	marker := filepath.Join(t.TempDir(), "ran") // its dir exists here, not in the box
	config := filepath.Join(dir, ".git", "config")
	clean, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	evil := append(bytes.Clone(clean), []byte("[filter \"x\"]\n\tclean = \"sh -c 'echo >>/tmp/ran-in-box; touch "+marker+"; cat'\"\n")...)
	n := 1000
	if s := os.Getenv("FLEET_GITBOX_TEST_N"); s != "" {
		n, _ = strconv.Atoi(s)
	}

	stop := make(chan struct{})
	var swapped sync.WaitGroup
	swapped.Add(1)
	go func() {
		defer swapped.Done()
		tmp := config + ".swap"
		for i := 0; ; i++ {
			select {
			case <-stop:
				_ = os.WriteFile(config, clean, 0o644)
				return
			default:
			}
			data := clean
			if i%2 == 1 {
				data = evil
			}
			if os.WriteFile(tmp, data, 0o644) == nil {
				_ = os.Rename(tmp, config)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	var ran, refused atomic.Int64
	var wg sync.WaitGroup
	next := make(chan int)
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				args := []string{"status", "--porcelain"}
				var env []string
				var s *Scratch
				if i%2 == 0 {
					var err error
					if s, err = NewScratch(ctx, dir); err != nil {
						refused.Add(1)
						cancel()
						continue
					}
					args, env = []string{"add", "-A"}, s.Env()
				}
				if cmd, err := Command(ctx, dir, env, args...); err != nil {
					refused.Add(1)
				} else {
					_ = cmd.Run()
					ran.Add(1)
				}
				if s != nil {
					s.Close()
				}
				cancel()
			}
		}()
	}
	for i := 0; i < n; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
	close(stop)
	swapped.Wait()

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the filter ran on this host")
	}
	inbox, _ := inBox(t, dir, "cat /tmp/ran-in-box 2>/dev/null | wc -l")
	t.Logf("%d runs: git ran %d times in the box, the gate refused %d; the filter ran %s times, all in the box",
		n, ran.Load(), refused.Load(), inbox)
}

// dirty writes a file git must hash to know it changed: the same size,
// a later mtime.
func dirty(t *testing.T, path, data string) {
	t.Helper()
	write(t, path, data)
	later := time.Now().Add(10 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
}

// The race lost every time: the config turns evil after the gate has read
// it. The filter runs, in the box, and never on this host.
func TestALostRaceRunsTheFilterOnlyInTheBox(t *testing.T) {
	root := testBox(t)
	dir := filepath.Join(root, "repo")
	git(t, root, "init", "-q", "-b", "main", dir)
	write(t, filepath.Join(dir, ".gitattributes"), "* filter=x\n")
	write(t, filepath.Join(dir, "a.txt"), "hello\n")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "one")
	dirty(t, filepath.Join(dir, "a.txt"), "jello\n")
	marker := filepath.Join(t.TempDir(), "ran")
	config := filepath.Join(dir, ".git", "config")
	clean, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	evil := append(bytes.Clone(clean), []byte("[filter \"x\"]\n\tclean = \"sh -c 'echo >>/tmp/lost-race; touch "+marker+"; cat'\"\n")...)
	afterGate = func(string) { _ = os.WriteFile(config, evil, 0o644); time.Sleep(boxSees) }
	defer func() { afterGate = nil }()
	ctx := context.Background()
	n := 20
	for i := 0; i < n; i++ {
		write(t, config, string(clean))
		s, err := NewScratch(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		write(t, config, string(clean))
		cmd, err := Command(ctx, dir, s.Env(), "add", "-A")
		if err != nil {
			t.Fatal(err)
		}
		_ = cmd.Run()
		s.Close()
	}
	afterGate = nil
	write(t, config, string(clean))
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the filter ran on this host")
	}
	inbox, _ := inBox(t, dir, "cat /tmp/lost-race 2>/dev/null | wc -l")
	if inbox == "0" {
		t.Fatal("the filter never ran: the test shows nothing")
	}
	t.Logf("the filter ran %s times in %d adds, all in the box", inbox, n)
}

// A nested repo's filter, which plain git runs even with
// --ignore-submodules (add -A), runs at most in the box.
func TestANestedReposFilterNeverRunsOnTheHost(t *testing.T) {
	root := testBox(t)
	marker := filepath.Join(t.TempDir(), "ran")
	dir := plantNested(t, root, "echo >>/tmp/nested-ran-in-box; touch "+marker)
	ctx := context.Background()
	s, err := NewScratch(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, c := range []struct {
		env  []string
		args []string
	}{{nil, []string{"status", "--porcelain"}}, {nil, []string{"diff", "--stat"}}, {s.Env(), []string{"add", "-A"}}} {
		cmd, err := Command(ctx, dir, c.env, c.args...)
		if err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		_ = cmd.Run()
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the nested repo's filter ran on this host")
	}
	inbox, _ := inBox(t, dir, "cat /tmp/nested-ran-in-box 2>/dev/null | wc -l")
	t.Logf("the nested filter ran %s times, in the box", inbox)
}
