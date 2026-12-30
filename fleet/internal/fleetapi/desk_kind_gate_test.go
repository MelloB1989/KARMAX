package fleetapi

import (
	"encoding/json"
	"testing"
)

// Odd spellings of claude, env words, other paths and odd whitespace are all terminals.
func TestTerminalKindOddSpellings(t *testing.T) {
	for _, cmd := range []string{
		"/tmp/claude", "./claude", "FOO=1 claude", "PATH=/tmp claude", "claude\t--model", "claude\u00a0--model",
		"claude\v", "claude\f", "claude\u2003--x", "claude\u200b", "clаude", "claude  --x", "claude --x ", "",
		"claude --x=~/a", "claude {a,b}", "claude +(x)", "claude !x", "claude *", "claude ?", "claude [a]", "claude ^x",
		"claude #x", "claude a&b", "claude --settings={\"hooks\":1}",
	} {
		if !IsTerminal(cmd) {
			t.Errorf("%q: counted as Claude Code", cmd)
		}
	}
}

// A form of claude that ends at once, is a sub-command, takes a prompt, or names a file or program of the
// caller's runs no plain conversation: a terminal.
func TestTerminalKindNoConversation(t *testing.T) {
	for _, cmd := range []string{
		"claude --version", "claude -v", "claude --help", "claude -p hi", "claude --print", "claude doctor", "claude update",
		"claude migrate-installer", "claude mcp", "claude mcp add x -- sh", "claude config", "claude install",
		"claude --settings=/tmp/x.json", "claude --settings /tmp/x.json", "claude --mcp-config=/tmp/x.json",
		"claude --plugin-dir=/tmp/p", "claude --debug-file=/home/op/.bashrc", "claude --add-dir=/", "claude --add-dir /",
		"claude fix the tests", "claude --model", "claude --model=", "claude --model -p", "claude --continue=x",
		"claude --model opus doctor", "claude --resume x y",
	} {
		if !IsTerminal(cmd) {
			t.Errorf("%q: counted as Claude Code, yet it runs no plain conversation", cmd)
		}
	}
}

// What the desk, the chat API, project leads, the launch form and fleetctl's desk start stays Claude Code.
func TestTerminalKindConversations(t *testing.T) {
	for _, cmd := range []string{
		"claude", "claude --model opus", "claude --model=opus", "claude --model opus --resume 0b4bd8c4-8a8e-4c3b-9f0e-1d2a3b4c5d6e",
		"claude --resume", "claude --resume 0b4bd8c4-8a8e-4c3b-9f0e-1d2a3b4c5d6e --fork-session", "claude -c", "claude --continue",
		"claude --disallowedTools AskUserQuestion,ExitPlanMode", "claude --disallowedTools ExitPlanMode --model opus --effort high",
		"claude --name worker-b", "claude --dangerously-skip-permissions", "claude --permission-mode plan",
	} {
		if IsTerminal(cmd) {
			t.Errorf("%q: a terminal", cmd)
		}
	}
}

// A request's env never reaches a session: only fleetd sets it, for a project's lead.
func TestDeskCreateEnvIsNoRequestField(t *testing.T) {
	var c DeskCreate
	if err := json.Unmarshal([]byte(`{"dir":"~/code/x","command":"claude","env":["PATH=/tmp/x:/usr/bin","LD_PRELOAD=/tmp/x.so"]}`), &c); err != nil {
		t.Fatal(err)
	}
	if c.Env != nil {
		t.Errorf("env from a request: %q", c.Env)
	}
	b, _ := json.Marshal(DeskCreate{Env: []string{"FLEET_TOKEN_FILE=/x"}})
	if string(b) != `{"name":"","dir":"","command":""}` {
		t.Errorf("sent: %s", b)
	}
}

// What runs in a pane now: Claude Code with whatever flags the desk gave it is none; a shell or any other program is.
func TestTerminalRun(t *testing.T) {
	for run, want := range map[string]bool{
		"": false, "claude": false, "claude --dangerously-skip-permissions --append-system-prompt-file /x/p.md": false,
		RunShell: true, "agy": true, "vim": true, "bash": true, "sudo": true, "claudex": true, "/tmp/claude": true,
	} {
		if got := IsTerminalRun(run); got != want {
			t.Errorf("%q: %v, want %v", run, got, want)
		}
	}
}
