package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

const (
	maxNote     = 2000
	maxNoteLife = 5 * 366 * 24 * time.Hour // a year past 9999 has no JSON
)

func (e *Engine) AddNote(ctx context.Context, n Note) (out Note, err error) {
	n.Text = strings.TrimSpace(n.Text)
	switch {
	case n.Text == "":
		return out, fmt.Errorf("%w: a note needs text", ErrInvalid)
	case len([]rune(n.Text)) > maxNote:
		return out, fmt.Errorf("%w: a note is at most %d characters; this one has %d", ErrInvalid, maxNote, len([]rune(n.Text)))
	case n.Item == "" && n.Boundary == "":
		return out, fmt.Errorf("%w: a note needs an item or a boundary", ErrInvalid)
	}
	err = e.change(ctx, func(t *tx) error {
		out = n
		if out.ExpiresAt <= t.now.Unix() {
			return fmt.Errorf("%w: a note needs an expiry in the future", ErrInvalid)
		}
		out.ExpiresAt = min(out.ExpiresAt, expiry(t.now.Unix(), maxNoteLife))
		if out.Item != "" {
			it, err := t.current(out.Item)
			if err != nil {
				return err
			}
			if out.Boundary != "" && out.Boundary != it.Boundary {
				return fmt.Errorf("%w: the note is for %s and %s is in %s", ErrBoundary, out.Boundary, it.ID, it.Boundary)
			}
			out.Item, out.Boundary = it.ID, it.Boundary
			t.touch(it) // so that a join at the same moment is noticed
		} else if !IsIsland(out.Boundary) {
			if err := checkBoundary(out.Boundary); err != nil {
				return err
			}
		}
		if out.Audience, out.Event = short(out.Audience), short(out.Event); out.Audience == "" {
			out.Audience = AudienceOperator
		}
		out.ID, out.Rev, out.CreatedAt = newID("n_", t.now), 0, t.now.Unix()
		out.Text, out.By = t.e.o.Filter(out.Text), clip(out.By, 100)
		return t.putNote(&out)
	})
	return
}

