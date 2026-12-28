package desk

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

const (
	stashShow = 2 * time.Second
	stashNote = "draft stashed"
)

func touchFile(t *testing.T, f string) {
	t.Helper()
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestFakeStashReview is no test but a Claude Code whose box has ctrl+s, and
// Up and Down for what was sent before, as 2.1.356 was seen to do it. What it
// has of a person's words, wherever, is in the file .has next to
// FAKE_STASH_REVIEW. Other files there make it show another note (.note), send
// the box at a ctrl+s, as a keybindings.json can (.sends), hang once at a
// ctrl+s (.hangs), or take an Enter and send nothing, as a hook can (.drops).
func TestFakeStashReview(t *testing.T) {
	got := os.Getenv("FAKE_STASH_REVIEW")
	if got == "" {
		t.Skip("the fake claude's, not a test")
	}
	is := func(f string) bool { _, err := os.Stat(got + f); return err == nil }
	box, away, note, pastes := "", "", "", 0
	sent, old, draft := []string{"sent before"}, false, "" // old: the box shows what was sent before, and draft is what stood there
	send := func() {
		f, _ := os.OpenFile(got, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if !is(".drops") {
			fmt.Fprintf(f, "%q\n", box)
		}
		f.Close()
		sent, old, draft = append(sent, box), false, ""
		if box = ""; away != "" {
			box, away, note = away, "", "draft restored"
		}
	}
	in := bufio.NewReader(os.Stdin)
	for {
		top, bottom, lines := rule, rule, strings.Split(box, "\n")
		if old {
			top = "─── History 1/1 " + rule
		}
		if len(lines) > 6 { // the cursor is in the first rows
			bottom = fmt.Sprintf("─── ↓ %d more ", len(lines)-6) + rule
			lines = lines[:6]
		}
		os.WriteFile(got+".has", []byte(box+"|"+away+"|"+draft), 0o600)
		fmt.Print("\x1b[?2004h\x1b[H\x1b[2J" + strings.Repeat(" ", 40) + note + "\r\n" + top + "\r\n❯ " + strings.Join(lines, "\r\n  ") + "\r\n" + bottom + "\r\n")
		r, _, err := in.ReadRune()
		if err != nil {
			return
		}
		switch r {
		case '\x1b':
			in.ReadRune()
			switch k, _, _ := in.ReadRune(); k {
			case 'A':
				if !old {
					old, draft, box = true, box, sent[len(sent)-1]
				}
			case 'B':
				if old {
					old, box, draft = false, draft, ""
				}
			default:
				in.ReadString('~')
				p, _ := in.ReadString('\x1b')
				in.ReadString('~')
				p = strings.ReplaceAll(strings.TrimSuffix(p, "\x1b"), "\r", "\n")
				if n := strings.Count(p, "\n"); n > 2 {
					pastes++
					p = fmt.Sprintf("[Pasted text #%d +%d lines]", pastes, n)
				}
				box += p
			}
		case '\x13':
			if os.Remove(got+".hangs") == nil {
				time.Sleep(stashShow + 2*time.Second)
			}
			switch {
			case is(".sends"):
				send()
			case box != "":
				box, away, note = "", box, stashNote
				if is(".note") {
					note = "put away"
				}
			case away != "":
				box, away, note = away, "", ""
			}
		case '\n':
			box += "\n"
		case '\x15':
			box = ""
		case '\r':
			if box != "" {
				send()
			}
		default:
			box += string(r)
		}
	}
}

func reviewDesk(t *testing.T) (d *testDesk, got string, keys func(...string)) {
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
FAKE_STASH_REVIEW='`+got+`' '`+bin+`' -test.run '^TestFakeStashReview$'
`)
	d.create(fleetapi.DeskCreate{Name: "chat-1", Dir: "~/code"})
	d.boxIs(t, "")
	return d, got, func(k ...string) { d.tmux(append([]string{"send-keys", "-t", "=chat-1:"}, k...)...) }
}

const theirs = "words of a person"

// has fails the test when Claude Code has a person's words nowhere any more.
func has(t *testing.T, got, words string) {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	if b, _ := os.ReadFile(got + ".has"); !strings.Contains(string(b), words) {
		t.Errorf("%q is lost: box, put away and draft are %q", words, b)
	}
}

func sentWithout(t *testing.T, got, words string) {
	t.Helper()
	if b, _ := os.ReadFile(got); strings.Contains(string(b), words) {
		t.Errorf("a person's words were sent: %s", b)
	}
}

// A person put a long paste away by hand. It comes back with our message, which must not be taken for unsent.
func TestReviewAPasteThatAPersonPutAwayIsNotSent(t *testing.T) {
	t.Parallel()
	d, got, keys := reviewDesk(t)
	d.tmux("set-buffer", "-b", "p", "1\n2\n3\n4\n5\n6")
	d.tmux("paste-buffer", "-d", "-p", "-r", "-b", "p", "-t", "=chat-1:")
	d.boxIs(t, "[Pasted text #1 +5 lines]")
	keys("C-s")
	d.boxIs(t, "")
	err := d.Say(context.Background(), "chat-1", "hello", nil)
	t.Logf("Say: %v", err)
	sentWithout(t, got, "Pasted text")
}

// Enter emptied the box, and no transcript has the message: that is not known to be sent.
func TestReviewSentIsWhatTheTranscriptHas(t *testing.T) {
	t.Parallel()
	d, got, keys := reviewDesk(t)
	touchFile(t, got+".drops")
	keys("-l", theirs)
	d.boxIs(t, theirs)
	keys("C-s") // here a person puts them away
	d.boxIs(t, "")
	if err := d.Say(context.Background(), "chat-1", "hello", nil); !errors.Is(err, ErrUnsure) {
		t.Errorf("Say: %v, and nothing was sent", err)
	}
	has(t, got, theirs)
}

// fleetd stops after it pasted a long message, before it noted how that shows.
func TestReviewALongMessageStandsAfterARestart(t *testing.T) {
	t.Parallel()
	ctx, long := context.Background(), "1\n2\n3\n4\n5"
	d, got, keys := reviewDesk(t)
	keys("-l", theirs)
	d.boxIs(t, theirs)
	keys("C-s") // here a person puts them away
	d.boxIs(t, "")
	if err := d.setMarks(ctx, "chat-1", markOf(plainMessage(long)), ""); err != nil {
		t.Fatal(err)
	}
	d.tmux("set-buffer", "-b", "p", plainMessage(long))
	d.tmux("paste-buffer", "-d", "-p", "-r", "-b", "p", "-t", "=chat-1:")
	d.boxIs(t, "[Pasted text #1 +4 lines]")
	d.restart()
	if typed, err := d.Typed(ctx, "chat-1", long); typed != TypedStands || err != nil {
		t.Errorf("it stands in the box, and Typed says %v, %v", typed, err)
	}
	has(t, got, theirs)
}
