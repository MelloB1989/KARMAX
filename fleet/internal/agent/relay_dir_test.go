package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// fleetd's own cwd under systemd is the operator's home: a native relay's
// claude ran there and left a transcript in it every five minutes.
func TestANativeRelayRunsInItsOwnDirNotFleetdsCwd(t *testing.T) {
	// Not parallel: t.Setenv.
	bin := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "cwd")
	stream := filepath.Join(t.TempDir(), "stream")
	if err := os.WriteFile(stream, []byte(relaySaid("karmax", "[relayed from cc-1 — reply with: fleetctl tell cc-1 \"<text>\"]\nhello", true)), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n[ \"$1\" = agents ] && { echo '[{\"pid\":1,\"name\":\"karmax\"}]'; exit; }\npwd > " + logFile + "\necho \"$*\" >> " + logFile + "\ncat " + stream + "\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	dir := filepath.Join(t.TempDir(), "relay")
	a := &Agent{Name: "karmax", C: target.Container{}, RelayDir: dir}
	if err := a.Relay(context.Background(), "karmax", "cc-1", "hello"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitN(strings.TrimSpace(string(raw)), "\n", 2)
	if lines[0] != dir {
		wd, _ := os.Getwd()
		t.Fatalf("the relay's claude ran in %s (fleetd's cwd is %s), want %s", lines[0], wd, dir)
	}
	if !strings.Contains(lines[1], "--no-session-persistence") {
		t.Fatalf("a native relay persists its session: %s", lines[1])
	}
}
