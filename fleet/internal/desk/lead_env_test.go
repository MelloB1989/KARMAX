package desk

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// leadEnv is what fleetd gives a project lead's session (daemon/lead.go): a bare name is unset.
var leadEnv = []string{"FLEET_TOKEN=", "CAVEMAN_DEFAULT_MODE=off", "ANTHROPIC_BASE_URL"}

// runPane runs a session's pane line for real, with a claude that prints its environment and a sudo that keeps
// the caller's environment (the worst case, an env_keep rule) and skips the login profile, and returns what that claude saw.
func runPane(t *testing.T, user string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "seen")
	// A child writes each script, so no write fd on it is ever in this process for a parallel test's fork to
	// inherit: exec'ing it can never fail with ETXTBSY (text file busy).
	script := func(name, body string) string {
		p := filepath.Join(dir, name)
		w := exec.Command("/bin/sh", "-c", `cat > "$1" && chmod 755 "$1"`, "sh", p)
		w.Stdin = strings.NewReader(body)
		if b, err := w.CombinedOutput(); err != nil {
			t.Fatalf("writing %s: %v %s", name, err, b)
		}
		return p
	}
	claude := script("claude", "#!/bin/sh\nenv > "+out+"\n")
	sudo := script("sudo", "#!/bin/sh\nwhile [ \"$1\" != -- ] && [ $# -gt 0 ]; do shift; done; shift\nPATH="+dir+":$PATH exec /bin/sh -c \"$3\"\n")
	m := &Manager{Shell: "/bin/sh", Claude: claude, Sudo: sudo}
	argv := m.paneArgv(record{Name: "lead-shop", Dir: dir, Command: "claude", User: user, Env: leadEnv}, false)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "ANTHROPIC_BASE_URL=http://127.0.0.1:8787", "CAVEMAN_DEFAULT_MODE=megacave", "HOME="+dir, "ENV=", "BASH_ENV=")
	cmd.Stdin = nil
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pane: %v\n%s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("the lead's claude never ran: %v", err)
	}
	got := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			got[k] = v
		}
	}
	return got
}

// The caveman engine's URL in fleetd's own environment never reaches a lead, whether it runs as the desk's user
// (the pane inherits the tmux server's environment) or through sudo.
func TestLeadPaneDoesNotInheritTheEngineURL(t *testing.T) {
	t.Parallel()
	for name, user := range map[string]string{"desk user": "", "leads.user": "fleetlead"} {
		t.Run(name, func(t *testing.T) {
			got := runPane(t, user)
			if v, ok := got["ANTHROPIC_BASE_URL"]; ok {
				t.Errorf("ANTHROPIC_BASE_URL=%s reaches the lead", v)
			}
			if got["CAVEMAN_DEFAULT_MODE"] != "off" {
				t.Errorf("CAVEMAN_DEFAULT_MODE=%q in the lead, want off", got["CAVEMAN_DEFAULT_MODE"])
			}
		})
	}
}

func TestExportsUnsetsABareName(t *testing.T) {
	t.Parallel()
	if got, want := exports([]string{"A=1", "B", "bad name", "C=x y"}), "export A='1' C='x y'; unset B"; got != want {
		t.Errorf("exports = %q, want %q", got, want)
	}
}
