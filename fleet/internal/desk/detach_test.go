//go:build linux || darwin

package desk

import (
	"strconv"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"golang.org/x/sys/unix"
)

// Without a scope (macOS has no systemd) the server still leaves fleetd's
// session and process group, so neither launchd's end of fleetd's job nor
// a signal to its group reaches it.
func TestTheServerLeavesFleetdsProcessGroup(t *testing.T) {
	// Not parallel: newTestDesk sets env with t.Setenv.
	d := newTestDesk(t)
	d.create(fleetapi.DeskCreate{Name: "a", Dir: "~", Command: "shell"})
	pid, err := strconv.Atoi(d.tmux("display-message", "-p", "#{pid}"))
	if err != nil {
		t.Fatalf("server pid: %v", err)
	}
	sid, err := unix.Getsid(pid)
	if err != nil {
		t.Fatal(err)
	}
	pgid, err := unix.Getpgid(pid)
	if err != nil {
		t.Fatal(err)
	}
	ourSid, _ := unix.Getsid(0)
	if sid == ourSid || pgid == unix.Getpgrp() {
		t.Fatalf("server %d in session %d group %d: fleetd's (%d, %d)", pid, sid, pgid, ourSid, unix.Getpgrp())
	}
	if sid != pid {
		t.Errorf("server %d is not its session's leader (%d)", pid, sid)
	}
}
