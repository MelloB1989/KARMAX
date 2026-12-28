package agent

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTheSnapshotsCPUCounterIsRead(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"1500000 1030.25 200000 100000": "1.5s 17m10.25s 2",
		"1500000 1030.25 max 100000":    "1.5s 17m10.25s 0",
		"1500000 1030.25 ":              "", // no cpu.max: the host's own cgroup, not a container's
		" 1030.25 200000 100000":        "",
		"1500000 1030.25 NaN 100000":    "",
		"1500000 1030.25 inf 100000":    "",
		"1500000 1030.25 200000 NaN":    "",
		"":                              "",
	} {
		o, err := parseSnapshot("agent-03", []byte("==cpu==\n"+in+"\n==agents==\n[]\n"), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if c := o.CPU; c != nil {
			got = c.Usage.String() + " " + c.Uptime.String() + " " + strconv.FormatFloat(c.Cores, 'f', -1, 64)
		}
		if got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
}

func TestTheSnapshotPrintsThisContainersCounter(t *testing.T) {
	t.Parallel()
	for _, f := range []string{"/sys/fs/cgroup/cpu.stat", "/sys/fs/cgroup/cpu.max", "/proc/uptime"} {
		if _, err := os.Stat(f); err != nil {
			t.Skip(err)
		}
	}
	cmd := exec.Command("sh", "-c", snapshotScript)
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "FLEET_WORK="+t.TempDir(), "XDG_RUNTIME_DIR="+t.TempDir())
	out, _ := cmd.Output()
	if c := cpuCounter(sections(out)["cpu"]); c == nil || c.Usage <= 0 || c.Uptime <= 0 {
		t.Fatalf("counter = %+v from %q", c, sections(out)["cpu"])
	}
}

// Every slot looks at every live session of the host, so what one costs is
// paid slots times sessions a tick: one process reads them all.
func TestTheSnapshotReadsEveryOwnerAtOnce(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.MkdirAll(home+"/.claude/sessions", 0o700); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, env := range [][]string{{"FLEET_AGENT=agent-03", "FLEET_ROLE=relay"}, {"FLEET_ROLE=agent", "FLEET_AGENT=agent-04:2"},
		{"FLEET_AGENT=agent-05", "X=FLEET_AGENT=agent-09"}, {"NOT_FLEET_AGENT=agent-06"}} {
		c := exec.Command("sleep", "300")
		c.Env = env
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
		pid := strconv.Itoa(c.Process.Pid)
		_ = os.WriteFile(home+"/.claude/sessions/"+pid+".json", []byte(`{}`), 0o600)
		switch env[0] {
		case "FLEET_AGENT=agent-03":
			want[pid+" agent-03 relay"] = true
		case "FLEET_ROLE=agent":
			want[pid+" agent-04:2 agent"] = true
		case "FLEET_AGENT=agent-05":
			want[pid+" agent-05"] = true
		}
	}
	cmd := exec.Command("sh", "-c", snapshotScript)
	cmd.Env = append(os.Environ(), "HOME="+home, "FLEET_WORK="+t.TempDir(), "XDG_RUNTIME_DIR="+t.TempDir())
	out, _ := cmd.Output()
	got := strings.Split(strings.TrimSpace(sections(out)["owners"]), "\n")
	for _, l := range got {
		if !want[strings.TrimSpace(l)] {
			t.Errorf("owner %q, want one of %v", l, want)
		}
	}
	if len(got) != len(want) {
		t.Errorf("owners = %q, want %v", got, want)
	}
}
