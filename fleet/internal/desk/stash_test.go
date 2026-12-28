package desk

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

func init() { stashAfter = 2 * time.Second }

// TestFakeStash is no test but a Claude Code whose box has ctrl+s, as the real
// one of 2.1.356 has it: words are put away, over others that were; an empty
// box gets them back; a message that is sent gives them back too. Files next
// to FAKE_STASH make it miss the next Enter (.misses), know no ctrl+s (.old),
// keep the words when a message is sent (.keeps), or ask after one (.asks).
func TestFakeStash(t *testing.T) {
	got := os.Getenv("FAKE_STASH")
	if got == "" {
		t.Skip("the fake claude's, not a test")
	}
	is := func(f string) bool { _, err := os.Stat(got + f); return err == nil }
	box, away, note, pastes := "", "", "", 0
	in := bufio.NewReader(os.Stdin)
	for {
		fmt.Print("\x1b[?2004h\x1b[H\x1b[2J" + strings.Repeat(" ", 40) + note + "\r\n" + rule + "\r\n❯ " + strings.ReplaceAll(box, "\n", "\r\n  ") + "\r\n" + rule + "\r\n")
		r, _, err := in.ReadRune()
		if err != nil {
			return
		}
		switch r {
		case '\x1b':
			in.ReadString('~')
			p, _ := in.ReadString('\x1b')
			in.ReadString('~')
			p = strings.ReplaceAll(strings.TrimSuffix(p, "\x1b"), "\r", "\n")
			if n := strings.Count(p, "\n"); n > 2 {
				pastes++
				p = fmt.Sprintf("[Pasted text #%d +%d lines]", pastes, n)
			}
			box += p
		case '\x13':
			switch {
			case is(".old"):
			case box != "":
				box, away, note = "", box, stashNote
			case away != "":
				box, away, note = away, "", ""
			}
		case '\x15':
			box = ""
		case '\r':
			if box == "" || os.Remove(got+".misses") == nil {
				break
			}
			f, _ := os.OpenFile(got, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			fmt.Fprintf(f, "%q\n", box)
			f.Close()
			if box = ""; away != "" && !is(".keeps") {
				box, away, note = away, "", "draft restored"
			}
			for is(".asks") {
				fmt.Print("\x1b[H\x1b[2JDo you want to proceed?\r\n❯ 1. Yes\r\n  2. No\r\n\r\nEsc to cancel\r\n")
				time.Sleep(50 * time.Millisecond)
			}
		default:
			box += string(r)
		}
	}
}

// stashDesk is a desk with a session chat-1 of a TestFakeStash, which writes what it was sent to the file got.
func stashDesk(t *testing.T) (d *testDesk, got string, keys func(...string)) {
	t.Helper()
	d, got = newTestDesk(t), filepath.Join(t.TempDir(), "sent")
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cdir := filepath.Join(d.home, ".claude")
	testexec.WriteScript(t, d.Claude, `#!/bin/sh
stty raw -echo
mkdir -p '`+cdir+`/sessions'
printf '{"pid":%d,"sessionId":"%s","status":"idle","name":"x"}\n' $$ "$2" > '`+cdir+`/sessions/'$$.json
FAKE_STASH='`+got+`' '`+bin+`' -test.run '^TestFakeStash$'
`)
	d.create(fleetapi.DeskCreate{Name: "chat-1", Dir: "~/code"})
	d.boxIs(t, "")
	return d, got, func(k ...string) { d.tmux(append([]string{"send-keys", "-t", "=chat-1:"}, k...)...) }
}

func touchFile(t *testing.T, f string) {
	t.Helper()
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// taking waits until the session takes a message, and says after how long.
func (d *testDesk) taking(t *testing.T, limit time.Duration) (time.Duration, bool) {
	t.Helper()
	for start := time.Now(); time.Since(start) < limit; time.Sleep(100 * time.Millisecond) {
		if why, err := d.Taking(context.Background(), "chat-1"); err != nil {
			t.Fatal(err)
		} else if why == "" {
			return time.Since(start), true
		} else if why != fleetapi.WhyBox {
			t.Fatalf("it waits for %q", why)
		}
	}
	return limit, false
}

// Words that somebody left in the box make room for a message, and are there again after it, for a second one too.
func TestLeftWordsMakeRoom(t *testing.T) {
	t.Parallel()
	for name, x := range map[string]struct {
		keys  []string
		draft string
		file  string
	}{
		"typed":                              {[]string{"-l", "words of a person"}, "words of a person", ""},
		"beginning as the message":           {[]string{"-l", "hello, and more"}, "hello, and more", ""},
		"the beginning of the message":       {[]string{"-l", "hel"}, "hel", ".misses"},
		"a paste":                            {[]string{"-l", "\x1b[200~a\rb\rc\rd\x1b[201~"}, "[Pasted text #1 +3 lines]", ""},
		"the message's Enter is missed":      {[]string{"-l", "words of a person"}, "words of a person", ".misses"},
		"Claude Code does not bring it back": {[]string{"-l", "words of a person"}, "words of a person", ".keeps"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, got, keys := stashDesk(t)
			keys(x.keys...)
			d.boxIs(t, x.draft)
			if err := d.Say(context.Background(), "chat-1", "hello", nil); !errors.Is(err, errTyping) {
				t.Fatalf("at once: %v", err)
			}
			if x.file != "" {
				touchFile(t, got+x.file)
			}
			if after, ok := d.taking(t, 10*time.Second); !ok || after < stashAfter-time.Second {
				t.Fatalf("after %s: %v", after, ok)
			}
			d.boxIs(t, x.draft) // a look changes nothing
			for i, text := range []string{"hello", "1\n2\n3\n4"} {
				if err := d.Say(context.Background(), "chat-1", text, nil); err != nil {
					t.Fatalf("%d: %v", i, err)
				}
				d.boxIs(t, x.draft)
			}
			if in, _ := os.ReadFile(got); strings.Count(string(in), "\n") != 2 || !strings.HasPrefix(string(in), "\"hello \"\n\"[Pasted text #") {
				t.Errorf("sent: %s", in)
			}
			if m := d.stash(context.Background(), "chat-1"); m != "" {
				t.Errorf("still marked: %q", m)
			}
		})
	}
}

// On a doubt they stay, and the message waits.
func TestLeftWordsStay(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(t *testing.T, d *testDesk, got string, keys func(...string)){
		"they change": func(t *testing.T, d *testDesk, _ string, keys func(...string)) {
			keys("-l", "words")
			stop := make(chan struct{})
			done := make(chan struct{})
			go func() {
				defer close(done)
				for {
					select {
					case <-stop:
						return
					case <-time.After(700 * time.Millisecond):
						keys("-l", "x")
					}
				}
			}()
			t.Cleanup(func() { close(stop); <-done })
		},
		"others are put away already": func(_ *testing.T, _ *testDesk, _ string, keys func(...string)) {
			keys("-l", "first words")
			keys("C-s")
			keys("-l", "second words")
		},
		"they may be fleetd's": func(t *testing.T, d *testDesk, _ string, keys func(...string)) {
			keys("-l", "words")
			if err := d.setMarks(context.Background(), "chat-1", markOf("other words"), ""); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, got, keys := stashDesk(t)
			prepare(t, d, got, keys)
			if after, ok := d.taking(t, 3*stashAfter); ok {
				t.Errorf("it takes a message after %s", after)
			}
			if err := d.Say(context.Background(), "chat-1", "hello", nil); !errors.Is(err, ErrNotTaking) {
				t.Errorf("%v", err)
			}
			if in, _ := os.ReadFile(got); len(in) != 0 {
				t.Errorf("sent: %s", in)
			}
		})
	}
	t.Run("a Claude Code without ctrl+s", func(t *testing.T) {
		t.Parallel()
		d, got, keys := stashDesk(t)
		touchFile(t, got+".old")
		keys("-l", "words")
		if _, ok := d.taking(t, 10*time.Second); !ok {
			t.Fatal("not tried")
		}
		if err := d.Say(context.Background(), "chat-1", "hello", nil); !errors.Is(err, errTyping) {
			t.Errorf("%v", err)
		}
		d.boxIs(t, "words")
		if why, err := d.Taking(context.Background(), "chat-1"); why != fleetapi.WhyBox || err != nil || d.stash(context.Background(), "chat-1") != "" {
			t.Errorf("%q, %v: tried again at once, or marked", why, err)
		}
	})
}