// putNote writes n over revision n.Rev, 0 for a new note.
func (t *tx) putNote(n *Note) error {
	was := n.Rev
	n.V, n.Rev, n.UpdatedAt, n.WriteID = 1, was+1, t.now.Unix(), newID("", t.now)
	doc, err := json.Marshal(n)
	if err != nil {
		return err
	}
	if err := t.PutNote(store.WorkNoteRow{ID: n.ID, Boundary: n.Boundary, Audience: n.Audience, ItemID: n.Item, EventID: n.Event,
		Rev: n.Rev, CreatedAt: n.CreatedAt, ExpiresAt: n.ExpiresAt, Doc: string(doc)}, was); err != nil {
		return err
	}
	// A note goes with its item.
	until := n.ExpiresAt
	if n.Item != "" {
		if it, err := t.item(n.Item); err == nil && it.PurgeAfter > 0 {
			until = min(until, it.PurgeAfter)
		} else if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return t.queue(noteKey(n.Boundary, n.ID), n.Boundary, n.Rev, n.WriteID, string(doc), until, expiry(until, noteKept))
}

func (t *tx) endNote(r store.WorkNoteRow) error {
	var n Note
	if err := json.Unmarshal([]byte(r.Doc), &n); err != nil {
		return err
	}
	if n.ExpiresAt <= t.now.Unix() {
		return nil
	}
	n.ExpiresAt = t.now.Unix()
	return t.putNote(&n)
}

// moveNotes gives the notes that came from chosen events to another item.
func (t *tx) moveNotes(from, to string, chosen func(event string) bool) error {
	rows, err := t.NotesOf("", from, "", 0, 0)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if !chosen(r.EventID) {
			continue
		}
		var n Note
		if err := json.Unmarshal([]byte(r.Doc), &n); err != nil {
			return err
		}
		n.Item = to
		if err := t.putNote(&n); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) Notes(ctx context.Context, q NoteQuery) (out []Note, err error) {
	if q.Item == "" && q.Boundary == "" {
		return nil, fmt.Errorf("%w: notes need an item or a boundary", ErrInvalid)
	}
	if q.Audience = short(q.Audience); q.Audience == AudienceOperator {
		q.Audience = ""
	}
	if q.Limit <= 0 {
		q.Limit = 50
	}
	out = []Note{}
	err = e.read(ctx, func(t *tx) error {
		if q.Item != "" {
			it, err := t.current(q.Item)
			if err != nil {
				return err
			}
			q.Item = it.ID
		}
		rows, err := t.NotesOf(q.Boundary, q.Item, q.Audience, t.now.Unix(), q.Limit)
		for _, r := range rows {
			var n Note
			if err := json.Unmarshal([]byte(r.Doc), &n); err != nil {
				return err
			}
			out = append(out, n)
		}
		return err
	})
	return
}

func (e *Engine) ForgetNote(ctx context.Context, id string) error {
	return e.change(ctx, func(t *tx) error {
		r, ok, err := t.WorkTx.Note(id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: note %s", ErrNotFound, id)
		}
		return t.endNote(r)
	})
}

// ── receipts and the shadow log ─────────────────────────────────────────────

func (e *Engine) AddReceipt(ctx context.Context, r Receipt) error {
	if r.Session == "" || r.Hash == "" {
		return fmt.Errorf("%w: a receipt needs a session and a hash", ErrInvalid)
	}
	return e.change(ctx, func(t *tx) error {
		at := r.At
		if at == 0 {
			at = t.now.Unix()
		}
		return t.WorkTx.AddReceipt(store.WorkReceiptRow{ID: newID("rc_", t.now), Session: short(r.Session), ItemID: r.Item, Hash: r.Hash, State: r.State, At: at})
	})
}

func (e *Engine) Receipts(ctx context.Context, session string, limit int) (out []Receipt, err error) {
	if limit <= 0 {
		limit = 20
	}
	out = []Receipt{}
	err = e.read(ctx, func(t *tx) error {
		rows, err := t.WorkTx.Receipts(short(session), limit)
		for _, r := range rows {
			out = append(out, Receipt{Session: r.Session, Item: r.ItemID, Hash: r.Hash, State: r.State, At: r.At})
		}
		return err
	})
	return
}

func (e *Engine) AddRoute(ctx context.Context, r Route) (Route, error) {
	if r.EventID == "" {
		return r, fmt.Errorf("%w: a route needs an event", ErrInvalid)
	}
	err := e.change(ctx, func(t *tx) error {
		r.ID = newID("rt_", t.now)
		if r.At == 0 {
			r.At = t.now.Unix()
		}
		return t.WorkTx.AddRoute(store.WorkRouteRow{ID: r.ID, EventID: r.EventID, Boundary: r.Boundary, Chosen: r.Chosen,
			P: r.P, How: string(r.How), Model: r.Model, At: r.At, Verdict: r.Verdict})
	})
	return r, err
}

func (e *Engine) Routes(ctx context.Context, unmarked bool, limit int) (out []Route, err error) {
	if limit <= 0 {
		limit = 50
	}
	out = []Route{}
	err = e.read(ctx, func(t *tx) error {
		rows, err := t.WorkTx.Routes(unmarked, limit)
		for _, r := range rows {
			out = append(out, Route{ID: r.ID, EventID: r.EventID, Boundary: r.Boundary, Chosen: r.Chosen, P: r.P,
				How: How(r.How), Model: r.Model, At: r.At, Verdict: r.Verdict})
		}
		return err
	})
	return
}

func (e *Engine) MarkRoute(ctx context.Context, id, verdict string) error {
	if verdict != "right" && verdict != "wrong" {
		return fmt.Errorf("%w: verdict %q", ErrInvalid, verdict)
	}
	return e.change(ctx, func(t *tx) error {
		ok, err := t.WorkTx.MarkRoute(id, verdict)
		if err == nil && !ok {
			return fmt.Errorf("%w: route %s", ErrNotFound, id)
		}
		return err
	})
}
