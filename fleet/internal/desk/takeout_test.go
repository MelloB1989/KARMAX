package desk

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// TakeOut empties the box of the message that was left there, and of nothing else; nothing is sent.
func TestTakeOut(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("many words to be read ", 25) + "end"
	for name, k := range map[string]struct {
		text  string
		box   string // as it shows
		small bool
		then  func(t *testing.T, d *testDesk)
		out   bool
	}{
		"a line":        {text: "hello", box: "hello", out: true},
		"several lines": {text: "one\ntwo\nthree", box: "one\ntwo\nthree", out: true},
		"a paste":       {text: "1\n2\n3\n4\n5", box: "[Pasted text #1 +4 lines]", out: true},
		"words beside it": {text: "hello", box: "hello", then: func(t *testing.T, d *testDesk) {
			d.tmux("send-keys", "-t", "=chat-1:", "-l", " there")
			d.boxIs(t, "hello there")
		}},
		"other words": {text: "hello", box: "hello", then: func(t *testing.T, d *testDesk) {
			d.tmux("send-keys", "-t", "=chat-1:", "C-u")
			d.boxIs(t, "")
			d.tmux("send-keys", "-t", "=chat-1:", "-l", "mine")
			d.boxIs(t, "mine")
		}},
		"it is gone":         {text: "hello", box: "hello", then: func(t *testing.T, d *testDesk) { d.tmux("send-keys", "-t", "=chat-1:", "C-u"); d.boxIs(t, "") }},
		"somebody is there":  {text: "hello", box: "hello", then: func(t *testing.T, d *testDesk) { d.writer(t) }},
		"only its end shows": {text: long, small: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			d, got, _ := leftDesk(t)
			if k.small {
				if err := os.WriteFile(got+".small", nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// Pasted, and fleetd was stopped before its Enter.
			if err := d.loadBuffer(ctx, "left", k.text); err != nil {
				t.Fatal(err)
			}
			d.tmux("paste-buffer", "-d", "-p", "-r", "-b", "left", "-t", "=chat-1:")
			if k.box != "" {
				d.boxIs(t, k.box)
			} else {
				eventually(t, "its end", func() bool { b, _, _ := d.inputBox(ctx, "chat-1"); _, _, _, is := scrolled(b); return is })
			}
			paste := ""
			if strings.HasPrefix(k.box, "[Pasted") {
				paste = loose(k.box)
			}
			if err := d.setMarks(ctx, "chat-1", markOf(plainMessage(k.text)), paste); err != nil {
				t.Fatal(err)
			}
			if k.then != nil {
				k.then(t, d)
			}
			before, _, _ := d.inputBox(ctx, "chat-1")
			asked := 0
			err := d.TakeOut(ctx, "chat-1", k.text, func() error { asked++; return nil })
			after, _, _ := d.inputBox(ctx, "chat-1")
			if k.out && (err != nil || asked != 1 || after != "") {
				t.Errorf("%v, asked %d times; the box has %q", err, asked, after)
			}
			if !k.out && (!errors.Is(err, ErrNotTaking) || asked != 0 || after != before) {
				t.Errorf("%v, asked %d times; the box had %q and has %q", err, asked, before, after)
			}
			if mark, _ := d.marks(ctx, "chat-1"); k.out && mark != "" {
				t.Error("its mark is left")
			}
			if s := typed(got); s != "" {
				t.Errorf("sent: %s", s)
			}
		})
	}
	// Who may not does not.
	d, _, _ := leftDesk(t)
	d.tmux("send-keys", "-t", "=chat-1:", "-l", "hello")
	d.boxIs(t, "hello")
	if err := d.setMarks(context.Background(), "chat-1", markOf(plainMessage("hello")), ""); err != nil {
		t.Fatal(err)
	}
	no := errors.New("no")
	if err := d.TakeOut(context.Background(), "chat-1", "hello", func() error { return no }); !errors.Is(err, no) {
		t.Error(err)
	}
	d.boxIs(t, "hello")
}

// CanTakeOut says what TakeOut would, and touches nothing.
func TestCanTakeOut(t *testing.T) {
	t.Parallel()
	for name, k := range map[string]struct {
		box  string
		want error
	}{
		"whole and alone":      {"deploy it now", nil},
		"with words beside it": {"deploy it now please", ErrPartShown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, box := standsIn(t, "deploy it now", k.box)
			for range 2 {
				if err := d.CanTakeOut(context.Background(), "lead-shop", "deploy it now"); !errors.Is(err, k.want) || (err == nil) != (k.want == nil) {
					t.Errorf("%v, want %v", err, k.want)
				}
			}
			if box() != k.box {
				t.Errorf("the box has %q", box())
			}
		})
	}
}
