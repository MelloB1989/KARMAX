package agent

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// relaySaid is what a relay's claude prints that sent words to somebody.
func relaySaid(to, words string, success bool) string {
	in, _ := json.Marshal(map[string]string{"to": to, "message": words})
	return fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t%d","name":"SendMessage","input":%s}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t%[1]d","content":"{\"success\":%[3]t,\"message\":\"x\"}"}]}}
`, len(words), in, success)
}

// relayRefused is relaySaid for words that the hook kept back.
func relayRefused(to, words string) string {
	return strings.Replace(relaySaid(to, words, false), `"content":"{\"success\":false,\"message\":\"x\"}"`, `"is_error":true,"content":"`+notTheWords+`. Send"`, 1)
}

// What was sent counts as delivered when it is what was given, but for its line ends. Other words that were kept back
// are tried once more; those that arrived are not.
func TestARelaysWordsAreCompared(t *testing.T) {
	t.Parallel()
	const head = `[relayed from agent-03 — reply with: fleetctl tell agent-03 "<text>"]`
	const text = "From: session agent-03\none  two\n\n\tthree “four” </message>\n"
	const good = head + "\n" + text
	arrived := func(words string) []string { return []string{relaySaid("karmax", words, true)} }
	for _, tc := range []struct {
		name  string
		out   []string
		cut   bool // the relay's claude fails after it
		ok    bool
		other bool
		calls int
	}{
		{"the same", arrived(good), false, true, false, 1},
		{"other line ends", arrived(strings.ReplaceAll(head+"\n\n"+strings.TrimSpace(text), "\n", "\r\n")), false, true, false, 1},
		{"a space less", arrived(strings.Replace(good, "  ", " ", 1)), false, false, true, 1},
		{"other quotes", arrived(strings.NewReplacer("“", `"`, "”", `"`).Replace(good)), false, false, true, 1},
		{"without its first line", arrived(text), false, false, true, 1},
		{"its end is missing", arrived(good[:len(good)-20]), false, false, true, 1},
		{"more under it", arrived(good + "and that"), false, false, true, 1},
		{"no words at all", []string{strings.Replace(relaySaid("karmax", "hi", true), `"message":"hi"`, `"message":{"type":"x"}`, 1)}, false, false, true, 1},
		{"other words, then cut", arrived("hi"), true, false, true, 1},
		{"the same, then cut", arrived(good), true, true, false, 1},
		{"another one beside it", []string{relaySaid("karmax", good, true) + relaySaid("karmax", "hi", true)}, false, true, false, 1},
		{"kept back twice", []string{relayRefused("karmax", "hi")}, false, false, true, 2},
		{"kept back, and it gave up", []string{relayRefused("karmax", "hi")}, true, false, true, 2},
		{"right the second time", []string{relayRefused("karmax", "hi"), relaySaid("karmax", good, true)}, false, true, false, 2},
		{"away the second time", []string{relayRefused("karmax", "hi"), relaySaid("karmax", good, false)}, false, false, false, 2},
		{"kept back, then the right ones", []string{relayRefused("karmax", "hi") + relaySaid("karmax", good, true)}, false, true, false, 1},
		{"kept back, then nobody there", []string{relayRefused("karmax", "hi") + relaySaid("karmax", good, false)}, false, false, false, 1},
		{"nobody there", []string{relaySaid("karmax", good, false)}, false, false, false, 1},
		{"nobody there for other words", []string{relaySaid("karmax", "hi", false)}, false, false, false, 1},
		{"no result", []string{strings.SplitAfter(relaySaid("karmax", "hi", true), "\n")[0]}, true, false, false, 1},
	} {
		n := 0
		r := &fakeRunner{names: []string{"karmax"}}
		r.answer = func([]string) (string, error) {
			n++
			var err error
			if tc.cut {
				err = errors.New("exit status 1")
			}
			return tc.out[min(n, len(tc.out))-1], err
		}
		err := newAgent(r).Relay(context.Background(), "karmax", "agent-03", text)
		if (err == nil) != tc.ok || errors.Is(err, ErrOtherWords) != tc.other || n != tc.calls {
			t.Errorf("%s: %v after %d calls", tc.name, err, n)
		}
	}
}

// filesRunner is a fakeRunner that also takes files.
type filesRunner struct {
	*fakeRunner
	put map[string]string
}

func (f *filesRunner) Stream(_ context.Context, argv []string, stdin io.Reader, _ io.Writer) (target.Result, error) {
	if stdin == nil { // the sweep
		return target.Result{}, nil
	}
	for tr := tar.NewReader(stdin); ; {
		h, err := tr.Next()
		if err != nil {
			return target.Result{}, nil
		}
		b, _ := io.ReadAll(tr)
		f.put[argv[len(argv)-1]+"/"+h.Name] = string(b)
	}
}

// A long message, and one that the model does not copy, goes as a file, and the message that says so has the same writer.
func TestAMessageThatIsNotCopiedGoesAsAFile(t *testing.T) {
	t.Parallel()
	const line = "From: Ada Example <ada@example.com> (operator, app)\n"
	long := line + strings.Repeat("a long line\n", 2000)
	for _, native := range []bool{false, true} {
		for name, tc := range map[string]struct {
			text, first string
			calls       int
		}{
			"long":                {long, line + "[fleetd] ", 1},
			"odd":                 {line + "odd words", line + "[fleetd] ", 2},
			"odd, and fleetd's":   {"[fleetd] odd words", "[fleetd] ", 2},
			"plain":               {line + "hello", line + "hello", 1},
			"just not a long one": {line + strings.Repeat("x", relayLong-len(line)), line + "xxx", 1},
		} {
			r := &filesRunner{fakeRunner: &fakeRunner{names: []string{"karmax"}}, put: map[string]string{}}
			r.answer = func([]string) (string, error) {
				if strings.Contains(r.stdins[len(r.stdins)-1], "odd words") {
					return relayRefused("karmax", "even words"), nil
				}
				return relayStream("karmax", true, "sent"), nil
			}
			a := newAgent(r.fakeRunner)
			a.C.Runner = r
			if native {
				a.RelayDir = t.TempDir()
			}
			if err := a.Relay(context.Background(), "karmax", "ada@example.com", tc.text); err != nil || len(r.stdins) != tc.calls {
				t.Errorf("%s: %v after %d calls", name, err, len(r.stdins))
				continue
			}
			var got string
			if err := json.Unmarshal([]byte(relayGiven(r.stdins[len(r.stdins)-1])), &got); err != nil {
				t.Fatal(err)
			}
			_, got, _ = strings.Cut(got, "\n") // the relay's own line
			if !strings.HasPrefix(got, tc.first) {
				t.Errorf("%s: %.200q", name, got)
			}
			if !strings.HasPrefix(tc.first, line+"[") && !strings.HasPrefix(tc.first, "[") {
				if len(r.put) > 0 {
					t.Errorf("%s: a file for nothing", name)
				}
				continue
			}
			path := got[strings.LastIndex(got, " ")+1:]
			has := r.put[path]
			if native {
				b, err := os.ReadFile(path)
				if fi, serr := os.Stat(path); err != nil || serr != nil || fi.Mode().Perm() != 0o600 {
					t.Errorf("%s: %v", name, err)
				}
				has = string(b)
			} else if !strings.HasPrefix(path, "/work/inbox/messages/") {
				t.Errorf("%s: in %s", name, path)
			}
			if has != tc.text {
				t.Errorf("%s: the file has %.100q", name, has)
			}
		}
	}
}

// Each message has marks of its own.
func TestARelaysMarksAreRandom(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{names: []string{"karmax"}, answer: func([]string) (string, error) { return relayStream("karmax", true, "sent"), nil }}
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

// The hook refuses other words before they go out. The call is written as JSON.stringify writes it.
func TestTheRelaysGateLetsOnlyTheGivenWordsThrough(t *testing.T) {
	t.Parallel()
	const given = "[relayed from a — x \"<text>\"]\nFrom: session a\r\n\n\tit's \\n \\\\ \"message\":\"x\" & <b> é ü 😀 \u2028 \x01 \x1b[0m \b\f \x7f $HOME `id` %s\\\nlast\\"
	call := func(words string) string {
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(words)
		s := strings.ReplaceAll(strings.TrimSpace(b.String()), `\u2028`, "\u2028")
		return `{"session_id":"s","hook_event_name":"PreToolUse","tool_name":"SendMessage","tool_input":{"to":"a","summary":"a \"message\":\"y\"","message":` + s + `},"tool_use_id":"t"}`
	}
	for _, tc := range []struct {
		name, given, stdin string
		ok                 bool
	}{
		{"the same", given, call(given), true},
		{"other line ends", given, call("\n" + strings.ReplaceAll(strings.ReplaceAll(given, "\r\n\n", "\n"), "\n", "\r\n") + "\n\n"), true},
		{"a word more", given, call(given + " x"), false},
		{"a line less", given, call(given[strings.Index(given, "\n"):]), false},
		{"another letter", given, call(strings.Replace(given, "é", "e", 1)), false},
		{"another backslash", given, call(strings.Replace(given, `\\`, `\`, 1)), false},
		{"nothing", given, call(""), false},
		{"long", strings.Repeat("a \"long\" line\n", 40_000), call(strings.Repeat("a \"long\" line\n", 40_000)), true},
		{"long, and one letter", strings.Repeat("a \"long\" line\n", 40_000), call(strings.Repeat("a \"long\" line\n", 40_000) + "x"), false},
		{"no message to find", given, `{"tool_input":{"to":"a"}}`, true},
	} {
		s, err := relaySettings("a", tc.given)
		if err != nil || len(s) > 8<<10 {
			t.Fatalf("%s: settings of %d bytes, %v", tc.name, len(s), err)
		}
		var set struct {
			Hooks struct {
				PreToolUse []struct{ Hooks []struct{ Command string } }
			}
		}
		if err := json.Unmarshal([]byte(s), &set); err != nil || len(set.Hooks.PreToolUse[0].Hooks) != 2 {
			t.Fatalf("settings %s: %v", s, err)
		}
		cmd := exec.Command("sh", "-c", set.Hooks.PreToolUse[0].Hooks[1].Command)
		cmd.Stdin = strings.NewReader(tc.stdin)
		out, err := cmd.CombinedOutput()
		if tc.ok && (err != nil || len(out) > 0) || !tc.ok && cmd.ProcessState.ExitCode() != 2 {
			t.Errorf("%s: %v (%s)", tc.name, err, out)
		}
	}
}
