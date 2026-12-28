package desk

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// Taking is why session name takes no message now, one of fleetapi's Why...,
// and "" when Say would type one in. It types nothing. An error is one that a
// wait does not mend by itself: ErrNoSession, or tmux's.
func (m *Manager) Taking(ctx context.Context, name string) (why string, err error) {
	starting, err := m.takes(ctx, name)
	switch {
	case errors.Is(err, ErrNotTaking) && starting:
		return fleetapi.WhyStarting, nil
	case errors.Is(err, ErrNotTaking):
		if screen, e := m.screen(ctx, name); e == nil && reconcile.Blocking(screen) != "" {
			return fleetapi.WhyAsks, nil
		}
		return fleetapi.WhyScreen, nil
	case err != nil:
		return "", err
	}
	box, _, err := m.inputBox(ctx, name)
	switch {
	case errors.Is(err, ErrNotTaking):
		return fleetapi.WhyScreen, nil
	case err != nil:
		return "", err
	case box != "":
		return fleetapi.WhyBox, nil
	}
	return "", nil
}

// Typed is what became of a text that Say was giving to a session when it
// failed, or when fleetd stopped.
type Typed int

const (
	TypedNot    Typed = iota // it was not pasted; or it is in, when Say did not say that it failed
	TypedStands              // it stands in the input box, not sent: Say with the same text only presses Enter
	TypedGone                // it was pasted, or right before that, and the box does not hold it: it was sent, or somebody took it out
)

// Typed says what became of text in session name. ErrNotTaking when the box cannot be seen now, so that it is not known.
func (m *Manager) Typed(ctx context.Context, name, text string) (Typed, error) {
	text = plainMessage(text)
	mark, err := m.tmux(ctx, "show-options", "-pqv", "-t", "="+name+":", "@fleet_typed")
	if err != nil {
		return 0, fmt.Errorf("tmux: %w", err)
	}
	if strings.TrimSpace(string(mark)) != fmt.Sprintf("%x", sha256.Sum256([]byte(text))) {
		return TypedNot, nil
	}
	box, _, err := m.inputBox(ctx, name)
	switch {
	case err != nil:
		return 0, err
	case box != "" && (isOf(box, text) || besides(box, text)):
		return TypedStands, nil
	}
	return TypedGone, nil
}
