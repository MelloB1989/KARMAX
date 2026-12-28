package desk

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Enter sends the message that stands in the box, and nothing else that may stand there. It never pastes.
func TestEnter(t *testing.T) {
	t.Parallel()
	const text = "deploy it now"
	for name, k := range map[string]struct {
		box  string
		sent bool
	}{
		"it stands there":                  {text, true},
		"the box is empty":                 {"", false},
		"words beside it":                  {text + " or not", false},
		"it went, and somebody types next": {"d", false},
		"other words":                      {"what I was about to say", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, keys, screen := BoxDesk(t)
			ctx := context.Background()
			eventually(t, "an empty box", func() bool { why, err := d.Taking(ctx, "lead-shop"); return err == nil && why == "" })
			if _, err := d.tmux(ctx, "set-option", "-p", "-t", "=lead-shop:", "@fleet_typed", fmt.Sprintf("%x", sha256.Sum256([]byte(plainMessage(text))))); err != nil {
				t.Fatal(err)
			}
			if k.box != "" {
				keys("-l", k.box)
			}
			box := func() string { b, _, _ := d.inputBox(ctx, "lead-shop"); return b }
			eventually(t, "the box as it is to be", func() bool { return box() == k.box })
			asked := 0
			err := d.Enter(ctx, "lead-shop", text, func() error { asked++; return nil })
			if k.sent {
				if err != nil || asked != 1 || box() != "" {
					t.Errorf("%v, asked %d times, the box has %q", err, asked, box())
				}
				return
			}
			time.Sleep(200 * time.Millisecond)
			if !errors.Is(err, ErrNotTaking) || box() != k.box || k.box == "" && strings.Contains(screen(), text) {
				t.Errorf("%v; the box has %q, want %q\n%s", err, box(), k.box, screen())
			}
		})
	}
}
