package work

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/MelloB1989/karmax/internal/store"
)

func unsure(r store.WorkEventRow) bool { return How(r.How) == Unsure }

// Settle decides an Unsure event. Until then it stays on its item as it came,
// however long nobody settles it.
func (e *Engine) Settle(ctx context.Context, item, eventID, into string, by Actor) (out Item, err error) {
	err = e.change(ctx, func(t *tx) error {
		it, err := t.current(item)
		if err != nil {
			return err
		}
		if err := t.authorise(it, by); err != nil {
			return err
		}
		events, err := t.WorkTx.Events(it.ID, "", 0)
		if err != nil {
			return err
		}
		at := slices.IndexFunc(events, func(r store.WorkEventRow) bool { return r.EventID == eventID })
		if at < 0 {
			return fmt.Errorf("%w: event %s on %s", ErrNotFound, eventID, it.ID)
		}
		ev := events[at]
		if !unsure(ev) {
			return fmt.Errorf("%w: event %s on %s is %s, not unsure", ErrState, eventID, it.ID, ev.How)
		}
		var refs []Ref
		_ = json.Unmarshal([]byte(ev.Refs), &refs)
		var after *Item
		switch into {
		case it.ID:
			if err := t.SetEventHow(eventID, string(Judged)); err != nil {
				return err
			}
			if err := t.freeRefs(it, refs, Judged, eventID); err != nil {
				return err
			}
			t.touch(it)
			after = it
		case "":
			if it.Status == Folding {
				return fmt.Errorf("%w: %s is being written to memory", ErrState, it.ID)
			}
			if err := t.SetEventHow(eventID, string(Started)); err != nil {
				return err
			}
			apart, err := t.split(it, eventID, by)
			if err != nil {
				return err
			}
			if err := t.freeRefs(apart, refs, Fact, eventID); err != nil {
				return err
			}
			t.touch(apart)
			after = apart
		default:
			dst, err := t.current(into)
			if err != nil {
				return err
			}
			switch {
			case dst.Boundary != it.Boundary:
				return fmt.Errorf("%w: %s is in %s and %s is in %s", ErrBoundary, it.ID, it.Boundary, dst.ID, dst.Boundary)
			case !dst.Status.Live():
				return fmt.Errorf("%w: %s is not live", ErrState, dst.ID)
			}
			if IsIsland(dst.Boundary) {
				if same, err := t.fromChat(dst.ID, ev.Chat); err != nil {
					return err
				} else if !same {
					return fmt.Errorf("%w: %s is unmapped, and the event is from another chat", ErrBoundary, dst.Boundary)
				}
			}
			if other, err := t.differs(refs, dst); err != nil {
				return err
			} else if other {
				return fmt.Errorf("%w: the event is about another PR or alarm than %s", ErrNotSame, dst.ID)
			}
			if err := t.MoveEvent(eventID, dst.Boundary, dst.ID); err != nil {
				return err
			}
			if err := t.SetEventHow(eventID, string(Judged)); err != nil {
				return err
			}
			if err := t.freeRefs(dst, refs, Judged, eventID); err != nil {
				return err
			}
			if err := t.retally(it); err != nil {
				return err
			}
			if err := t.retally(dst); err != nil {
				return err
			}
			t.touch(it)
			t.touch(dst)
			after = dst
		}
		if err := t.flush(); err != nil {
			return err
		}
		t.dirty = nil
		out = *after
		return nil
	})
	return
}

// freeRefs gives it the refs of a settled event that no item has yet.
func (t *tx) freeRefs(it *Item, refs []Ref, how How, event string) error {
	for _, r := range refs {
		if _, ok, err := t.Ref(it.Boundary, r.Kind, hashOf(r.Key)); err != nil {
			return err
		} else if !ok {
			if err := t.setRef(it, r, how, event, store.WorkRefRow{}); err != nil {
				return err
			}
		}
	}
	return nil
}

// retally counts an item's events again after one left or came.
func (t *tx) retally(it *Item) error {
	rows, err := t.WorkTx.Events(it.ID, "", 0)
	if err != nil {
		return err
	}
	it.tally(slices.DeleteFunc(rows, func(r store.WorkEventRow) bool { return How(r.How) == Noted }))
	return nil
}
