package desk

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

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

// leftDesk is a desk whose claude, in session chat-1, has an input box that
// takes a paste, C-u and Enter as Claude Code's; what was sent is in got, a
// line each. While refuse is there, tmux refuses Enter.
func leftDesk(t *testing.T) (d *testDesk, got, refuse string) {
	t.Helper()
	d, got, refuse = newTestDesk(t), filepath.Join(t.TempDir(), "sent"), filepath.Join(t.TempDir(), "refuse")
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cdir := filepath.Join(d.home, ".claude")
	testexec.WriteScript(t, d.Claude, `#!/bin/sh
stty raw -echo
mkdir -p '`+cdir+`/sessions'
printf '{"pid":%d,"sessionId":"%s","status":"idle","name":"x"}\n' $$ "$2" > '`+cdir+`/sessions/'$$.json
FAKE_BOX='`+got+`' '`+bin+`' -test.run '^TestFakeBox$'
`)
	tmux := filepath.Join(t.TempDir(), "tmux")
	testexec.WriteScript(t, tmux, `#!/bin/sh
for a; do :; done
[ "$a" != Enter ] || [ ! -e '`+refuse+`' ] || { echo "client is read-only" >&2; exit 1; }
exec tmux "$@"
`)
	d.create(fleetapi.DeskCreate{Name: "chat-1", Dir: "~/code"})
	d.Manager.Tmux = tmux
	d.boxIs(t, "")
	return d, got, refuse
}

// TestFakeBox is no test: it is leftDesk's claude.
func TestFakeBox(t *testing.T) {
	got := os.Getenv("FAKE_BOX")
	if got == "" {
		t.Skip("the fake claude's, not a test")
	}
	in, text, paste := bufio.NewReader(os.Stdin), "", ""
	rows := func() (out []string) { // wrapped at a space, 60 wide
		for _, l := range strings.Split(text, "\n") {
			for len(l) > 60 {
				i := strings.LastIndex(l[:61], " ")
				out, l = append(out, l[:i]), l[i+1:]
			}
			out = append(out, l)
		}
		return out
	}
	for {
		shown := strings.Join(rows(), "\r\n  ")
		if paste != "" {
			shown = paste
		}
		fmt.Print("\x1b[?2004h\x1b[H\x1b[2J" + rule + "\r\n❯ " + shown + "\r\n" + rule + "\r\n")
		c, _, err := in.ReadRune()
		if err != nil {
			return
		}
		switch c {
		case '\x1b':
			in.ReadString('~')
			p, _ := in.ReadString('\x1b')
			in.ReadString('~')
			text += strings.ReplaceAll(strings.TrimSuffix(p, "\x1b"), "\r", "\n")
			if n := strings.Count(text, "\n"); n > 2 {
				paste = fmt.Sprintf("[Pasted text #1 +%d lines]", n)
			}
		case '\r':
			f, _ := os.OpenFile(got, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			fmt.Fprintf(f, "%q\n", text)
			f.Close()
			text, paste = "", ""
		case 0x15:
			r := rows()
			if text = strings.TrimSuffix(text, r[len(r)-1]); r[len(r)-1] == "" || paste == "" && strings.HasSuffix(text, " ") {
				text = text[:max(0, len(text)-1)]
			}
			if paste != "" {
				text, paste = "", ""
			}
		default:
			text += string(c)
		}
	}
}

func (d *testDesk) boxIs(t *testing.T, want string) {
	t.Helper()
	last := ""
	defer func() {
		if t.Failed() {
			t.Logf("the box holds %q", last)
		}
	}()
	eventually(t, "the box as it should be", func() bool {
		box, _, err := d.inputBox(context.Background(), "chat-1")
		last = box
		return err == nil && loose(box) == loose(want)
	})
}

// left has text stand in the box as after a paste whose Enter was refused, by a fleetd that wrote mark.
func (d *testDesk) left(t *testing.T, text, mark string) {
	t.Helper()
	ctx := context.Background()
	if err := d.loadBuffer(ctx, "left", text); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Manager.tmux(ctx, "paste-buffer", "-d", "-p", "-r", "-b", "left", "-t", "=chat-1:"); err != nil {
		t.Fatal(err)
	}
	if mark != "" {
		if _, err := d.Manager.tmux(ctx, "set-option", "-p", "-t", "=chat-1:", "@fleet_typed", mark); err != nil {
			t.Fatal(err)
		}
	}
}

const aLongLine = "[ram] could you look at why the build of the shop takes that long since the last change, and say what you would do about it "

// A message whose Enter is refused is out of the box again: the next goes alone.
func TestWordsThatDidNotGoAreTakenOut(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"hello", aLongLine, "From: Ram <ram@example.com>\n\nHi, there", "one\ntwo\nthree\nfour\nfive"} {
		d, got, refuse := leftDesk(t)
		if err := os.WriteFile(refuse, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := d.Say(context.Background(), "chat-1", text, nil); err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Fatalf("a refused Enter: %v", err)
		}
		d.boxIs(t, "")
		os.Remove(refuse)
		if err := d.Say(context.Background(), "chat-1", "Hi", nil); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the next alone", func() bool { return typed(got) == "\"Hi \"\n" })
	}
}

