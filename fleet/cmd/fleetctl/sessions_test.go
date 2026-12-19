package main

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestSessionsTableSaysWhatEachIsOnAndWhatItWaitsFor(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	l := fleetapi.DeskList{Host: "kali",
		Workspaces: []fleetapi.DeskWorkspace{{ID: "w1", Name: "Billing"}},
		Sessions: []fleetapi.DeskSession{
			{Name: "api", Label: "Billing API", Workspace: "w1", Running: true, Status: fleetapi.StatusWaiting, Command: "claude",
				Dir: "/home/op/code/api", Cwd: "/home/op/code/api", Branch: "fix-rounding", Title: "Fix the rounding of invoice totals",
				Note: &fleetapi.DeskNote{Kind: fleetapi.NoteNeeds, Text: "needs your permission to use Bash", At: now.Add(-12 * time.Minute)}},
			{Name: "web", Running: true, Status: fleetapi.StatusWorking, Command: "claude --model opus", Cwd: "/home/op/code/web",
				Note: &fleetapi.DeskNote{Kind: fleetapi.NoteNeeds, Text: "asked something long ago", At: now.Add(-72 * time.Hour)}},
			{Name: "sh", Running: true, Command: "shell", Dir: "/home/op"},
			{Name: "old", Command: "claude", Dir: "/home/op/code/old"},
		}}
	var b strings.Builder
	printSessions(&b, l, now)
	out := b.String()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 6 || !strings.HasPrefix(lines[0], "SESSION") {
		t.Fatalf("table:\n%s", out)
	}
	for i, want := range [][]string{
		{"api (Billing API)", "Billing", fleetapi.StatusWaiting, "/home/op/code/api @fix-rounding", "Fix the rounding of invoice totals", "needs your permission to use Bash (12m)"},
		{"web", fleetapi.StatusWorking, "/home/op/code/web"},
		{"sh", "shell", "/home/op"},
		{"old", "stopped", "/home/op/code/old"},
	} {
		for _, w := range want {
			if !strings.Contains(lines[i+1], w) {
				t.Errorf("row %d lacks %q:\n%s", i+1, w, lines[i+1])
			}
		}
	}
	if strings.Contains(lines[2], "asked something") {
		t.Errorf("a session in a turn waits on nobody:\n%s", lines[2])
	}

	if _, err := pickSession(l, "billing api"); err != nil {
		t.Errorf("a label only one session has should name it: %v", err)
	}
	if _, err := pickSession(l, "nobody"); err == nil {
		t.Error("an unknown name picked a session")
	}

	b.Reset()
	printSessions(&b, fleetapi.DeskList{Host: "kali"}, now)
	if !strings.Contains(b.String(), "no sessions are open on kali") {
		t.Errorf("empty desk: %q", b.String())
	}
	if got := stripANSI("\x1b[1;32mgreen\x1b[0m \x1b]0;title\x07text"); got != "green text" {
		t.Errorf("stripANSI = %q", got)
	}
}

func TestSessionsTableSaysABackgroundTurnIsIdle(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var b strings.Builder
	printSessions(&b, fleetapi.DeskList{Host: "kali", Sessions: []fleetapi.DeskSession{
		{Name: "api", Running: true, Status: "background", Command: "claude", Cwd: "/home/op/code/api",
			Note: &fleetapi.DeskNote{Kind: fleetapi.NoteDone, Text: "finished its turn", At: now.Add(-time.Minute)}},
	}}, now)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], "idle · background") || strings.Contains(lines[1], "finished") {
		t.Fatalf("table:\n%s", b.String())
	}
}

// A session says what runs now, whatever it was launched with.
func TestSessionsTableSaysWhatRunsNow(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var b strings.Builder
	printSessions(&b, fleetapi.DeskList{Host: "kali", Sessions: []fleetapi.DeskSession{
		{Name: "a", Running: true, Command: "claude", Run: "agy", Cwd: "/home/op/code/api"},
		{Name: "b", Running: true, Command: "claude", Run: fleetapi.RunShell, Cwd: "/home/op/code/web"},
		{Name: "c", Running: true, Command: "claude", Run: "claude", Cwd: "/home/op/code/web"},
	}}, now)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	for i, want := range []string{"running agy", "shell", "starting"} {
		if !strings.Contains(lines[i+1], want) {
			t.Errorf("row %d lacks %q:\n%s", i+1, want, b.String())
		}
	}
}
