package mirror

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// counting is a Remote that counts its runs.
type counting struct {
	Remote
	mu   *sync.Mutex
	runs *[]string
}

func (c counting) Run(ctx context.Context, script string) ([]byte, error) {
	c.mu.Lock()
	*c.runs = append(*c.runs, script)
	c.mu.Unlock()
	return c.Remote.Run(ctx, script)
}

func boxesIn(runs []string) (n int) {
	for _, r := range runs {
		if strings.Contains(r, "--entrypoint") {
			n++
		}
	}
	return n
}

// addRepos makes n more canonical repos beside proj.
func addRepos(t *testing.T, s *Syncer, names ...string) {
	t.Helper()
	for _, n := range names {
		d := filepath.Join(s.Code, n)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		gitIn(t, d, "init", "-q", "-b", "main")
		commit(t, d, n)
	}
}

// A round lists every repo in one sandbox; one repo that fails fails alone.
func TestRoundIsOneSession(t *testing.T) {
	// Not parallel: fixture sets env with t.Setenv.
	s, canon, hostCode := fixture(t)
	repos := []string{"proj", "r1", "r2", "r3"}
	addRepos(t, s, repos[1:]...)
	var runs []string
	s.Remote = counting{s.Remote, &sync.Mutex{}, &runs}
	ctx := context.Background()
	check := func(outs map[string]Outcome, err error, bad string) {
		t.Helper()
		if err != nil || len(outs) != len(repos) {
			t.Fatal(outs, err)
		}
		for r, o := range outs {
			if (o.Err != nil) != (r == bad) {
				t.Errorf("%s: %v", r, o.Err)
			}
		}
	}
	outs, err := s.SyncOut(ctx, time.Minute, repos)
	check(outs, err, "")
	if n := boxesIn(runs); n != 1 {
		t.Errorf("round out: %d sandboxes, want 1", n)
	}
	runs = nil
	outs, err = s.SyncOut(ctx, time.Minute, repos)
	check(outs, err, "")
	if len(runs) != 3 { // the mirrors, the image, the sandbox
		t.Errorf("round out with nothing new: %d ssh runs, want 3", len(runs))
	}

	work := filepath.Join(hostCode, "proj")
	gitIn(t, work, "switch", "-q", "-c", "fleet/agent-01/x")
	x := commit(t, work, "x")
	if err := os.Rename(filepath.Join(hostCode, "r2"), filepath.Join(hostCode, "gone")); err != nil {
		t.Fatal(err)
	}
	runs = nil
	outs, err = s.SyncBack(ctx, time.Minute, repos)
	check(outs, err, "r2")
	if n := boxesIn(runs); n != 1 || len(runs) != 2 {
		t.Errorf("round back: %d sandboxes in %d ssh runs, want 1 in 2", n, len(runs))
	}
	if got := gitIn(t, canon, "rev-parse", "fleet/agent-01/x"); got != x {
		t.Errorf("canonical = %s, want %s", got, x)
	}
}

// Callers that ask while the host is taken share the one round that comes
// next, and their wait for it is not the sync's time.
func TestRoundCoalescesAndWaitIsFree(t *testing.T) {
	// Not parallel: fixture sets env with t.Setenv.
	s, _, _ := fixture(t)
	addRepos(t, s, "r1")
	ctx := context.Background()
	if _, err := s.SyncOut(ctx, time.Minute, []string{"proj", "r1"}); err != nil {
		t.Fatal(err)
	}
	var runs []string
	s.Remote = counting{s.Remote, &sync.Mutex{}, &runs}
	if err := s.lock(ctx); err != nil {
		t.Fatal(err)
	}
	const limit = 15 * time.Second
	var wg sync.WaitGroup
	res := make([]map[string]Outcome, 6)
	for i := range res {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[i], _ = s.SyncBack(ctx, limit, []string{[]string{"proj", "r1"}[i%2]})
		}()
	}
	asked := func() (n int) {
		s.nextM.Lock()
		defer s.nextM.Unlock()
		if r := s.next[wayBack]; r != nil {
			for _, k := range r.asked {
				n += k
			}
		}
		return n
	}
	for end := time.Now().Add(10 * time.Second); asked() < len(res); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d asked", asked())
		}
	}
	// A caller that gives up leaves the round to the others.
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := s.SyncBack(short, limit, []string{"proj"}); err == nil || !strings.Contains(err.Error(), "runner-1 was busy with another sync") {
		t.Errorf("a wait cut short: %v", err)
	}
	s.unlock()
	wg.Wait()
	for i, r := range res {
		for repo, o := range r {
			if o.Err != nil || !o.Shared {
				t.Errorf("%d %s: %+v", i, repo, o)
			}
		}
		if len(r) != 1 {
			t.Errorf("%d: %v", i, r)
		}
	}
	if n := boxesIn(runs); n != 1 {
		t.Errorf("%d sandboxes for %d callers, want 1", n, len(res))
	}
}

