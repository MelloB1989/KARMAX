package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// The gate is run as Claude Code runs it: the call on stdin, exit 2 refuses.
func TestTheRelaysGateLetsOnlyTheExactNameThrough(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		to, called string
		ok         bool
	}{
		{"karmax", "karmax", true},
		{"karmax", "karmax orchestrator work", false},
		{"karmax", "karmax [2ecac3]", false},
		{"karmax", "Karmax", false},
		{"agent-06", "agent-06:2", false},
		{"agent-06:2", "agent-06:2", true},
		{`it's "a" <b> \ é`, `it's "a" <b> \ é`, true},
		{`it's "a" <b> \ é`, `it's "a" <b> \ e`, false},
	} {
		s, err := relaySettings(tc.to, `"to":"`+tc.to+`"`)
		if err != nil {
			t.Fatal(err)
		}
		var set struct {
			Hooks struct {
				PreToolUse []struct {
					Matcher string
					Hooks   []struct{ Type, Command string }
				}
			}
		}
		if err := json.Unmarshal([]byte(s), &set); err != nil || set.Hooks.PreToolUse[0].Matcher != "SendMessage" {
			t.Fatalf("settings %s: %v", s, err)
		}
		// Claude Code writes the call unescaped (JSON.stringify), and the message quotes the right name.
		var call strings.Builder
		enc := json.NewEncoder(&call)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(map[string]any{"tool_name": "SendMessage", "tool_input": map[string]string{
			"to": tc.called, "message": `"to":"` + tc.to + `"`}})
		cmd := exec.Command("sh", "-c", set.Hooks.PreToolUse[0].Hooks[0].Command)
		cmd.Stdin = strings.NewReader(call.String())
		out, err := cmd.CombinedOutput()
		if tc.ok && err != nil || !tc.ok && cmd.ProcessState.ExitCode() != 2 {
			t.Errorf("for %q, a call to %q: %v (%s)", tc.to, tc.called, err, out)
		}
	}
}

// Only a message that may be in another session must not be sent again; one
// that was refused on the way, or cut before a result, has reached nobody.
func TestARelaySaysWhetherTheMessageIsInAnotherSession(t *testing.T) {
	t.Parallel()
	refused := strings.Replace(relayStream("agent-05", true, "x"), `"type":"tool_result",`, `"type":"tool_result","is_error":true,`, 1)
	cut := errors.New("signal: killed")
	for name, tc := range map[string]struct {
		out    string
		err    error
		astray bool
	}{
		"sent":                {relayStream("agent-05", true, "sent"), nil, true},
		"sent, then cut":      {relayStream("agent-05", true, "sent"), cut, true},
		"no result seen":      {strings.Join(strings.Split(relayStream("agent-05", true, "sent"), "\n")[:2], "\n"), nil, false},
		"refused by the gate": {refused, nil, false},
		"nobody there":        {relayStream("agent-05", false, "No agent named"), nil, false},
	} {
		r := &fakeRunner{answer: func([]string) (string, error) { return tc.out, tc.err }}
		if err := newAgent(r).Relay(context.Background(), "agent-03", "operator", "go"); err == nil || errors.Is(err, ErrWrongSession) != tc.astray {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
