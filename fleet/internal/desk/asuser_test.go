package desk

import (
	"strings"
	"testing"
)

// A session of another OS user runs through sudo in its dir, with its own environment and no desk hooks.
func TestASessionOfAnotherUserRunsThroughSudo(t *testing.T) {
	m := &Manager{Shell: "/bin/zsh", Claude: "/opt/op/claude", HookSettings: "/state/desk-hooks.json"}
	r := record{Name: "lead-shop", Dir: "/code/shop", Command: "claude --model opus", User: "fleetlead", Claude: "0b4bd8c4-8a8e-4c3b-9f0e-1d2a3b4c5d6e",
		Env: []string{"FLEET_TOKEN=", "FLEET_TOKEN_FILE=/srv/leads/shop.token", "bad name=x"}}
	argv := m.paneArgv(r, false)
	line := argv[len(argv)-1]
	for _, want := range []string{"'sudo' -n -u 'fleetlead' -H -- /bin/sh -lc ", "env -u TMUX -u TMUX_PANE", "cd '\\''/code/shop'\\'' && exec env", "FLEET_TOKEN_FILE=/srv/leads/shop.token",
		"--session-id 0b4bd8c4-8a8e-4c3b-9f0e-1d2a3b4c5d6e", "; exec '/bin/zsh' -l"} {
		if !strings.Contains(line, want) {
			t.Errorf("no %q in %s", want, line)
		}
	}
	for _, not := range []string{"/opt/op/claude", "desk-hooks", "bad name"} {
		if strings.Contains(line, not) {
			t.Errorf("%q in %s", not, line)
		}
	}
}
