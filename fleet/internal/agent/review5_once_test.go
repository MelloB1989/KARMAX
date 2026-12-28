package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// One slip of the model over the note of a file does not lose the message: it is tried once more, as a short one is.
func TestReview5AMessageInAFileIsTriedOnceMoreToo(t *testing.T) {
	t.Parallel()
	for name, slip := range map[string]func() (string, error){
		"it answers in its own words": func() (string, error) { return saysItsOwn, nil },
		"it miscopies the path":       func() (string, error) { return relayRefused("karmax", "nearly the same"), nil },
	} {
		for how, tc := range map[string]struct {
			ctx  context.Context
			text string
		}{
			"short":                   {context.Background(), "a short one"},
			"long":                    {context.Background(), strings.Repeat("a long line\n", 3000)},
			"short, after a slow one": {AsFile(context.Background()), "a short one"},
		} {
			n := 0
			r := &fakeRunner{names: []string{"karmax"}, answer: func([]string) (string, error) {
				if n++; n == 1 {
					return slip()
				}
				return relaySaid("karmax", "@given", true), nil
			}}
			a := newAgent(r)
			a.RelayDir = t.TempDir()
			if err := a.Relay(tc.ctx, "karmax", "agent-03", tc.text); err != nil {
				t.Errorf("%s, %s: given up after %d try: %v (lost: %v)", name, how, n, err, errors.Is(err, ErrOtherWords))
			}
		}
	}
}