// fleetd is stopped at any point after the words were put away: the next one brings them back, and a message that stands there first goes.
func TestLeftWordsAfterARestart(t *testing.T) {
	t.Parallel()
	for name, x := range map[string]struct {
		then func(t *testing.T, d *testDesk, got string, keys func(...string))
		away bool // for as long as it is so
	}{
		"right after they were put away": {func(*testing.T, *testDesk, string, func(...string)) {}, false},
		"with the message pasted": {func(t *testing.T, d *testDesk, _ string, keys func(...string)) {
			if err := d.setMarks(context.Background(), "chat-1", markOf(plainMessage("hello")), ""); err != nil {
				t.Fatal(err)
			}
			keys("-l", "hello")
			d.boxIs(t, "hello")
		}, true},
		"after its Enter": {func(t *testing.T, d *testDesk, _ string, keys func(...string)) {
			keys("-l", "hello")
			keys("Enter")
			d.boxIs(t, "words of a person")
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			d, got, keys := stashDesk(t)
			keys("-l", "words of a person")
			d.boxIs(t, "words of a person")
			d.taking(t, 10*time.Second)
			if !d.aside(ctx, "chat-1", "words of a person", "hello") {
				t.Fatal("not put away")
			}
			x.then(t, d, got, keys)
			d.restart()
			next := d.Manager
			next.allBack(ctx)
			if x.away {
				if next.stash(ctx, "chat-1") == "" {
					t.Error("forgotten, and still put away")
				}
				if typed, err := next.Typed(ctx, "chat-1", "hello"); typed != TypedStands || err != nil {
					t.Errorf("%v, %v", typed, err)
				}
				if err := next.Enter(ctx, "chat-1", "hello", nil); err != nil {
					t.Error(err)
				}
				next.allBack(ctx)
			}
			d.boxIs(t, "words of a person")
			if m := next.stash(ctx, "chat-1"); m != "" {
				t.Errorf("still marked: %q", m)
			}
		})
	}
}

