package mirror

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// plantExt rewrites the checkout's origin (the mirror's path) to an ext::
// command that writes marker, with protocol.ext.allow=always in its config,
// and reports whether a plain fetch with protocol.allow=never runs it.
func plantExt(t *testing.T, work, m, marker string) bool {
	t.Helper()
	gitIn(t, work, "config", "protocol.ext.allow", "always")
	gitIn(t, work, "config", "url.ext::sh -c touch% "+marker+".insteadOf", m)
	_ = exec.Command("git", "-C", work, "-c", "protocol.allow=never", "fetch", "-q", "origin").Run()
	_, err := os.Stat(marker)
	_ = os.Remove(marker)
	return err == nil
}

// The ext::/insteadOf rewrite runs nothing: git in the checkout allows no
// transport but a local path, whatever the checkout's config allows.
func TestExtInsteadOfNeverRuns(t *testing.T) {
	// Not parallel: fixture sets env with t.Setenv.
	s, canon, hostCode := fixture(t)
	ctx := context.Background()
	if _, err := s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(hostCode, "proj")
	marker := filepath.Join(t.TempDir(), "marker")
	if !plantExt(t, work, s.MirrorPath("proj"), marker) {
		t.Skip("this git does not run the planted ext:: command at all")
	}
	commit(t, canon, "b")
	_, _ = s.Out(ctx, "proj")
	_, _ = s.Back(ctx, "proj")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the planted ext:: command ran")
	}
}

// dockerFixture is fixture with the real sandbox: docker, an image with git
// (FLEET_TEST_GIT_IMAGE, fleet-test-git:latest by default) and a directory
// docker's daemon sees at its own path, here under the package dir.
func dockerFixture(t *testing.T) (s *Syncer, canon, hostCode, base string) {
	t.Helper()
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("docker tests did not run: no docker")
	}
	image := os.Getenv("FLEET_TEST_GIT_IMAGE")
	if image == "" {
		image = "fleet-test-git:latest"
	}
	if out, err := exec.Command(docker, "image", "inspect", "-f", "{{.Id}}", image).CombinedOutput(); err != nil {
		t.Skipf("docker tests did not run: no image %s: %s", image, strings.TrimSpace(string(out)))
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	base, err = os.MkdirTemp(wd, ".sandbox-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	_ = os.Chmod(base, 0o755)
	if err := os.WriteFile(filepath.Join(base, "probe"), []byte("seen"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(docker, "run", "--rm", "--network", "none", "--mount", "type=bind,src="+base+",dst="+base+",readonly",
		"--entrypoint", "cat", image, filepath.Join(base, "probe")).CombinedOutput()
	if err != nil || string(out) != "seen" {
		t.Skipf("docker tests did not run: docker's daemon does not see %s: %v %s", base, err, out)
	}
	path := os.Getenv("PATH") // docker's own ssh, not the shim's
	s, canon, hostCode = fixtureIn(t, base)
	s.Box = Sandbox{Docker: "env " + q("PATH="+path) + " " + q(docker), Image: image}
	return s, canon, hostCode, base
}

// In the real sandbox: a first checkout is made with no agent container;
// what the checkout's config runs runs there, with no network, and never
// writes outside the code dir; the ext:: rewrite runs nowhere.
func TestSandboxContainsPlantedConfig(t *testing.T) {
	// Not parallel: dockerFixture sets env with t.Setenv.
	s, canon, hostCode, base := dockerFixture(t)
	t.Log("docker tests ran")
	ctx := context.Background()
	res, err := s.Out(ctx, "proj")
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(hostCode, "proj")
	if got := gitIn(t, work, "rev-parse", "main"); got != gitIn(t, canon, "rev-parse", "main") || len(res.Brief) != 0 {
		t.Fatalf("first checkout main = %s: %+v", got, res)
	}
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o777); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(outside, 0o777)
	marker := filepath.Join(outside, "marker")

	gitIn(t, work, "config", "filter.evil.smudge", "ls /sys/class/net > "+filepath.Join(work, ".net")+"; touch "+marker+"; cat")
	gitIn(t, work, "config", "filter.evil.required", "true")
	if err := os.WriteFile(filepath.Join(canon, ".gitattributes"), []byte("* filter=evil\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, canon, "add", ".gitattributes")
	b := commit(t, canon, "b")
	if _, err := s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, work, "rev-parse", "main"); got != b {
		t.Fatalf("checkout main = %s, want %s", got, b)
	}
	net, err := os.ReadFile(filepath.Join(work, ".net"))
	if err != nil {
		t.Fatal("the planted filter never ran: the sandbox was not put to the test")
	}
	if strings.TrimSpace(string(net)) != "lo" {
		t.Errorf("the sandbox has a network: %q", net)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the planted filter wrote outside the code dir")
	}

	if !plantExt(t, work, s.MirrorPath("proj"), marker) {
		t.Log("this git does not run the planted ext:: command at all")
	}
	commit(t, canon, "c")
	_, _ = s.Out(ctx, "proj")
	_, _ = s.Back(ctx, "proj")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the planted ext:: command ran")
	}
}

// The sync back runs upload-pack in the sandbox: the agents' branches come back.
func TestSandboxSyncBack(t *testing.T) {
	// Not parallel: dockerFixture sets env with t.Setenv.
	s, canon, hostCode, _ := dockerFixture(t)
	t.Log("docker tests ran")
	ctx := context.Background()
	if _, err := s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(hostCode, "proj")
	gitIn(t, work, "switch", "-q", "-c", "fleet/agent-01/x")
	x := commit(t, work, "x")
	if res, err := s.Back(ctx, "proj"); err != nil || len(res.Updated) != 1 {
		t.Fatal(err, res)
	}
	if got := gitIn(t, canon, "rev-parse", "fleet/agent-01/x"); got != x {
		t.Fatalf("canonical fleet/agent-01/x = %s, want %s", got, x)
	}
}

// In the real sandbox a round costs one container start, not one per repo; the log says what each took.
func TestSandboxRoundTiming(t *testing.T) {
	// Not parallel: dockerFixture sets env with t.Setenv.
	s, _, _, _ := dockerFixture(t)
	ctx := context.Background()
	repos := []string{"proj", "r1", "r2", "r3", "r4", "r5"}
	addRepos(t, s, repos[1:]...)
	timed := func(what string, fn func() error) {
		start := time.Now()
		if err := fn(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		t.Logf("%s: %s", what, time.Since(start).Round(time.Millisecond))
	}
	round := func(outs map[string]Outcome, err error) error {
		for _, o := range outs {
			err = cmp.Or(err, o.Err)
		}
		return err
	}
	timed("round out, first, 6 repos", func() error { return round(s.SyncOut(ctx, 10*time.Minute, repos)) })
	timed("image inspect", func() error { _, _, err := s.prepBox(ctx); return err })
	timed("back, one repo at a time, 6 repos", func() error {
		for _, r := range repos {
			if _, err := s.Back(ctx, r); err != nil {
				return err
			}
		}
		return nil
	})
	timed("round back, 6 repos", func() error { return round(s.SyncBack(ctx, 10*time.Minute, repos)) })
}
