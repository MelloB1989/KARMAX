package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/MelloB1989/karmax/internal/store"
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
	if err := m.succeeds(ctx, entry, saved, handles); err != nil {
		for i := range kept { // else what they outdate would read as so again
			kept[i] = fmt.Errorf("%w: what they outdate could not be handed on: %w", ErrKept, err)
		}
		return saved, kept, nil
	}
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
	if m.HoldsHowto(handle) && !SourceFrom(ctx).Operator {
		return fmt.Errorf("%w: %s is a how-to, which only the operator removes", ErrKept, handle)
	}
	if m.Waits() {
		after, done, kept := m.standsIn(ctx, handle, saved)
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
func (m *Manager) standsIn(ctx context.Context, handle string, saved Saved) (after string, done bool, kept error) {
	file, _, _ := strings.Cut(handle, "#")
	// here: what saved names is in the document of handle, and is the fact at
	// handle itself when handle names the whole document or says those words.
	here := saved.Of == handle || saved.Of == file && (file == handle || m.says(ctx, handle, saved.Was))
	switch saved.State {
	case SaveQueued:
		return saved.ID, false, nil
	case SaveStored:
		return "", false, nil
	case SaveReplaced:
		if here {
			return "", true, nil // replaced where it stood
		}
		if strings.HasPrefix(saved.ID, outboxID) {
			return saved.ID, false, nil
		}
		return "", false, nil
	case SaveSame:
		if saved.Of == "" || here {
			return "", false, fmt.Errorf("%w: memory already says this at %s", ErrKept, cmp.Or(saved.Of, handle))
		}
		return m.queuedWith(saved.Of, saved.Was), false, nil
	}
	return "", false, fmt.Errorf("%w: the new fact was %s", ErrKept, cmp.Or(string(saved.State), "not saved"))
}

// says reports a handle whose fact has the words text, or that cannot be read.
func (m *Manager) says(ctx context.Context, handle, text string) bool {
	e, err := m.load(ctx, handle)
	if err != nil || e == nil {
		return true
	}
	return factHash(strings.TrimSpace(prefixRe.ReplaceAllString(e.Content, ""))) == factHash(strings.TrimSpace(prefixRe.ReplaceAllString(text, "")))
}

// unwait makes the removals that wait and that take out what handle says go
// without waiting: the fact at handle was asked to go now. done is false when
// none does.
func (g *gitloomBackend) unwait(ctx context.Context, m *Manager, handle string) (done bool, err error) {
	out := g.queueing()
	if out == nil {
		return false, nil
	}
	file, was, err := m.queuedTarget(context.WithValue(ctx, afterKey{}, "unhidden"), g, out, handle)
	switch {
	case errors.Is(err, ErrNotStored) || err == nil && (file == "" || len(was) == 0):
		return false, nil
	case err != nil:
		return false, err
	case len(was) > 1:
		return false, errSeveral // as ForgetFact: one fact at a time
	}
	header, body := sectionOf(was[0])
	this := docFact{header: header, body: body}
	// The sender writes these rows back with the wait they had when it read them.
	out.waiting.Lock()
	defer out.waiting.Unlock()
	rows, err := out.unsavedOf(m.namespace, file)
	if err != nil {
		return false, err
	}
	var now []row
	for _, r := range rows {
		if r.entry.After != "" && !r.adds() && factsNamed(r.was)(this) {
			r.entry.After, r.entry.AfterAt, r.entry.AfterSays = "", "", nil
			b, err := json.Marshal(r.entry)
			if err != nil {
				return false, err
			}
			r.Entry, r.NextAt = string(b), out.now().UnixMilli()
			now = append(now, r)
		}
	}
	if len(now) == 0 {
		return false, nil
	}
	if err := out.save(now); err != nil {
		return false, err
	}
	defer out.wakeUp()
	return true, nil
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

// TakeBack cancels a write saved returned that has not been sent: a fact
// written for others to give way to, when none may. A write on its way, or
// in the store, stays, as the same words may have been there before it.
func (m *Manager) TakeBack(saved Saved) (bool, error) {
	m.mu.Lock()
	out := m.remote.outboxed()
	m.mu.Unlock()
	if out == nil || saved.State != SaveQueued {
		return false, nil
	}
	r, ok, err := out.byID(saved.ID)
	if err != nil || !ok || r.Status != store.OutboxPending || r.Attempts > 0 {
		return false, err
	}
	if err := out.db.SettleMemoryOutbox([]string{r.ID}, out.now().UnixMilli()); err != nil {
		return false, err
	}
	out.changed()
	return true, nil
}