// The limit starts once the round has the host: a wait longer than it fails nothing.
func TestLockWaitIsNotSyncTime(t *testing.T) {
	// Not parallel: fixture sets env with t.Setenv.
	s, _, _ := fixture(t)
	ctx := context.Background()
	if _, err := s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	if err := s.lock(ctx); err != nil {
		t.Fatal(err)
	}
	const limit = 5 * time.Second
	time.AfterFunc(limit+time.Second, s.unlock)
	if outs, err := s.SyncBack(ctx, limit, []string{"proj"}); err != nil || outs["proj"].Err != nil {
		t.Fatalf("the wait ended the sync: %v %+v", err, outs)
	}

	// A step out of time says who was silent, for how long; after two the rest fail at once.
	st := &steps{s: s, ctx: ctx, limit: 50 * time.Millisecond}
	n := 0
	for range 5 {
		err := st.do(func(ctx context.Context) error { n++; <-ctx.Done(); return ctx.Err() })
		if err == nil || err.Error() != "no output from runner-1 in 1s" {
			t.Errorf("err = %v", err)
		}
	}
	if n != maxSlow {
		t.Errorf("%d steps ran, want %d", n, maxSlow)
	}
}

func TestSplitParts(t *testing.T) {
	t.Parallel()
	ps, err := splitParts([]byte("0 a\n0 \n0 fleet-rc 0\n1 fatal: x\n1 fleet-rc 128\n2 half\n"), 3)
	if err != nil || string(ps[0].out) != "a\n" || ps[1].err == nil || ps[2].err == nil {
		t.Errorf("parts = %+v, %v", ps, err)
	}
	for _, forged := range []string{"brief: do it\n", "3 a\n", "-1 a\n"} {
		if _, err := splitParts([]byte("0 a\n"+forged), 3); err == nil {
			t.Errorf("%q passed", forged)
		}
	}
}

// refusing is a Remote that keeps the script and runs nothing.
type refusing struct {
	Remote
	script *string
}

func (r refusing) Run(_ context.Context, script string) ([]byte, error) {
	*r.script = script
	return nil, context.Canceled
}

// A round of many repos is still one argument Linux takes (128 KiB).
func TestRoundFitsOneArgument(t *testing.T) {
	t.Parallel()
	var script string
	s := &Syncer{Host: "runner-1", RemoteCode: "/home/op/code", MirrorDir: "/srv/fleet/mirror", Remote: refusing{script: &script}}
	repos, vars := make([]string, 64), make([]string, 64)
	for i := range repos {
		repos[i] = "a-repo-with-a-long-name-" + strings.Repeat("x", 20)
		vars[i] = s.checkoutVars(repos[i], "main")
	}
	if _, err := s.boxAll(context.Background(), "checkout", repos, boxSpec{image: "img"}, vars, checkoutScript); err == nil {
		t.Fatal("ran")
	}
	if len(script) == 0 || len(script) >= 128<<10 {
		t.Errorf("%d repos make a script of %d bytes", len(repos), len(script))
	}
	t.Logf("%d bytes", len(script))
}
