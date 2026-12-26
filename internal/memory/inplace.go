package memory

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrKept is a fact that stays beside what was to take its place: nothing is
// known to bring that one to the store, or its removal could not be made to
// wait for it.
var ErrKept = errors.New("memory: the fact stays, as nothing is known to take its place in the store")

// errSeveral is ForgetFact's refusal of a handle that names a document of
// several facts.
var errSeveral = errors.New("its memory holds other facts too")

type afterKey struct{}

// waitingFor is the outbox row a removal asked for under ctx waits for.
func waitingFor(ctx context.Context) string {
	after, _ := ctx.Value(afterKey{}).(string)
	return after
}

// SaveInPlaceOf saves entry to take the place of the facts at handles.
//
// With the outbox on, a fact goes only once entry, or the memory that already
// says the same, is seen in the store: its removal waits in the outbox for the
// row that brings it (see outbox.waits), and stays for good when the store
// refuses that row. Without the outbox it is Save and then ForgetFact.
//
// err is a save that failed, and then nothing changed. kept[i] says why the
// fact at handles[i] stays, nil when it goes or is to go.
func (m *Manager) SaveInPlaceOf(ctx context.Context, entry MemoryEntry, handles ...string) (saved Saved, kept []error, err error) {
	saved, err = m.Save(ctx, entry)
	if err != nil {
		return saved, nil, err
	}
	kept = make([]error, len(handles))
	for i, h := range handles {
		kept[i] = m.inPlaceOf(ctx, h, saved)
	}
	return saved, kept, nil
}

// Waits reports whether a removal can wait for what takes its place: the
// outbox is on.
func (m *Manager) Waits() bool {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	return remote.queueing() != nil
}

func (m *Manager) inPlaceOf(ctx context.Context, handle string, saved Saved) error {
	if m.Waits() {
		after, done, kept := m.standsIn(handle, saved)
		if done || kept != nil {
			return kept
		}
		ctx = context.WithValue(ctx, afterKey{}, after)
	}
	removed, err := m.ForgetFact(ctx, handle)
	if err == nil && !removed {
		err = errSeveral
	}
	return err
}

// standsIn is the outbox row that brings what saved says, empty when the
// store has it already. done is a fact at handle that the save took care of
// itself.
func (m *Manager) standsIn(handle string, saved Saved) (after string, done bool, kept error) {
	file, _, _ := strings.Cut(handle, "#")
	switch saved.State {
	case SaveQueued:
		return saved.ID, false, nil
	case SaveStored:
		return "", false, nil
	case SaveReplaced:
		if saved.Of == file || saved.Of == handle {
			return "", true, nil // replaced where it stood
		}
		if strings.HasPrefix(saved.ID, outboxID) {
			return saved.ID, false, nil
		}
		return "", false, nil
	case SaveSame:
		if saved.Of == "" || saved.Of == file || saved.Of == handle {
			// What already says it may be the fact at handle itself.
			return "", false, fmt.Errorf("%w: memory already says this at %s", ErrKept, saved.Of)
		}
		return m.queuedWith(saved.Of, saved.Was), false, nil
	}
	return "", false, fmt.Errorf("%w: the new fact was %s", ErrKept, cmp.Or(string(saved.State), "not saved"))
}

// keepFor is ErrKept for a removal that has to wait for after and that goes
// where nothing waits: a note, a fact of a question, or what the outbox cannot
// match by its text.
func (m *Manager) keepFor(ctx context.Context, handle string) error {
	if after := waitingFor(ctx); after != "" {
		return fmt.Errorf("%w: %s cannot wait for %s", ErrKept, handle, after)
	}
	return nil
}
