package desk

import (
	"context"
	"errors"
	"testing"
)

// Guards: what TakeOut must leave alone although it looks much like the message.
func TestReviewTakeOutLeavesWhatIsNotTheMessage(t *testing.T) {
	t.Parallel()
	const text = "1\n2\n3\n4\n5"
	for name, k := range map[string]struct{ box, mark, paste string }{
		"another's paste of as many lines": {"[Pasted text #2 +4 lines]", markOf(plainMessage(text)), loose("[Pasted text #1 +4 lines]")},
		"the same words, not marked":       {"hello", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			said := text
			if k.mark == "" {
				said = k.box
			}
			d, box := standsIn(t, said, k.box)
			ctx := context.Background()
			if err := d.setMarks(ctx, "lead-shop", k.mark, k.paste); err != nil {
				t.Fatal(err)
			}
			err := d.TakeOut(ctx, "lead-shop", said, func() error { return nil })
			if !errors.Is(err, ErrNotTaking) || box() != k.box {
				t.Errorf("%v; the box has %q", err, box())
			}
		})
	}
}
