package agentchat

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
)

func TestASecretIsKnownInOtherSpellings(t *testing.T) {
	t.Parallel()
	k := forms(secret)
	for _, s := range []string{secret, url.QueryEscape(secret), hex.EncodeToString([]byte(secret)),
		base64.StdEncoding.EncodeToString([]byte(secret)), base64.StdEncoding.EncodeToString([]byte("ada:" + secret + "\n")),
		base64.URLEncoding.EncodeToString([]byte("token " + secret + " and more"))} {
		if !k.in("a "+s+" b") || strings.Contains(k.clean(s), secret[5:15]) {
			t.Errorf("%q is not known", s)
		}
	}
	if k.in("lent-made-up") || k.safe("nothing of it") != 13 {
		t.Error("other text is taken for it")
	}
	if n := keys(nil).safe("abc"); n != 3 {
		t.Errorf("with nothing lent %d", n)
	}
}

// inFiles are the files below a folder that have a text in them.
func inFiles(t *testing.T, dir, text string) (out []string) {
	t.Helper()
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), text) {
				out = append(out, p)
			}
		}
		return nil
	})
	return out
}

// The scripts of a session and of a command, and mcp.sh, with a claude that speaks to it as the real one does.
func TestAContainersCommandsAndSessions(t *testing.T) {
	t.Parallel()
	h, bin := newBox(t, `
cat <&3 > /dev/null; cat > /dev/null
while [ $# -gt 0 ]; do case $1 in --mcp-config) conf=$2 ;; --session-id) new=$2 ;; esac; shift; done
s=$(printf %s "$conf" | jq -r '.mcpServers.fleet.args[0]'); l=$(printf %s "$conf" | jq -r '.mcpServers.fleet.args[1]')
{ echo '{"jsonrpc":"2.0","id":"probe","method":"server/discover"}'
  echo '{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}'
  echo '{"jsonrpc":"2.0","method":"notifications/initialized"}'
  echo '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
  echo '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"say","arguments":{"args":["$(id)","b"]}}}'
} | sh "$s" "$l" > "$HOME/said"
env > "$HOME/env"
mkdir -p "$HOME/.claude/projects/p"; cp "$HOME/said" "$HOME/.claude/projects/p/$new.jsonl"
jq -sc '{is_error: false, result: (map(select(.id == 2))[0].result.content[0].text)}' "$HOME/said"
`, "CLAUDE_CODE_OAUTH_TOKEN=LOGIN-made-up", "GH_TOKEN=the-agents-own-made-up")
	// The program of the command, where root's programs are: it says what it is given.
	script(t, bin, "teller", `echo "args $* token $LENT own ${GH_TOKEN:-none}${CLAUDE_CODE_OAUTH_TOKEN:-}"; echo err >&2; tr '\0' ' ' < /proc/$PPID/cmdline > "$HOME/../teller-saw" 2>/dev/null; exit 3`+"\n")
	ctx := t.Context()
	p := custom.Profile{Lend: []string{"s"}, Commands: map[string]custom.Command{"say": {Run: []string{"teller", "x y"}, Secret: map[string]string{"LENT": "s"}, Args: ".*"}}}
	turn := Turn{Chat: "agent-1", UID: 200001, ID: "5-1", Session: "s1", Tools: namesOf(p), Prompt: "hi", Files: "sum"}
	if err := h.Restore(ctx, turn.Chat, "s0", 1, strings.NewReader("x")); !errors.Is(err, ErrUnready) {
		t.Fatalf("a session before its files: %v", err)
	}
	files := laid(t, "sum")
	files.Truncate(files.Len())
	list, _ := commandFiles(p)
	if err := errors.Join(oneFile(files, "mcp.sh", mcp), oneFile(files, "commands.json", list)); err != nil {
		t.Fatal(err)
	}
	if err := h.Prepare(ctx, turn.Chat, turn.UID, files); err != nil {
		t.Fatal(err)
	}
	if err := h.Start(ctx, turn); err != nil {
		t.Fatal(err)
	}
	var c Call
	for end := time.Now().Add(20 * time.Second); c.ID == "" && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		var err error
		if c, err = h.Call(ctx, turn.Chat); err != nil {
			t.Fatal(err)
		}
	}
	if c.Name != "say" || len(c.Args) != 2 || c.Args[0] != "$(id)" {
		t.Fatalf("asked %+v", c)
	}
	out, err := h.Command(ctx, turn.Chat, turn.ID, map[string][]byte{"LENT": []byte(secret)}, append([]string{"teller", "x y"}, c.Args...))
	if err != nil || out.Code != "3" || out.Text != "args x y $(id) b token "+secret+" own none\nerr\n" {
		t.Fatalf("ran: %+v %v", out, err)
	}
	if err := h.Answer(ctx, turn.Chat, c.ID, forms(secret).clean(out.Text)); err != nil {
		t.Fatal(err)
	}
	var s Seen
	for end := time.Now().Add(20 * time.Second); s.State != "done" && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if s, err = h.Look(ctx, turn.Chat, turn.ID); err != nil {
			t.Fatal(err)
		}
	}
	if want := "args x y $(id) b token " + blanked + " own none\nerr\n"; s.Text != want {
		t.Errorf("the model was told %+v, want %q", s, want)
	}
	if in := inFiles(t, h.Base, secret); len(in) > 0 {
		t.Errorf("the secret is in %q", in)
	}
	if left, _ := filepath.Glob("/tmp/fleet-call.*"); len(left) > 0 {
		for _, l := range left {
			if in := inFiles(t, l, secret); len(in) > 0 {
				t.Errorf("the secret is in %q", in)
			}
		}
	}

	// Its session comes out, and goes in elsewhere under the name Claude Code looks for.
	b, err := h.Session(ctx, turn.Chat, "s1")
	if err != nil || !strings.Contains(string(b), `"id":2`) {
		t.Fatalf("session %q %v", b, err)
	}
	if err := h.Restore(ctx, turn.Chat, "s2", int64(len(b)), strings.NewReader(string(b))); err != nil {
		t.Fatal(err)
	}
	at, _ := filepath.EvalSymlinks(filepath.Join(h.Base, turn.Chat, "cwd"))
	slug := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, at)
	home := filepath.Join(h.Base, turn.Chat, "home")
	if got, err := os.ReadFile(filepath.Join(home, ".claude", "projects", slug, "s2.jsonl")); err != nil || string(got) != string(b) {
		t.Errorf("put back: %v", err)
	}
	if err := h.Restore(ctx, turn.Chat, "s3", int64(len(b))+1, strings.NewReader(string(b))); err == nil {
		t.Error("half a session was put back")
	}
	// A link in its place is not followed, and one with a key of the agent's own stays.
	os.Symlink("/etc/passwd", filepath.Join(home, ".claude", "projects", "p", "link.jsonl"))
	os.WriteFile(filepath.Join(home, ".claude", "projects", "p", "leak.jsonl"), []byte("it is LOGIN-made-up"), 0o600)
	for _, n := range []string{"link", "leak", "none"} {
		if b, err := h.Session(ctx, turn.Chat, n); err == nil || len(b) > 0 {
			t.Errorf("%s: %q", n, b)
		}
	}
}

