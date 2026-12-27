package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stringified is a SendMessage as Claude Code gives it to a hook, written by a real JSON.stringify.
func stringified(t *testing.T, words string) []byte {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node here")
	}
	cmd := exec.Command(node, "-e", `const w=require("fs").readFileSync(0,"utf8");
process.stdout.write(JSON.stringify({session_id:"s",cwd:"/w",hook_event_name:"PreToolUse",tool_name:"SendMessage",
tool_input:{to:"a",summary:'say "message":"no"',message:w,type:"message",recipient:"a",content:w},tool_use_id:"t"}))`)
	cmd.Stdin = strings.NewReader(words)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func gateOf(t *testing.T, message string) string {
	t.Helper()
	s, err := relaySettings("a", message)
	if err != nil {
		t.Fatal(err)
	}
	var set struct {
		Hooks struct {
			PreToolUse []struct{ Hooks []struct{ Command string } }
		}
	}
	if err := json.Unmarshal([]byte(s), &set); err != nil {
		t.Fatal(err)
	}
	return set.Hooks.PreToolUse[0].Hooks[1].Command
}

// Every honest message passes the hook, in each shell there is, and soon.
func TestReview3HonestWordsPassTheGate(t *testing.T) {
	t.Parallel()
	all := func(from, to rune) string {
		var b strings.Builder
		for r := from; r <= to; r++ {
			if r < 0xD800 || r > 0xDFFF {
				b.WriteRune(r)
			}
		}
		return b.String()
	}
	tools := ""
	if bb, err := exec.LookPath("busybox"); err == nil {
		tools = t.TempDir()
		for _, tool := range []string{"grep", "sed", "tr", "sha256sum"} {
			if err := os.Symlink(bb, filepath.Join(tools, tool)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, text := range map[string]string{
		"plain":            "done",
		"empty":            "",
		"a leading slash":  "/compact now",
		"only a backslash": `\`,
		"many backslashes": strings.Repeat(`\`, 4001) + "\n" + strings.Repeat(`\`, 4000),
		"escapes as text":  `\n \r \\n \\\n \u0001 \" "\n" \x01 C:\new\report`,
		"ends in a quote":  "he said \"yes\"",
		"ends in \\n text": `echo a\n`,
		"line ends":        "a\r\nb\rc\n\n\nd\n\r\n",
		"only line ends":   "\n\r\n\n",
		"shell":            "`id` $(id) $HOME %s %% %n ' '' ; | & > < * ? ~ !",
		"json":             `{"message":"x","to":"b","tool_input":{"message":"y\"z"}}`,
		"emoji":            "👩‍👩‍👧‍👦 🇮🇳 ❤️ 👍🏽 é नमस्ते 한국어 עברית",
		"all below U+3000": all(1, 0x2FFF),
		"60 KB":            strings.Repeat("a \"q\" \\ é 😀 line\n", 3000),
		"1 MB":             strings.Repeat("a \"q\" \\ é 😀 line\n", 45000),
	} {
		message := "[relayed from b — reply with: fleetctl tell b \"<text>\"]\n" + text
		gate, call := gateOf(t, message), stringified(t, message)
		for _, sh := range [][]string{{"dash"}, {"bash"}, {"bash", "--posix"}, {"busybox", "sh"}, {"busybox tools", "sh"}} {
			path := os.Getenv("PATH")
			if sh[0] == "busybox tools" { // as in an Alpine container: its grep, sed, tr and sha256sum too
				sh, path = []string{"sh"}, tools
			}
			if _, err := exec.LookPath(sh[0]); err != nil || path == "" {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			cmd := exec.CommandContext(ctx, sh[0], append(sh[1:], "-c", gate)...)
			cmd.Env = append(os.Environ(), "PATH="+path)
			cmd.Stdin = bytes.NewReader(call)
			at := time.Now()
			out, err := cmd.CombinedOutput()
			cancel()
			if err != nil || len(out) > 0 {
				t.Errorf("%s, %s: %v (%s)", name, sh, err, clip(string(out), 200))
			}
			if d := time.Since(at); d > 10*time.Second {
				t.Errorf("%s, %s: took %s", name, sh, d)
			}
		}
		if !sameWords(message, message) {
			t.Errorf("%s: not the same as itself", name)
		}
	}
}

// Without a sha256sum the hook lets a call pass, whatever it says.
func TestReview3AHostWithoutSha256sumLetsAMessagePass(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("/bin/sh", "-c", gateOf(t, "hi"))
	cmd.Env = []string{"PATH=" + t.TempDir()}
	cmd.Stdin = strings.NewReader(`{"tool_input":{"to":"a","message":"hi"}}`)
	if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
		t.Errorf("%v (%s)", err, out)
	}
}

// The right words arrived; that the model then said something more does not undo it, and sending all again doubles it.
func TestReview3TheRightWordsArrivedOnce(t *testing.T) {
	t.Parallel()
	n := 0
	second := strings.NewReplacer(`"id":"t`, `"id":"u`, `"tool_use_id":"t`, `"tool_use_id":"u`)
	r := &fakeRunner{names: []string{"karmax"}, answer: func([]string) (string, error) {
		n++
		return relaySaid("karmax", "@given", true) + "\n" + second.Replace(relaySaid("karmax", "Sent.", true)), nil
	}}
	if err := newAgent(r).Relay(context.Background(), "karmax", "agent-03", "hi"); err != nil || n != 1 {
		t.Errorf("%d relays, %v", n, fmt.Sprint(err))
	}
}
