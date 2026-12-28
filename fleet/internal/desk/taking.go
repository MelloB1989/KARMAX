package desk

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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
	case box != "" && !m.mayAside(ctx, name, box):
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
	if strings.TrimSpace(string(mark)) != markOf(text) {
		return TypedNot, nil
	}
	_, paste := m.marks(ctx, name)
	box, _, err := m.inputBox(ctx, name)
	switch {
	case err != nil:
		return 0, err
	case m.isBack(ctx, name, box):
		return TypedGone, nil
	case wholeOf(box, text, paste) || beside(box, text, paste):
		return TypedStands, nil
	}
	return TypedGone, nil
}

// ErrDoubt, an ErrNotTaking too, is a text that Enter does not send: something
// may stand beside it in the input box, or it is not to be told apart there.
var ErrDoubt = fmt.Errorf("%w: it is not sure that the message stands alone in its input box", ErrNotTaking)

// errNotThere is a text that does not stand in the input box any more: sent there, or taken out.
var errNotThere = fmt.Errorf("%w: the message does not stand in its input box any more", ErrNotTaking)

// stands says that text, pasted by an earlier try with mark, stands in session name's input box alone.
func (m *Manager) stands(ctx context.Context, name, mark, text string) (bool, error) {
	if typed, _ := m.marks(ctx, name); typed != mark {
		return false, nil
	}
	box, _, err := m.inputBox(ctx, name)
	return err == nil && m.standsIn(ctx, name, box, text), err
}

// wholeOf says that a box holds text and nothing else, so that Enter may be
// pressed on it: the words, the end of a text taller than the box, or the very
// placeholder, paste, that Claude Code showed for this one.
func wholeOf(box, text, paste string) bool {
	if hidden, cols, shown, is := scrolled(box); is {
		return endsIn(text, shown, hidden, cols)
	}
	b := loose(box)
	return b != "" && (b == loose(text) || b == paste || strings.Count(box, "\n") >= leastRows-1 && isEnd(text, b))
}

// standsIn is the one rule for a message that stands in the box, for Typed, Enter and Say.
func (m *Manager) standsIn(ctx context.Context, name, box, text string) bool {
	_, paste := m.marks(ctx, name)
	return wholeOf(box, text, paste)
}

// beside says that text stands in the box with something else, or may: Enter does not send that.
// fleetd may have been stopped before it noted the placeholder paste of a long one: any may be it then.
func beside(box, text, paste string) bool {
	_, _, _, is := scrolled(box)
	return is || strings.Contains(loose(box), loose(text)) || paste != "" && strings.Contains(loose(box), paste) || paste == "" && isLong(text) && aPaste.MatchString(box)
}

// Enter sends text that stands in session name's input box since a Say that
// failed (TypedStands): it presses Enter on it, and never pastes anything. may
// is as Say's. ErrNotTaking says that Enter was not pressed: a dialog is up,
// or, ErrDoubt, the text is not there, or not alone. ErrUnsure is as Say's.
// Typed and the transcript say what became of it.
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
	mark := markOf(text)
	if stood, err := m.stands(ctx, name, mark, text); err != nil {
		return err
	} else if !stood {
		return ErrDoubt // or it is gone: Typed says which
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
		if err != nil && !errors.Is(err, ErrUnsure) {
			drop()
			unsend()
		}
	}()
	_, paste := m.marks(ctx, name)
	var since time.Time // of the first Enter
	for range sayTries {
		if !since.IsZero() {
			if err := pause(ctx, saySettle); err != nil {
				return notKnown(err)
			}
			if sent, err := m.taken(ctx, name, text, paste, since); err != nil {
				return err
			} else if sent {
				_ = m.setMarks(ctx, name, "", "")
				m.touch()
				return nil
			}
		}
		box, from, err := m.inputBox(ctx, name)
		switch {
		case !since.IsZero() && (err != nil || !wholeOf(box, text, paste)): // it was not taken at once, and a dialog is up or somebody types there now
			return notKnown(cmp.Or(err, ErrDoubt))
		case err != nil:
			return err
		case !wholeOf(box, text, paste):
			return ErrDoubt
		}
		// Only while the screen is still the one that was just read, with the text in it.
		began := time.Now()
		out, err := m.runIn(ctx, from, append([]string{"/bin/sh", "-c", pressScript, "sh", "=" + name + ":", "", m.Tmux}, m.tmuxArgs()...))
		if err != nil {
			if !since.IsZero() || !refused(err) {
				return notKnown(err)
			}
			return fmt.Errorf("tmux: %w", err)
		}
		if strings.TrimSpace(string(out)) != "moved" && since.IsZero() {
			since = began
		}
	}
	if since.IsZero() {
		return fmt.Errorf("%w: its screen keeps changing", ErrNotTaking)
	}
	if err := pause(ctx, saySettle); err != nil {
		return notKnown(err)
	}
	sent, err := m.taken(ctx, name, text, paste, since)
	if err == nil && !sent {
		err = notKnown(errors.New("the text still stands in its input box"))
	}
	if err != nil {
		return err
	}
	_ = m.setMarks(ctx, name, "", "")
	m.touch()
	return nil
}

// Why TakeOut leaves a message where it stands, ErrNotTaking too.
var (
	ErrPartShown = fmt.Errorf("%w: the input box does not show just this message, and all of it, so nothing was taken out", ErrNotTaking)
	ErrWatched   = fmt.Errorf("%w: somebody is at its terminal, so nothing was taken out", ErrNotTaking)
)

// CanTakeOut is the error that TakeOut would have now, and changes nothing.
func (m *Manager) CanTakeOut(ctx context.Context, name, text string) error {
	_, err := m.outable(ctx, name, plainMessage(text))
	return err
}

// outable says that text can be taken out, and tells a box that holds it alone.
func (m *Manager) outable(ctx context.Context, name, text string) (ours func(box string) bool, err error) {
	if _, err := m.takes(ctx, name); err != nil {
		return nil, err
	}
	typed, paste := m.marks(ctx, name)
	ours = func(box string) bool {
		b := loose(box)
		return b != "" && (b == loose(text) || b == paste)
	}
	box, _, err := m.inputBox(ctx, name)
	switch {
	case err != nil:
		return nil, err
	case typed != markOf(text) || box == "":
		return nil, errNotThere
	case !ours(box):
		return nil, ErrPartShown
	case m.writers(ctx, name):
		return nil, ErrWatched
	}
	return ours, nil
}

// TakeOut takes text, which stands in session name's input box since a Say that
// failed, out of it again, and sends nothing. It does so only when the box holds
// all of it and nothing else, in full sight, and nobody is at the terminal who
// may type. may is as Say's. An error, ErrNotTaking when it is for one of those
// reasons, says why it was not taken out, or not all of it.
func (m *Manager) TakeOut(ctx context.Context, name, text string, may func() error) error {
	text = plainMessage(text)
	leave, err := m.saying.enter(ctx, name)
	if err != nil {
		return err
	}
	defer leave()
	ours, err := m.outable(ctx, name, text)
	if err != nil {
		return err
	}
	if may != nil {
		if err := may(); err != nil {
			return err
		}
	}
	seen := false // else somebody was faster, and the box was empty before a key was pressed
	if !m.unsay(ctx, name, func(box string) bool { seen = ours(box); return seen }) {
		return fmt.Errorf("%w: the message could not be taken out whole: look at its terminal", ErrNotTaking)
	}
	if !seen {
		return errNotThere
	}
	m.back(ctx, name)
	m.touch()
	return nil
}
