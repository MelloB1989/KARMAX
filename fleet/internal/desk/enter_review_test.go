package desk

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// standsIn is a box that holds box, after a Say of text that failed.
func standsIn(t *testing.T, text, box string) (*Manager, func() string) {
	t.Helper()
	d, keys, _ := BoxDesk(t)
	ctx := context.Background()
	eventually(t, "an empty box", func() bool { why, err := d.Taking(ctx, "lead-shop"); return err == nil && why == "" })
	if _, err := d.tmux(ctx, "set-option", "-p", "-t", "=lead-shop:", "@fleet_typed", fmt.Sprintf("%x", sha256.Sum256([]byte(plainMessage(text))))); err != nil {
		t.Fatal(err)
	}
	keys("-l", box)
	has := func() string { b, _, _ := d.inputBox(ctx, "lead-shop"); return b }
	eventually(t, "the box as it is to be", func() bool { return loose(has()) == loose(box) })
	return d, has
}

// The message was taken out at the terminal, and somebody pasted something long there: that is not a short message's
// placeholder, and nobody asked for it to be sent.
func TestReviewEnterOnAnotherPaste(t *testing.T) {
	t.Parallel()
	const theirs = "[Pasted text #3 +12 lines]"
	d, box := standsIn(t, "deploy it now", theirs)
	err := d.Enter(context.Background(), "lead-shop", "deploy it now", func() error { return nil })
	if !errors.Is(err, ErrNotTaking) || box() != theirs {
		t.Errorf("%v; the box has %q: somebody else's paste was sent", err, box())
	}
}

// A message of many short lines of which the box shows the last: Typed says that it stands, so Enter has to be able to
// send it, or the two disagree for as long as it stands.
func TestReviewEnterOnAPartShown(t *testing.T) {
	t.Parallel()
	var lines []string
	for n := range 12 {
		lines = append(lines, fmt.Sprintf("%d. step", n+1))
	}
	text, part := strings.Join(lines, "\n"), strings.Join(lines[6:], "\n")
	d, box := standsIn(t, text, part)
	ctx := context.Background()
	if typed, err := d.Typed(ctx, "lead-shop", text); err != nil || typed != TypedStands {
		t.Fatal(typed, err)
	}
	if err := d.Enter(ctx, "lead-shop", text, func() error { return nil }); err != nil && !errors.Is(err, ErrUnsure) || box() != "" { // the transcript has only the part that this box held
		typed, _ := d.Typed(ctx, "lead-shop", text)
		t.Errorf("%v; Typed still says stands: %v", err, typed == TypedStands)
	}
}
