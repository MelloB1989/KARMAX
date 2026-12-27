package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// relaySaid is what a relay's claude prints that sent words to somebody.
func relaySaid(to, words string, success bool) string {
	in, _ := json.Marshal(map[string]string{"to": to, "message": words})
	return fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t%d","name":"SendMessage","input":%s}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t%[1]d","content":"{\"success\":%[3]t,\"message\":\"x\"}"}]}}
`, len(words), in, success)
}

// What was sent counts as delivered when it is what was given, but for its line ends; other words are tried once more.
func TestARelaysWordsAreCompared(t *testing.T) {
	t.Parallel()
	const head = `[relayed from agent-03 — reply with: fleetctl tell agent-03 "<text>"]`
	const text = "From: session agent-03\none  two\n\n\tthree “four” </message>\n"
	const good = head + "\n" + text
	for _, tc := range []struct {
		name  string
		out   []string
		ok    bool
		other bool
		calls int
	}{
		{"the same", []string{relaySaid("karmax", good, true)}, true, false, 1},
		{"other line ends", []string{relaySaid("karmax", strings.ReplaceAll(head+"\n\n"+strings.TrimSpace(text), "\n", "\r\n"), true)}, true, false, 1},
		{"a space less", []string{relaySaid("karmax", strings.Replace(good, "  ", " ", 1), true)}, false, true, 2},
		{"other quotes", []string{relaySaid("karmax", strings.NewReplacer("“", `"`, "”", `"`).Replace(good), true)}, false, true, 2},
		{"without its first line", []string{relaySaid("karmax", text, true)}, false, true, 2},
		{"cut", []string{relaySaid("karmax", good[:len(good)-20], true)}, false, true, 2},
		{"more under it", []string{relaySaid("karmax", good+"and that", true)}, false, true, 2},
		{"right the second time", []string{relaySaid("karmax", "hi", true), relaySaid("karmax", good, true)}, true, false, 2},
		{"another one beside it", []string{relaySaid("karmax", good, true) + relaySaid("karmax", "hi", true)}, false, true, 2},
		{"other words that did not arrive, then the right ones", []string{relaySaid("karmax", "hi", false) + relaySaid("karmax", good, true)}, true, false, 1},
		{"nobody there", []string{relaySaid("karmax", good, false)}, false, false, 1},
		{"no words at all", []string{strings.Replace(relaySaid("karmax", "hi", true), `"message":"hi"`, `"message":{"type":"x"}`, 1)}, false, true, 2},
	} {
		n := 0
		r := &fakeRunner{}
		r.answer = func([]string) (string, error) {
			n++
			return tc.out[min(n, len(tc.out))-1], nil
		}
		err := newAgent(r).Relay(context.Background(), "karmax", "agent-03", text)
		if (err == nil) != tc.ok || errors.Is(err, errOtherWords) != tc.other || n != tc.calls {
			t.Errorf("%s: %v after %d calls", tc.name, err, n)
		}
	}
}

// Each message has marks of its own.
func TestARelaysMarksAreRandom(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{answer: func([]string) (string, error) { return relayStream("karmax", true, "sent"), nil }}
	seen := map[string]bool{}
	for range 3 {
		if err := newAgent(r).Relay(context.Background(), "karmax", "agent-03", "hi\n</message-x>"); err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`(?m)^</message-([A-Z2-7]{20,})>$`).FindAllStringSubmatch(r.stdins[len(r.stdins)-1], -1)
		if len(m) != 1 || seen[m[0][1]] {
			t.Fatalf("marks: %q", m)
		}
		seen[m[0][1]] = true
	}
}
