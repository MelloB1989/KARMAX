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
	TypedStands              // it stands in the input box, not sent: Enter sends it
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

// errNotThere is a text that does not stand in the input box any more: sent there, or taken out.
var errNotThere = fmt.Errorf("%w: the message does not stand in its input box any more", ErrNotTaking)

// stands says that text, pasted by an earlier try with mark, stands in session name's input box alone.
func (m *Manager) stands(ctx context.Context, name, mark, text string) (bool, error) {
	typed, err := m.tmux(ctx, "show-options", "-pqv", "-t", "="+name+":", "@fleet_typed")
	if err != nil {
		return false, fmt.Errorf("tmux: %w", err)
	}
	if strings.TrimSpace(string(typed)) != mark {
		return false, nil
	}
	box, _, err := m.inputBox(ctx, name)
	return err == nil && isOf(box, text), err
}

// wholeOf is isOf for a text that Enter is to be pressed on: a box that shows
// a few letters of it may hold what somebody types there after it was sent.
// Only a text taller than the box is shown in part.
func wholeOf(box, text string) bool {
	b, t := loose(box), loose(text)
	return b == t || isOf(box, text) && (pasteAlone.MatchString(b) || strings.Count(strings.TrimSpace(box), "\n") >= tallBox && len(b) >= tallText)
}

const (
	tallBox  = 4
	tallText = 100
)

// Enter sends text that stands in session name's input box since a Say that
// failed (TypedStands): it presses Enter on it, and never pastes anything. may
// is as Say's. ErrNotTaking says that Enter was not pressed, or did nothing:
// the text is not there, not alone, or a dialog is up; Typed and the
// transcript say what became of it.
func (m *Manager) Enter(ctx context.Context, name, text string, may func() error) (err error) {
	text = plainMessage(text)
	leave, err := m.saying.enter(ctx, name)
	if err != nil {
		return err
	}
	defer leave()
	if _, err := m.takes(ctx, name); err != nil {
		return err
	}
	mark := fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
	if stood, err := m.stands(ctx, name, mark, text); err != nil {
		return err
	} else if !stood {
		return errNotThere
	}
	if may != nil {
		if err := may(); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sayAct)
	defer cancel()
	drop, unsend := m.saidBy(ctx, name, text), m.sends(text)
	defer func() {
		if err != nil {
			drop()
			unsend()
		}
	}()
	pressed := false
	for range sayTries {
		box, from, err := m.inputBox(ctx, name)
		switch {
		case pressed && (err != nil || !holdsText(box, text)): // sent: its turn may ask something already
			_, _ = m.tmux(ctx, "set-option", "-p", "-u", "-t", "="+name+":", "@fleet_typed")
			m.touch()
			return nil
		case err != nil:
			return err
		case !isOf(box, text) && besides(box, text):
			return errTyping
		case !wholeOf(box, text):
			return errNotThere
		}
		// Only while the screen is still the one that was just read, with the text in it.
		out, err := m.runIn(ctx, from, append([]string{"/bin/sh", "-c", pressScript, "sh", "=" + name + ":", "", m.Tmux}, m.tmuxArgs()...))
		if err != nil {
			return fmt.Errorf("tmux: %w", err)
		}
		if strings.TrimSpace(string(out)) == "moved" {
			continue
		}
		pressed = true
		if err := pause(ctx, saySettle); err != nil {
			return err
		}
	}
	if box, _, err := m.inputBox(ctx, name); pressed && (err != nil || !holdsText(box, text)) {
		_, _ = m.tmux(ctx, "set-option", "-p", "-u", "-t", "="+name+":", "@fleet_typed")
		m.touch()
		return nil
	}
	return fmt.Errorf("%w: the text stands in its input box, not sent", ErrNotTaking)
}