// A message that cannot be sent after all, or that was taken out, leaves the words as they were.
func TestLeftWordsWhenTheMessageDoesNotGo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d, got, keys := stashDesk(t)
	keys("-l", "words of a person")
	d.taking(t, 10*time.Second)
	if err := d.Say(ctx, "chat-1", "hello", func() error { return errors.New("no right") }); err == nil {
		t.Error("said")
	}
	d.boxIs(t, "words of a person")
	if !d.aside(ctx, "chat-1", "words of a person", "hello") {
		t.Fatal("not put away")
	}
	if err := d.setMarks(ctx, "chat-1", markOf(plainMessage("hello")), ""); err != nil {
		t.Fatal(err)
	}
	keys("-l", "hello")
	d.boxIs(t, "hello")
	if err := d.TakeOut(ctx, "chat-1", "hello", nil); err != nil {
		t.Error(err)
	}
	d.boxIs(t, "words of a person")
	if in, _ := os.ReadFile(got); len(in) != 0 {
		t.Errorf("sent: %s", in)
	}
}

// Claude Code asks something right after the message: it was sent, and the words are back once that is answered.
func TestLeftWordsUnderADialog(t *testing.T) {
	t.Parallel()
	for _, next := range []bool{false, true} { // the next message comes before Run looks
		t.Run(fmt.Sprint(next), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			d, got, keys := stashDesk(t)
			keys("-l", "words of a person")
			d.taking(t, 10*time.Second)
			for _, f := range []string{".keeps", ".asks"} {
				touchFile(t, got+f)
			}
			if err := d.Say(ctx, "chat-1", "hello", nil); !errors.Is(err, ErrUnsure) { // the fake has no transcript
				t.Error(err)
			}
			if d.stash(ctx, "chat-1") == "" {
				t.Error("forgotten under the dialog")
			}
			os.Remove(got + ".asks")
			eventually(t, "the box", func() bool { _, _, err := d.inputBox(ctx, "chat-1"); return err == nil })
			if next {
				if err := d.Say(ctx, "chat-1", "another", nil); !errors.Is(err, errTyping) { // of the first it is not known yet
					t.Error(err)
				}
				d.boxIs(t, "words of a person")
				if err := d.setMarks(ctx, "chat-1", "", ""); err != nil {
					t.Fatal(err)
				}
				if err := d.Say(ctx, "chat-1", "another", nil); err != nil {
					t.Error(err)
				}
				if in, _ := os.ReadFile(got); string(in) != "\"hello \"\n\"another \"\n" {
					t.Errorf("sent: %s", in)
				}
			} else {
				d.allBack(ctx)
			}
			d.boxIs(t, "words of a person")
			if typed, err := d.Typed(ctx, "chat-1", "hello"); typed == TypedStands || err != nil {
				t.Errorf("%v, %v", typed, err)
			}
		})
	}
}

// Claude Code ends while it has the words: that is noted once, over a restart of fleetd too, and never with the words.
func TestLeftWordsLost(t *testing.T) {
	t.Parallel()
	for name, x := range map[string]struct {
		end  func(t *testing.T, d *testDesk)
		lost int
	}{
		"its session closes": {func(_ *testing.T, d *testDesk) { d.tmux("kill-session", "-t", "=chat-1") }, 1},
		"a shell is left": {func(t *testing.T, d *testDesk) {
			pid := d.record("chat-1").Aside.PID
			if pid == 0 {
				t.Fatal("its process is not known")
			}
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			eventually(t, "it is gone", func() bool { _, ok := procStart(pid); return !ok })
		}, 1},
		"the machine starts again": {func(_ *testing.T, d *testDesk) {
			d.tmux("kill-server")
			d.boot = "boot-2"
		}, 1},
		"somebody ends it": {func(t *testing.T, d *testDesk) {
			if err := d.End(context.Background(), "chat-1"); err != nil {
				t.Fatal(err)
			}
		}, 0},
		"it goes on": {func(*testing.T, *testDesk) {}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			d, _, keys := stashDesk(t)
			keys("-l", "words of a person")
			d.boxIs(t, "words of a person")
			d.taking(t, 10*time.Second)
			if !d.aside(ctx, "chat-1", "words of a person", "hello") {
				t.Fatal("not put away")
			}
			x.end(t, d)
			for range 2 {
				d.restart()
				if err := d.Sync(ctx); err != nil {
					t.Fatal(err)
				}
				l := d.LostWords()
				if len(l) != x.lost || x.lost > 0 && l[0].Session.Name != "chat-1" {
					t.Fatalf("%+v", l)
				}
			}
			if b, _ := os.ReadFile(d.State); strings.Contains(string(b), "words of a person") {
				t.Error("the desk's file has the words")
			}
			for _, l := range d.LostWords() {
				d.ToldLost(l)
			}
			d.restart()
			if l := d.LostWords(); len(l) != 0 {
				t.Errorf("told, and still there: %+v", l)
			}
		})
	}
}