func TestACommandIsBounded(t *testing.T) {
	t.Parallel()
	h, bin := newBox(t, "exit 0\n")
	script(t, bin, "much", "head -c 200000 /dev/zero | tr '\\0' x\n")
	if err := h.Prepare(t.Context(), "agent-1", 200001, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	out, err := h.Command(t.Context(), "agent-1", "1-1", nil, []string{"much"})
	if err != nil || !out.Cut || len(out.Text) != maxOutput {
		t.Errorf("%d bytes, cut %v, %v", len(out.Text), out.Cut, err)
	}
	if out, err = h.Command(t.Context(), "agent-1", "1-1", nil, []string{"no-such-program"}); err != nil || out.Code == "0" {
		t.Errorf("no program: %+v %v", out, err)
	}
	slow := strings.Replace(commandScript, `secs="$4"`, `secs=1`, 1)
	began := time.Now()
	b, err := h.sh(t.Context(), nil, slow, "agent-1", "1-1", "60", "100", "sleep", "30")
	if err != nil || trimmed(b) != "124" || time.Since(began) > 15*time.Second {
		t.Errorf("a slow one: %q %v after %v", b, err, time.Since(began))
	}
}

// What is lent is in the environment of the program and of nothing that starts it.
func TestALentSecretIsInOneEnvironment(t *testing.T) {
	t.Parallel()
	h, bin := newBox(t, "exit 0\n")
	seen := t.TempDir()
	for _, n := range []string{"timeout", "base64"} { // each says what it was started with
		real, err := exec.LookPath(n)
		if err != nil {
			t.Fatal(err)
		}
		script(t, bin, n, `tr '\0' '\n' < /proc/$$/environ > "`+seen+`/`+n+`.$$"; exec `+real+` "$@"`+"\n")
	}
	script(t, bin, "teller", `p=$$; while [ "$p" -gt 1 ]; do
  p=$(sed 's/.*) . //; s/ .*//' "/proc/$p/stat"); [ "$p" -gt 1 ] || break
  tr '\0' '\n' 2>/dev/null < "/proc/$p/environ" > "`+seen+`/above.$p"
done
printf '%s|%s|%s|' "$ONE" "$TWO" "$(pwd)"; [ "$(pwd)" = "$HOME" ] && cat; echo "${n-}${v-}${all-}"`+"\n")
	if err := h.Prepare(t.Context(), "agent-1", 200001, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	one, two := secret+" $(id) 'q' \"r\" \\", secret+"\nof two lines"
	out, err := h.Command(t.Context(), "agent-1", "1-1", map[string][]byte{"ONE": []byte(one), "TWO": []byte(two)}, []string{"teller"})
	if err != nil || out.Code != "0" || !strings.HasPrefix(out.Text, one+"|"+two+"|/tmp/fleet-call.") || !strings.HasSuffix(out.Text, "|\n") {
		t.Fatalf("ran: %+v %v", out, err)
	}
	for _, n := range []string{"timeout.*", "base64.*", "above.*"} {
		if l, _ := filepath.Glob(filepath.Join(seen, n)); len(l) == 0 {
			t.Errorf("%s was not looked at", n)
		}
	}
	if in := inFiles(t, seen, secret); len(in) > 0 {
		t.Errorf("it is in the environment of %q", in)
	}
}

func TestTheScriptsAreScripts(t *testing.T) {
	t.Parallel()
	for n, s := range map[string]string{"mcp": mcp, "guard": guard, "session": sessionScript, "restore": restoreScript, "call": callScript, "answer": answerScript, "command": commandScript} {
		c := exec.Command("sh", "-n")
		c.Stdin = strings.NewReader(s)
		if out, err := c.CombinedOutput(); err != nil {
			t.Errorf("%s: %s", n, out)
		}
	}
}