// What an earlier fleetd left in the box is taken out by the next message, and never sent.
func TestWordsLeftEarlierMakeWay(t *testing.T) {
	t.Parallel()
	head := "From: Ram <ram@example.com>\n\nHi, there "
	for name, c := range map[string][2]string{
		"now": {aLongLine, markOf(loose(aLongLine))}, "before": {aLongLine, markOf(aLongLine)}, "before, with its head": {head, markOf(head)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, got, _ := leftDesk(t)
			d.left(t, c[0], c[1])
			d.boxIs(t, c[0])
			if err := d.Say(context.Background(), "chat-1", "Hi", nil); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the next alone", func() bool { return typed(got) == "\"Hi \"\n" })
		})
	}
}

// Words that somebody typed, or may have, stay as they are.
func TestAPersonsWordsStay(t *testing.T) {
	t.Parallel()
	long := "one\ntwo\nthree\nfour\nfive "
	for name, c := range map[string]struct{ text, mark, more, box string }{
		"no mark":            {"fix the", "", "", "fix the"},
		"another mark":       {"fix the", markOf(loose("hello")), "", "fix the"},
		"more than was left": {"hello ", markOf("hello"), "you", "hello you"},
		"a part of it":       {"hel", markOf("hello"), "", "hel"},
		"a paste":            {long, markOf(loose(long)), "", "[Pasted text #1 +4 lines]"},
		"a writer is there":  {"hello ", markOf("hello"), "", "hello"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, got, _ := leftDesk(t)
			if name == "a writer is there" {
				cmd := exec.Command("tmux", d.tmuxArgs("attach", "-t", "=chat-1")...)
				cmd.Env = append(d.env(), "TERM=xterm-256color")
				tty, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 50, Cols: 200})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { tty.Close(); cmd.Process.Kill(); cmd.Wait() })
				go io.Copy(io.Discard, tty)
				eventually(t, "a writer", func() bool { return d.writers(context.Background(), "chat-1") })
			}
			d.left(t, c.text, c.mark)
			if c.more != "" {
				if _, err := d.Manager.tmux(context.Background(), "send-keys", "-t", "=chat-1:", "-l", c.more); err != nil {
					t.Fatal(err)
				}
			}
			d.boxIs(t, c.box)
			if err := d.Say(context.Background(), "chat-1", "Hi", nil); !errors.Is(err, errTyping) {
				t.Errorf("said over it: %v", err)
			}
			d.boxIs(t, c.box)
			if typed(got) != "" {
				t.Errorf("sent %s", typed(got))
			}
		})
	}
}

// A tmux that does not answer leaves open whether a session runs.
func TestASessionUnseenIsSaidSo(t *testing.T) {
	t.Parallel()
	d, _, _ := leftDesk(t)
	if s := d.list(0)[0]; !s.Running || s.Unseen {
		t.Fatalf("%+v", s)
	}
	real := d.Manager.Tmux
	d.Manager.Tmux = filepath.Join(t.TempDir(), "tmux")
	testexec.WriteScript(t, d.Manager.Tmux, "#!/bin/sh\necho 'something is wrong' >&2; exit 1\n")
	l, err := d.List(context.Background(), 0)
	if err != nil || len(l.Sessions) != 1 || !l.Sessions[0].Unseen {
		t.Errorf("%+v %v", l, err)
	}
	d.Manager.Tmux = real
	if s := d.list(0)[0]; !s.Running || s.Unseen {
		t.Errorf("%+v", s)
	}
}
