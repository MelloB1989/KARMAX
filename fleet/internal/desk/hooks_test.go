package desk

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/claudehooks"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

type hooksFile struct {
	Permissions struct{ Deny []string }
	Hooks       map[string][]claudehooks.Entry
}

func readHooks(t *testing.T, path string) hooksFile {
	t.Helper()
	var f hooksFile
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return f
}

// keepsGoing checks the hooks that keep a session from waiting, and that the continue script is there to run.
func keepsGoing(t *testing.T, f hooksFile, script string) {
	t.Helper()
	if d := f.Permissions.Deny; len(d) != 1 || d[0] != "EnterPlanMode" {
		t.Errorf("denied tools %q, want EnterPlanMode only", d)
	}
	sf := f.Hooks["StopFailure"]
	if len(sf) != 1 || sf[0].Matcher != "" || sf[0].Hooks[0].Command != shq(script) || !sf[0].Hooks[0].AsyncRewake || sf[0].Hooks[0].Timeout != 600 {
		t.Errorf("StopFailure %+v", sf)
	}
	if pr := f.Hooks["PermissionRequest"]; len(pr) != 1 || pr[0].Matcher != "Bash" || pr[0].Hooks[0].Command != claudehooks.DenyCommand {
		t.Errorf("PermissionRequest %+v", pr)
	}
	cmd := exec.Command("sh", "-c", shq(script)) // no payload: it runs, and has nothing to do
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%s: %v %s", script, err, out)
	}
}

func TestADeskSessionsHooksKeepItGoing(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	state := filepath.Join(t.TempDir(), "a state dir") // a path with spaces
	d.HookScript, d.HookSettings = filepath.Join(state, "desk-hook.sh"), filepath.Join(state, hookSettingsFile)
	d.create(fleetapi.DeskCreate{Dir: "~/code", Name: "api"})
	eventually(t, "claude's start", func() bool { return len(d.starts()) == 1 })
	if got := d.starts()[0]; !strings.HasSuffix(got, "--settings "+d.HookSettings) {
		t.Fatalf("claude started with %q", got)
	}
	f := readHooks(t, d.HookSettings)
	keepsGoing(t, f, filepath.Join(state, "desk-continue.sh"))
	for _, ev := range []string{"Notification", "Stop", "UserPromptSubmit", "PreToolUse"} {
		if len(f.Hooks[ev]) != 1 {
			t.Errorf("no %s hook", ev)
		}
	}
}

// A session of another OS user gets the hooks from that user's own ~/.claude: they cannot read fleetd's.
func TestASessionOfAnotherUserGetsItsOwnHooks(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "lead's home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	sudo := filepath.Join(t.TempDir(), "sudo")
	testexec.WriteScript(t, sudo, "#!/bin/sh\n[ \"$1 $2 $3 $4 $5\" = \"-n -u fleetlead -H --\" ] || exit 9\nshift 5\nHOME="+shq(home)+" exec \"$@\"\n")
	state := t.TempDir()
	m := &Manager{Shell: "/bin/sh", Claude: "claude", Sudo: sudo, HookScript: filepath.Join(state, "desk-hook.sh"), HookSettings: filepath.Join(state, hookSettingsFile)}
	m.keepHooks("fleetlead", m.userHooks("fleetlead"))
	argv := m.paneArgv(record{Name: "lead-shop", Dir: "/code/shop", Command: "claude", User: "fleetlead"}, false)
	dir := filepath.Join(home, ".claude", "fleet")
	file := filepath.Join(dir, hookSettingsFile)
	if line := argv[len(argv)-1]; !strings.Contains(line, hookSettingsFile) || strings.Contains(line, state) {
		t.Errorf("pane runs %s", line)
	}
	f := readHooks(t, file)
	keepsGoing(t, f, filepath.Join(dir, "desk-continue.sh"))
	if len(f.Hooks) != 4 { // and what the line of who writes means, and who typed
		t.Errorf("hooks %v: a note the user cannot write", f.Hooks)
	}
	if left, _ := filepath.Glob(filepath.Join(state, "*")); len(left) != 0 {
		t.Errorf("written for the desk's own user: %q", left)
	}

	m.Sudo = "/nonexistent/sudo"
	m.keepHooks("fleetlead", m.userHooks("fleetlead"))
	argv = m.paneArgv(record{Name: "lead-shop", Dir: "/code/shop", Command: "claude", User: "fleetlead"}, false)
	if line := argv[len(argv)-1]; strings.Contains(line, "--settings") {
		t.Errorf("hooks that were not written are named: %s", line)
	}
}

// AskedAt is a question's or a plan's, told apart by when it was asked; a dialog the person opened is none.
func TestAskedAtIsWhenItAsked(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	d.create(fleetapi.DeskCreate{Dir: "~/code", Name: "api"})
	eventually(t, "claude's state", func() bool { return d.all().Sessions[0].Status == fleetapi.StatusIdle })
	files, _ := filepath.Glob(filepath.Join(d.ClaudeDir, "sessions", "*.json"))
	if len(files) != 1 {
		t.Fatalf("session files %q", files)
	}
	var s map[string]any
	b, _ := os.ReadFile(files[0])
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		status, waitingFor string
		at, want           int64
	}{
		{"waiting", "input needed", 1767225600000, 1767225600000},
		{"waiting", "input needed", 1767225601500, 1767225601500},
		{"waiting", "permission prompt", 1767225602000, 1767225602000},
		{"waiting", "", 1767225603000, 1767225603000},
		{"waiting", "dialog open", 1767225604000, 0},
		{"busy", "", 1767225605000, 0},
		{"idle", "", 1767225606000, 0},
	} {
		s["status"], s["waitingFor"], s["statusUpdatedAt"] = c.status, c.waitingFor, c.at
		b, _ := json.Marshal(s)
		if err := os.WriteFile(files[0], b, 0o600); err != nil {
			t.Fatal(err)
		}
		got := int64(0)
		if at := d.all().Sessions[0].AskedAt; !at.IsZero() {
			got = at.UnixMilli()
		}
		if got != c.want {
			t.Errorf("%s %q: asked at %d, want %d", c.status, c.waitingFor, got, c.want)
		}
	}
}
