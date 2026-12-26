package fleetctl

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/claudehooks"
)

var installAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// install runs the merge on a temp config directory holding settings ("" for none).
func install(t *testing.T, settings string) (dir string, run func() (string, error)) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "a home", ".claude")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if settings != "" {
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	at := installAt
	return dir, func() (string, error) {
		var out bytes.Buffer
		at = at.Add(time.Second)
		err := installHooks(&out, dir, at)
		return out.String(), err
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallHooksKeepsWhatIsThere(t *testing.T) {
	t.Parallel()
	const mine = `{"zeta": 1.50, "model": "opus", "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "a && b <c>"}]}],
		"StopFailure": [{"matcher": "x", "hooks": [{"type": "command", "command": "mine"}]}]}, "permissions": {"allow": ["Bash(ls:*)"], "deny": ["WebFetch"]}, "alpha": 12345678901234567890}`
	dir, run := install(t, mine)
	out, err := run()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "settings.json")
	got := read(t, file)
	at := -1
	for _, want := range []string{`"zeta": 1.50`, `"model"`, `"hooks"`, `"Stop"`, `a && b <c>`, `"StopFailure"`, `"mine"`, `desk-continue.sh`, `"PermissionRequest"`,
		`"permissions"`, `"allow"`, `"WebFetch"`, `"EnterPlanMode"`, `"alpha": 12345678901234567890`} {
		i := strings.Index(got, want)
		if i < at {
			t.Errorf("%s is missing or out of order in\n%s", want, got)
		}
		at = i
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode())
	}
	backups, _ := filepath.Glob(file + ".bak-*")
	if len(backups) != 1 || read(t, backups[0]) != mine {
		t.Errorf("backups %q", backups)
	}
	for _, want := range []string{backups[0], "+ hooks.StopFailure: ", "+ hooks.PermissionRequest: ", "+ permissions.deny: "} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	script := filepath.Join(dir, "fleet", "desk-continue.sh")
	if fi, err := os.Stat(script); err != nil || fi.Mode().Perm() != 0o700 || read(t, script) != string(claudehooks.Continue) {
		t.Errorf("script: %v", err)
	}
	if !strings.Contains(got, `"command": "'`+script+`'"`) {
		t.Errorf("the script's path, with its space, is not one word:\n%s", got)
	}

	if out, err = run(); err != nil || !strings.Contains(out, "already") {
		t.Errorf("second run: %q, %v", out, err)
	}
	if b, _ := filepath.Glob(file + ".bak-*"); len(b) != 1 || read(t, file) != got {
		t.Error("a second run changed something")
	}
}

func TestInstallHooksIntoNothing(t *testing.T) {
	t.Parallel()
	dir, run := install(t, "")
	if _, err := run(); err != nil {
		t.Fatal(err)
	}
	var s struct {
		Hooks map[string][]claudehooks.Entry
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(dir, "settings.json"))), &s); err != nil || len(s.Hooks) != 2 {
		t.Errorf("%+v, %v", s, err)
	}
	if b, _ := filepath.Glob(filepath.Join(dir, "*.bak-*")); len(b) != 0 {
		t.Errorf("backed up nothing: %q", b)
	}
}

func TestInstallHooksRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"{", "// mine\n{}", `{"a": 1,}`, "[]", "null", `{} {}`, `{"hooks": []}`, `{"hooks": {"StopFailure": {}}}`,
		`{"hooks": {"PermissionRequest": ["x"]}}`, `{"permissions": {"deny": "Bash"}}`, `{"hooks": {}, "hooks": {}}`} {
		dir, run := install(t, bad)
		if out, err := run(); err == nil {
			t.Errorf("%s: taken: %s", bad, out)
		}
		left, _ := os.ReadDir(dir)
		if got := read(t, filepath.Join(dir, "settings.json")); got != bad || len(left) != 1 {
			t.Errorf("%s: left %q and %d files", bad, got, len(left))
		}
	}
}

