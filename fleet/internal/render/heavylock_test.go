package render

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Every place that tells an agent to take the build host's lock says flock -o.
func TestHeavyLockCloses(t *testing.T) {
	lock := regexp.MustCompile(`flock[^\n]*\n?\s*~/heavy\.lock`)
	for _, f := range []string{"brief.md.tmpl", "orchestrator.md.tmpl", "../guide/guide.md",
		"../../../docs/AGENT-FLEET.md", "../../../packaging/fleet/skills/fleet-agent/SKILL.md"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		cmds := lock.FindAllString(string(b), -1)
		if len(cmds) == 0 {
			t.Errorf("%s does not name the lock", f)
		}
		for _, c := range cmds {
			if !strings.Contains(c, " -o") {
				t.Errorf("%s: %q lacks -o", f, c)
			}
		}
	}
}

// A lock taken with flock -o frees when the job ends, even with a process of
// the job still running; without -o that process keeps it.
func TestHeavyLockFrees(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	for _, tc := range []struct {
		opt  string
		free bool
	}{{"-o", true}, {"", false}} {
		t.Run("flock "+tc.opt, func(t *testing.T) {
			dir := t.TempDir()
			job := `cd "$0" && nohup flock ` + tc.opt + ` heavy.lock nice sh -c 'sleep 30 & echo $! > pid' > run.log 2>&1 < /dev/null & wait`
			if out, err := exec.Command("sh", "-c", job, dir).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			b, err := os.ReadFile(filepath.Join(dir, "pid"))
			if err != nil {
				t.Fatal(err)
			}
			pid := strings.TrimSpace(string(b))
			n, err := strconv.Atoi(pid)
			if err != nil {
				t.Fatal(err)
			}
			p, err := os.FindProcess(n)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Kill()
			free := exec.Command("flock", "-n", "-o", filepath.Join(dir, "heavy.lock"), "true").Run() == nil
			if err := exec.Command("sh", "-c", "kill -0 "+pid).Run(); err != nil {
				t.Fatalf("the background process ended early: %v", err)
			}
			if free != tc.free {
				t.Errorf("free = %v, want %v", free, tc.free)
			}
		})
	}
}
