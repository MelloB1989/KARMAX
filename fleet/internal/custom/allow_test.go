package custom

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fleetOf map[string]bool // agent → sandbox

func (f fleetOf) SandboxAgent(n string) (known, sandbox bool) { s, ok := f[n]; return ok, s }

func full(t *testing.T, text string) error {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "helpdesk.md"), []byte("Answer kindly."), 0o600)
	os.Symlink("/etc/passwd", filepath.Join(dir, "link.md"))
	os.Mkdir(filepath.Join(dir, "tool-files"), 0o700)
	os.Symlink("/etc", filepath.Join(dir, "etc-link"))
	c, err := Parse(filepath.Join(dir, File), []byte(text))
	if err != nil {
		return err
	}
	return c.Fits(fleetOf{"agent-07": true, "agent-01": false})
}

const whole = `rate: 60
groups:
  developers:
    logins: [ada@example.com]
    domain: example.com
    allow:
      - {api: agents.chat, profiles: [helpdesk], sessions: own, open: 2, day: 20, turns: 150}
      - {api: files.get, files: [tool]}
      - {api: tasks.run, agents: [agent-07], repos: [web]}
profiles:
  helpdesk:
    about: Questions
    agents: [agent-07]
    brief: helpdesk.md
    model: sonnet
    repos: [web, team/api]
    tools: [Read, Grep]
    idle: 12h
files:
  tool: {dir: tool-files, path: /tool}
`

func TestTheWholeFileAndItsMistakes(t *testing.T) {
	if err := full(t, whole); err != nil {
		t.Fatal(err)
	}
	for _, x := range [][3]string{ // what, put for it, and what the error must have
		{"day: 20", "dya: 20", "line 7"},
		{"turns: 150", "turns: 0", "turns: want 1 or more"},
		{"sessions: own", "sessions: mine", "line 7"},
		{"open: 2", "open: 0", "line 7"},
		{"open: 2", "repos: [web]", "does not understand repos"},
		{"profiles: [helpdesk]", "profiles: []", "is empty"},
		{"profiles: [helpdesk]", "profiles: [other]", `no profile "other"`},
		{"profiles: [helpdesk], ", "", "needs profiles"},
		{"agents.chat", "agents.chatt", "line 7"},
		{"agents.chat", "chat.view", "access:"},
		{"files: [tool]", "files: [tools]", `no folder "tools"`},
		{"repos: [web]}", "repos: }", "repos is empty"},
		{"domain: example.com", "domain: gmail.com", "anybody"},
		{"domain: example.com", "domain: com", "line 5"},
		{"domain: example.com", `domain: "*.com"`, "line 5"},
		{"domain: example.com", "domain:", "line 5"},
		{"    agents: [agent-07]\n    brief", "    agents: [agent-01]\n    brief", "trusted: true"},
		{"agents: [agent-07], repos", "agents: [agent-01], repos", "trusted: true"},
		{"    agents: [agent-07]\n    brief", "    agents: [agent-99]\n    brief", "no agent"},
		{"    agents: [agent-07]\n    brief", "    brief", "no agents"},
		{"brief: helpdesk.md", "brief: ../helpdesk.md", "line 14"},
		{"brief: helpdesk.md", "brief: link.md", "line 14"},
		{"brief: helpdesk.md", "brief: none.md", "line 14"},
		{"model: sonnet", `model: "--x"`, "line 15"},
		{"team/api", "../api", "line 16"},
		{"tools: [Read, Grep]", "tools: [Read, Task]", "line 17"},
		{"tools: [Read, Grep]", "tools: []", "line 17"},
		{"tools: [Read, Grep]", "tools: [Edit]", "line 17"},
		{"tools: [Read, Grep]", "exclude: []", "line 17"},
		{"tools: [Read, Grep]", `exclude: ["[a"]`, "line 17"},
		{"idle: 12h", "idle: 12", "line 18"},
		{"path: /tool", "path: /v1", "line 20"},
		{"path: /tool", "path: /a/b", "line 20"},
		{"dir: tool-files", "dir: ..", "line 20"},
		{"dir: tool-files", "dir: etc-link", "line 20"},
		{"dir: tool-files", "dir: /etc", "line 20"},
		{"rate: 60", "rate: 0", "line 1"},
	} {
		text := strings.Replace(whole, x[0], x[1], 1)
		if text == whole {
			t.Fatalf("%q is not in the file", x[0])
		}
		if err := full(t, text); err == nil || !strings.Contains(err.Error(), x[2]) {
			t.Errorf("%q for %q: want %q, got %v", x[1], x[0], x[2], err)
		}
	}
	if err := full(t, strings.Replace(whole, "    agents: [agent-07]\n    brief", "    agents: [agent-01]\n    trusted: true\n    brief", 1)); err != nil {
		t.Errorf("trusted: %v", err)
	}
}

func TestBashIsWarnedOf(t *testing.T) {
	c, err := Parse(filepath.Join(t.TempDir(), File), []byte("profiles:\n  a:\n    agents: [x]\n    tools: [Read, Bash]\n  b: {agents: [x]}\n"))
	if w := c.Warnings(); err != nil || len(w) != 1 || !strings.Contains(w[0], "line 4: profiles.a") {
		t.Errorf("%q %v", w, err)
	}
}

func TestOfDomain(t *testing.T) {
	for login, want := range map[string]bool{"a@example.com": true, "A@Example.COM": true, "a@evil-example.com": false, "a@example.com.evil.org": false,
		"a@sub.example.com": false, "example.com": false, "@example.com": false, "a@b@example.com": false, "": false} {
		if got := OfDomain(login, "example.com"); got != want {
			t.Errorf("%q: %v", login, got)
		}
	}
	if OfDomain("a@", "") {
		t.Error("no domain is everybody's")
	}
}

func TestWatchingAndSteeringAreNamed(t *testing.T) {
	t.Parallel()
	for entry, bad := range map[string]string{
		"{api: agents.watch}": "agents", "{api: agents.watch, projects: [shop]}": "agents", "{api: agents.steer}": "agents",
		"{api: agents.watch, agents: [agent-02], detail: none}": "detail", "{api: agents.steer, agents: [agent-02], detail: all}": "detail",
		"{api: agents.watch, agents: [agent-02], sessions: all}": "sessions",
	} {
		if _, err := Parse(filepath.Join(t.TempDir(), File), []byte("groups:\n  g:\n    logins: [ada@example.com]\n    allow: ["+entry+"]\n")); err == nil || !strings.Contains(err.Error(), bad) {
			t.Errorf("%s: %v", entry, err)
		}
	}
	for entries, want := range map[string][]string{
		"{api: agents.watch, agents: [agent-02], detail: words}": nil,
		"{api: agents.watch, agents: [agent-02]}":                {"briefs, code and tool output"},
		"{api: agents.steer, agents: [agent-02]}":                {"with the agents' rights", "no agents.watch"},
	} {
		c, err := Parse(filepath.Join(t.TempDir(), File), []byte("groups:\n  g:\n    logins: [ada@example.com]\n    allow: ["+entries+"]\n"))
		if err != nil {
			t.Fatal(err)
		}
		w := c.Warnings()
		if len(w) != len(want) {
			t.Errorf("%s: %q", entries, w)
			continue
		}
		for i := range w {
			if !strings.Contains(w[i], want[i]) {
				t.Errorf("%s: %q", entries, w)
			}
		}
	}
}