// An earlier version of our hook is replaced, and what the user put beside it stays.
func TestInstallHooksReplacesItsEarlierVersion(t *testing.T) {
	t.Parallel()
	dir, run := install(t, `{"hooks": {"PermissionRequest": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "echo 'The removal guard could not be sure of it'"}, {"type": "command", "command": "mine"}]}],
		"StopFailure": [{"hooks": [{"type": "command", "command": "/old/desk-continue.sh"}]}]}}`)
	if _, err := run(); err != nil {
		t.Fatal(err)
	}
	got := read(t, filepath.Join(dir, "settings.json"))
	if strings.Contains(got, "/old/") || strings.Contains(got, "sure of it") || !strings.Contains(got, `"mine"`) ||
		strings.Count(got, "desk-continue.sh") != 1 || strings.Count(got, "approval, so it was not run.") != 1 {
		t.Error(got)
	}
}

func TestInstallHooksWritesThroughALink(t *testing.T) {
	t.Parallel()
	dir, run := install(t, "")
	real := filepath.Join(t.TempDir(), "dotfiles.json")
	if err := os.WriteFile(real, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := run(); err != nil {
		t.Fatal(err)
	}
	if p, err := os.Readlink(link); err != nil || p != real || !strings.Contains(read(t, real), "StopFailure") {
		t.Errorf("link %q, %v", p, err)
	}
}

func TestUninstallTakesOnlyWhatInstallAdded(t *testing.T) {
	for name, c := range map[string]struct{ mine, want string }{
		"beside others":               {`{"b": 1, "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "mine"}]}], "StopFailure": [{"hooks": [{"type": "command", "command": "mine too"}]}]}, "permissions": {"allow": ["Read"], "deny": ["WebFetch"]}, "a": 2.50}`, ""},
		"their own deny of plan mode": {`{"permissions": {"deny": ["EnterPlanMode"]}}`, ""},
		"no hooks before":             {`{"model": "opus"}`, ""},
		"an empty list of theirs":     {`{"hooks": {"Stop": []}, "permissions": {"deny": []}}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", dir)
			t.Setenv("HOME", t.TempDir())
			file := filepath.Join(dir, "settings.json")
			if err := os.WriteFile(file, []byte(c.mine), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, flag := range []string{"--install", "--uninstall"} {
				if err := deskCmd([]string{"hooks", flag}); err != nil {
					t.Fatal(flag, err)
				}
			}
			var got, want bytes.Buffer
			json.Compact(&got, []byte(read(t, file)))
			json.Compact(&want, []byte(c.mine))
			if got.String() != want.String() {
				t.Errorf("left\n%s, want\n%s", got.String(), want.String())
			}
			before := read(t, file)
			if err := deskCmd([]string{"hooks", "--uninstall"}); err != nil || read(t, file) != before {
				t.Errorf("a second run changed something: %v", err)
			}
		})
	}
}

func TestInstallSaysRunningSessionsHaveThemToo(t *testing.T) {
	t.Parallel()
	_, run := install(t, "")
	if out, err := run(); err != nil || strings.Contains(out, "from now on") || !strings.Contains(out, "running sessions") {
		t.Errorf("%q, %v", out, err)
	}
}

func TestDeskHooksWantsOneOfItsFlags(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	for _, args := range [][]string{nil, {"x"}, {"hooks"}, {"hooks", "--print", "--install"}, {"hooks", "--install", "--uninstall"}, {"hooks", "--print", "x"}} {
		if deskCmd(args) == nil {
			t.Errorf("%q is taken", args)
		}
	}
	if err := deskCmd([]string{"hooks", "--print"}); err != nil {
		t.Error(err)
	}
	if left, _ := os.ReadDir(os.Getenv("CLAUDE_CONFIG_DIR")); len(left) != 0 {
		t.Error("--print wrote something")
	}
}
