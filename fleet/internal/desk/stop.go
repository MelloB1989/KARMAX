package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"
)

const (
	stopLooks = 5               // tries of a screen that keeps changing under the key
	stopShows = 6 * time.Second // how long Claude Code has to show that it stopped
	stopTail  = 256 << 10       // bytes of a transcript's end where it says so
)

// Stop ends what the Claude Code in session name is writing, as a person at
// its keyboard would: with one Escape, only while it is in a turn, its input
// box is on the screen and no dialog is. false is a session that is in no
// turn: nothing is pressed. The session goes on, with what stands in its input
// box; messages that it has taken itself come next. may, when given, is asked
// right before the key, and its undo is called when none was pressed.
func (m *Manager) Stop(ctx context.Context, name string, may func() (undo func(), err error)) (bool, error) {
	asked := time.Now()
	leave, err := m.saying.enter(ctx, name) // no Escape between a message's paste and its Enter
	if err != nil {
		return false, err
	}
	defer leave()
	if m.stoppedAfter(name, asked) { // somebody else's stop ended the answer that this one is for
		return false, nil
	}
	if busy, _, _, err := m.inTurn(ctx, name); err != nil || !busy {
		return false, err
	}
	undo := func() {}
	if may != nil {
		if undo, err = may(); err != nil {
			return false, err
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*stopShows)
	defer cancel()
	since := time.Now()
	for try := 1; ; try++ {
		busy, _, _, err := m.inTurn(ctx, name) // again: an Escape is only for a turn
		if err == nil && !busy {
			undo()
			return false, nil
		}
		from := ""
		if err == nil {
			_, from, err = m.inputBox(ctx, name)
		}
		if err == nil {
			err = m.askPress(ctx, name, from, askKey{key: "Escape"})
		}
		if err == nil {
			break
		}
		if !errors.Is(err, ErrNotTaking) || try == stopLooks {
			undo()
			return false, err
		}
		if err := pause(ctx, askEvery); err != nil {
			undo()
			return false, err
		}
	}
	for time.Since(since) < stopShows {
		busy, user, id, err := m.inTurn(ctx, name)
		if err == nil && !busy {
			m.noteStop(name)
			m.touch()
			return true, nil
		}
		if err == nil { // it may be in its next turn already
			if b, e := m.TranscriptEnd(ctx, user, id, stopTail); e == nil && interrupted(b, since) {
				m.noteStop(name)
				m.touch()
				return true, nil
			}
		}
		if err := pause(ctx, askEvery); err != nil {
			break
		}
	}
	return false, fmt.Errorf("%w: Claude Code does not show that it stopped", ErrNotTaking)
}

// stoppedAfter says that a stop of session name was done after a time.
func (m *Manager) stoppedAfter(name string, at time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stopped[name].After(at)
}

// noteStop notes that session name was stopped just now.
func (m *Manager) noteStop(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped == nil {
		m.stopped = map[string]time.Time{}
	}
	maps.DeleteFunc(m.stopped, func(_ string, at time.Time) bool { return time.Since(at) > time.Hour })
	m.stopped[name] = time.Now()
}

// inTurn says whether session name's Claude Code is in a turn, and which one it is.
func (m *Manager) inTurn(ctx context.Context, name string) (busy bool, user, id string, err error) {
	m.readFiles(ctx, name)
	m.mu.Lock()
	defer m.mu.Unlock()
	live, err := m.sync(ctx)
	if err != nil {
		return false, "", "", err
	}
	i := m.find(name)
	if i < 0 {
		return false, "", "", fmt.Errorf("%w %q", ErrNoSession, name)
	}
	r := m.st.Sessions[i]
	p, up := live[name]
	switch {
	case !up || !p.claude:
		return false, r.User, r.Claude, nil
	case p.asked || p.dialog:
		return false, r.User, r.Claude, fmt.Errorf("%w: it asks something or has a dialog open: answer that", ErrNotTaking)
	case p.busy && p.shown != "claude":
		return false, r.User, r.Claude, fmt.Errorf("%w: no Claude Code has its terminal", ErrNotTaking)
	}
	return p.busy, r.User, r.Claude, nil
}

// interrupted says that a transcript's end b tells of a turn that was stopped at a time or after it.
func interrupted(b []byte, since time.Time) bool {
	for l := range bytes.Lines(b) {
		if !bytes.Contains(l, []byte(`[Request interrupted by user`)) {
			continue
		}
		var x struct {
			Type string    `json:"type"`
			At   time.Time `json:"timestamp"`
		}
		if json.Unmarshal(l, &x) == nil && x.Type == "user" && !x.At.Before(since.Truncate(time.Millisecond)) {
			return true
		}
	}
	return false
}
