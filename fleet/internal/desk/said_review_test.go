package desk

import (
	"context"
	"os"
	"testing"
)

// Say must not call a message sent while it still stands in the input box:
// nobody would tell its writer that it never went in.
func saidOrStands(t *testing.T, text string, files ...string) {
	t.Helper()
	ctx := context.Background()
	d, got, _ := leftDesk(t)
	for _, f := range files {
		if err := os.WriteFile(got+f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := d.Say(ctx, "chat-1", text, nil)
	for _, f := range files {
		os.Remove(got + f)
	}
	if err != nil {
		return // whoever asked for it looks what became of it
	}
	is := false
	for range 30 { // the screen is drawn again
		if is = typed(got) != ""; is {
			break
		}
		if box, _, e := d.inputBox(ctx, "chat-1"); e == nil && box != "" {
			mark, _ := d.marks(ctx, "chat-1")
			t.Fatalf("said to be sent, and it stands in the box, marked %q: %q", mark, box)
		}
		_ = pause(ctx, askEvery)
	}
	if !is {
		t.Error("said to be sent, and it is nowhere")
	}
}

// The first Enter is not taken, and a dialog of the turn before comes up over the text.
func TestReviewADialogOverAnUnsentMessage(t *testing.T) {
	t.Parallel()
	saidOrStands(t, "hello there", ".misses", ".asks")
}

// The first Enter is not taken, and the first 30 letters are broken over two lines of the box.
func TestReviewAWrappedStartIsStillTheMessage(t *testing.T) {
	t.Parallel()
	saidOrStands(t, "これは 長い 文章 です から 最初 の 行 に 全部 は 入り ません ので 折り返され ます", ".misses")
}

// The control: an Enter that is not taken is pressed again.
func TestReviewAMissedEnterIsPressedAgain(t *testing.T) {
	t.Parallel()
	saidOrStands(t, "hello there", ".misses")
}

// A signed message in a narrow terminal, such as a phone's: its first line is broken within 30 letters.
func TestReviewASignedMessageInANarrowBox(t *testing.T) {
	text := "From: Ada Example <ada@example.com> (operator, app)\nplease look at the build"
	box := "From: Ada Example\n  <ada@example.com> (operator,\n  app)\n  please look at the build"
	if !isOf(box, text) || !holdsText(box, text) {
		t.Errorf("of the text %v, holds it %v", isOf(box, text), holdsText(box, text))
	}
}
