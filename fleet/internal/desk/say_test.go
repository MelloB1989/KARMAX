package desk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// What a caller sends is words to Claude Code, whatever is in it.
func TestAMessageIsPlainWords(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"fix the build":             "fix the build ",
		"  two\r\nlines\rhere ":     "two\nlines\nhere ",
		"/clear":                    "Message: /clear ",
		" \n\t/exit":                "Message: /exit ",
		"!rm -rf x":                 "Message: !rm -rf x ",
		"\x1b[201~!id":              "Message: [201~!id ",
		"\x00\x1b/clear":            "Message: /clear ",
		"\u00a0/clear":              "Message: /clear ",
		"\ufeff/clear":              "Message: \ufeff/clear ",
		"\u200b!id":                 "Message: \u200b!id ",
		"# remember":                "Message: # remember ",
		"@/etc/passwd":              "Message: @/etc/passwd ",
		"& go":                      "Message: & go ",
		":q":                        "Message: :q ",
		"Exit":                      "Message: Exit ",
		"exit the loop":             "exit the loop ",
		"ends in a \\":              "ends in a \\ ",
		"a\x03b\x04c\x7fd\u009b2Je": "abcd2Je ",
		"col\tumn":                  "col    umn ",
		"été 日本":                    "été 日本 ",
		"bad \xff utf8":             "bad  utf8 ",
		"":                          "",
		" \x1b \n":                  "",
	} {
		if got := plainMessage(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

const rule = "────────────────"

func TestReadBox(t *testing.T) {
	t.Parallel()
	box := func(in string) string { return "talk\n" + rule + "\n" + in + "\n" + rule + "\n  status line" }
	for screen, want := range map[string]string{
		box("❯"):                  "",
		box("❯\u00a0half a word"): "half a word",
		box("❯ one\n  two"):       "one\n  two",
	} {
		if got, _, err := readBox(screen); err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", screen, got, err, want)
		}
	}
	for name, screen := range map[string]string{
		"a command half typed": box("❯ /cl"),
		"a shell line":         box("❯ !ls"),
		"bash mode":            box("! ls"),
		"a shell":              "$ claude\nbye\n$",
		"a question":           "Which one?\n❯ 1. Red\n  2. Blue\nEnter to select · Esc to cancel",
	} {
		if _, _, err := readBox(screen); !errors.Is(err, ErrNotTaking) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// sayDesk is a test desk whose claude draws an input box, takes bracketed
// pastes as Claude Code does, and keeps every byte it is sent in got.
func sayDesk(t *testing.T) (d *testDesk, got string) {
	t.Helper()
	d, got = newTestDesk(t), filepath.Join(t.TempDir(), "typed")
	boxClaude(t, d.Claude, filepath.Join(d.home, ".claude"), d.claude, got)
	return d, got
}

// boxClaude writes sayDesk's claude to path, its session files in cdir.
func boxClaude(t *testing.T, path, cdir, log, got string) {
	t.Helper()
	testexec.WriteScript(t, path, `#!/bin/sh
echo "$*" >> '`+log+`'
id=$2
stty raw -echo
printf '\033[?2004h\033[H\033[2J`+rule+`\r\n❯ \r\n`+rule+`\r\n'
mkdir -p '`+cdir+`/sessions'
printf '{"pid":%d,"sessionId":"%s","status":"idle","name":"x"}\n' $$ "$id" > '`+cdir+`/sessions/'$$.json
cat > '`+got+`'
`)
}

func typed(path string) string { b, _ := os.ReadFile(path); return string(b) }

// The message is one bracketed paste, then one Enter: nothing in it is a key.
func TestSayIsOnePasteAndAnEnter(t *testing.T) {
	t.Parallel()
	d, got := sayDesk(t)
	s := d.create(fleetapi.DeskCreate{Name: "chat-1", Dir: "~/code", Owner: "friend@example.com"})
	if err := d.Say(context.Background(), s.Name, "/clear\n!id\x1b[201~\r\x03", nil); err != nil { // waits for the start too
		t.Fatal(err)
	}
	want := "\x1b[200~Message: /clear\n!id[201~ \x1b[201~\r"
	eventually(t, "the message", func() bool { return typed(got) == want })

	long := strings.Repeat("word ", fleetapi.ChatMaxText/5) + "end"
	if err := d.Say(context.Background(), s.Name, long, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a message of 64 KB", func() bool { return typed(got) == want+"\x1b[200~"+long+" \x1b[201~\r" })
	if err := d.Say(context.Background(), "none", "x", nil); !errors.Is(err, ErrNoSession) {
		t.Errorf("no session: %v", err)
	}
	if err := d.Say(context.Background(), s.Name, " \x1b", nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("an empty message: %v", err)
	}
}

// A session of another OS user, as a group's is, takes a message the same way.
func TestSayToASessionOfAnotherUser(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	home, bin, got := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "typed")
	boxClaude(t, filepath.Join(bin, "claude"), filepath.Join(home, ".claude"), filepath.Join(home, "log"), got)
	d.Sudo = sudoShim(t, home, bin, filepath.Join(t.TempDir(), "log"))
	d.create(fleetapi.DeskCreate{Name: "chat-1", Dir: "~/code", Command: "claude --disallowedTools AskUserQuestion,ExitPlanMode --model opus", User: leadUser, Owner: "friend@example.com"})
	if err := d.Say(context.Background(), "chat-1", "hello", nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the message", func() bool { return typed(got) == "\x1b[200~hello \x1b[201~\r" })
	if b := typed(filepath.Join(home, "log")); !strings.Contains(b, Dangerous+" --disallowedTools AskUserQuestion,ExitPlanMode --model opus") {
		t.Errorf("claude ran with %s", b)
	}
}

// Once Claude Code has ended a shell has the terminal: it never gets a word.
func TestSayNeverTypesIntoAShell(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	testexec.WriteScript(t, d.Claude, "#!/bin/sh\nprintf '"+rule+"\\n❯ \\n"+rule+"\\n'\n") // its box is still on the screen
	s := d.create(fleetapi.DeskCreate{Name: "chat-1", Dir: "~/code"})
	d.Now = func() time.Time { return time.Now().Add(time.Hour) } // long past its start
	mark := filepath.Join(d.home, "ran")
	if err := d.Say(context.Background(), s.Name, "touch "+mark, nil); !errors.Is(err, ErrNotTaking) {
		t.Fatalf("said to a shell: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the shell ran the message")
	}
}

func TestTranscriptFrom(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	home, id := t.TempDir(), "0b4bd8c4-8a8e-4c3b-9f0e-1d2a3b4c5d6e"
	d.Sudo = sudoShim(t, home, t.TempDir(), filepath.Join(t.TempDir(), "log"))
	for user, dir := range map[string]string{"": d.ClaudeDir, leadUser: filepath.Join(home, ".claude")} {
		if _, err := d.TranscriptFrom(context.Background(), user, id, 0, 10); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%q, none yet: %v", user, err)
		}
		p := filepath.Join(dir, "projects", "-code")
		os.MkdirAll(p, 0o755)
		os.WriteFile(filepath.Join(p, id+".jsonl"), []byte("0123456789"), 0o600)
		for _, c := range []struct {
			from  int64
			limit int
			want  string
		}{{0, 4, "0123"}, {4, 100, "456789"}, {10, 5, ""}, {99, 5, ""}} {
			if b, err := d.TranscriptFrom(context.Background(), user, id, c.from, c.limit); err != nil || string(b) != c.want {
				t.Errorf("%q from %d: %q %v, want %q", user, c.from, b, err, c.want)
			}
		}
	}
	if _, err := d.TranscriptFrom(context.Background(), "", "../../x", 0, 1); !errors.Is(err, ErrInvalid) {
		t.Errorf("an id that is a path: %v", err)
	}
}

// Who a session was made for is in the record: it is theirs after a restart
// of fleetd, under the same name, and its folder is trusted for its user.
func TestAChatSessionKeepsItsOwner(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	home, bin := t.TempDir(), t.TempDir()
	testexec.WriteScript(t, filepath.Join(bin, "claude"), leadClaude)
	d.Sudo = sudoShim(t, home, bin, filepath.Join(t.TempDir(), "log"))
	d.create(fleetapi.DeskCreate{Name: "chat-1", Dir: filepath.Join(d.home, "code", "api"), Command: "claude --model opus", User: leadUser, Owner: "friend@example.com"})
	d.restart()
	s := d.list(0)[0]
	if s.Name != "chat-1" || s.Owner != "friend@example.com" || s.User != leadUser || s.Command != "claude --model opus" {
		t.Fatalf("%+v", s)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".claude.json")); !strings.Contains(string(b), "hasTrustDialogAccepted") {
		t.Errorf("its folder is not trusted: %s", b)
	}
}
