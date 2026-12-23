package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// answers are the different boundaries a level's keys map to.
func (t *tx) answers(keys []string) ([]string, error) {
	var out []string
	for _, k := range keys {
		row, ok, err := t.Mapped(hashOf(k))
		if err != nil {
			return nil, err
		}
		if ok && row.Boundary != "" && !contains(out, row.Boundary) {
			out = append(out, row.Boundary)
		}
	}
	return out, nil
}

func cleanKeys(keys []string) []string {
	var out []string
	for _, k := range keys {
		if k = strings.TrimSpace(k); k != "" && !contains(out, k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// place is an arrival's boundary, and the keys its island stands for when
// nobody has mapped it.
func (t *tx) place(a Arrival) (boundary string, unmapped []string, err error) {
	levels := [][]string{cleanKeys(a.Chats), cleanKeys(a.Accounts)}
	if owners := cleanKeys(a.Owners); a.ObjectIsEvent && len(owners) > 0 {
		// Falling through to the login here would put one PR in as many
		// boundaries as there are logins.
		levels = [][]string{owners}
	}
	for _, keys := range levels {
		found, err := t.answers(keys)
		if err != nil {
			return "", nil, err
		}
		if len(found) == 1 {
			return found[0], nil, nil
		}
		if len(found) > 1 {
			// Named after all of them: mapping any one again must not claim it.
			return islandOf(strings.Join(keys, "\n")), nil, nil
		}
	}
	for _, keys := range levels {
		if len(keys) > 0 {
			return islandOf(keys[0]), keys, nil
		}
	}
	return "", nil, fmt.Errorf("%w: an arrival needs a chat, an account or an owner", ErrInvalid)
}

func (e *Engine) Boundary(ctx context.Context, a Arrival) (b string, err error) {
	err = e.read(ctx, func(t *tx) error {
		b, _, err = t.place(a)
		return err
	})
	return
}

func (e *Engine) SessionBoundary(ctx context.Context, directory, remote string) (b string, err error) {
	err = e.read(ctx, func(t *tx) error {
		b, err = t.sessionBoundary(directory, remote)
		return err
	})
	return
}

func (t *tx) sessionBoundary(directory, remote string) (string, error) {
	var found []string
	// The nearest mapped directory above the session's counts.
	for d := DirKey(directory); strings.HasPrefix(d, "dir:/"); d = d[:strings.LastIndexByte(d, '/')] {
		got, err := t.answers([]string{d})
		if err != nil {
			return "", err
		}
		if len(got) > 0 {
			found = got
			break
		}
	}
	owner := RemoteOwner(remote)
	if owner != "" {
		got, err := t.answers([]string{owner})
		if err != nil {
			return "", err
		}
		for _, b := range got {
			if !contains(found, b) {
				found = append(found, b)
			}
		}
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case owner != "":
		return islandOf(owner), nil
	case DirKey(directory) != "":
		return islandOf(DirKey(directory)), nil
	}
	return "", fmt.Errorf("%w: a session needs a directory or a remote", ErrInvalid)
}

// sawIsland remembers which refs put events in an island, for a person to map.
// It writes every time, so that a new item and a mapping made at the same
// moment collide and the item is placed again.
func (t *tx) sawIsland(island string, keys []string) error {
	for _, k := range keys {
		row, ok, err := t.Mapped(hashOf(k))
		if err != nil {
			return err
		}
		if row.Boundary != "" {
			return store.ErrWorkRace // mapped since this transaction asked
		}
		was := row.Rev
		if !ok {
			row = store.WorkMapRow{Hash: hashOf(k), Ref: k, Island: island}
		}
		row.Rev, row.SeenAt = was+1, t.now.Unix()
		if err := t.PutMapped(row, was); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) mappings(ctx context.Context, mapped bool) (out []Mapping, err error) {
	out = []Mapping{}
	err = e.read(ctx, func(t *tx) error {
		rows, err := t.MapRows()
		for _, r := range rows {
			if (r.Boundary != "") == mapped {
				out = append(out, Mapping{Ref: r.Ref, Boundary: r.Boundary, Island: r.Island, SeenAt: r.SeenAt})
			}
		}
		return err
	})
	return
}

func (e *Engine) Mappings(ctx context.Context) ([]Mapping, error) { return e.mappings(ctx, true) }
func (e *Engine) Unmapped(ctx context.Context) ([]Mapping, error) { return e.mappings(ctx, false) }

// MapKey is a mapping as SetMapping would store it, or why it would not.
func MapKey(ref, boundary string) (string, string, error) {
	ref, boundary = strings.TrimSpace(ref), strings.ToLower(strings.TrimSpace(boundary))
	level, rest, _ := strings.Cut(ref, ":")
	if !contains([]string{"account", "owner", "chat", "dir"}, level) || rest == "" {
		return "", "", fmt.Errorf("%w: map ref %q: start it with account:, owner:, chat: or dir:", ErrInvalid, ref)
	}
	if level == "account" || level == "owner" {
		ref = strings.ToLower(ref)
	}
	if level == "dir" {
		ref = DirKey(rest)
	}
	if err := checkBoundary(boundary); err != nil {
		return "", "", err
	}
	if IsIsland(boundary) {
		return "", "", fmt.Errorf("%w: %q is an island, which nothing maps to", ErrInvalid, boundary)
	}
	return ref, boundary, nil
}

func (e *Engine) SetMapping(ctx context.Context, ref, boundary string) (out Remapped, err error) {
	if ref, boundary, err = MapKey(ref, boundary); err != nil {
		return out, err
	}
	err = e.change(ctx, func(t *tx) error {
		out = Remapped{Items: map[string]string{}}
		row, ok, err := t.Mapped(hashOf(ref))
		if err != nil {
			return err
		}
		was := row.Rev
		if !ok {
			row = store.WorkMapRow{Hash: hashOf(ref), Ref: ref, Island: islandOf(ref)}
		}
		row.Boundary, row.Rev, row.SeenAt = boundary, was+1, t.now.Unix()
		if err := t.PutMapped(row, was); err != nil {
			return err
		}
		v := mapValue{V: 1, Rev: row.Rev, Ref: ref, Boundary: boundary, Island: row.Island, WriteID: newID("", t.now)}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if err := t.queue(mapRowKey(row.Hash), mapBoundary, row.Rev, v.WriteID, string(b), 0, 0); err != nil {
			return err
		}
		out.Mapping = Mapping{Ref: ref, Boundary: boundary, Island: row.Island, SeenAt: row.SeenAt}
		return t.empty(row.Island, boundary, out.Items)
	})
	return
}

// empty recreates an island's live items and notes in the boundary it turned
// out to be. The island's own rows stay readable until they are purged.
func (t *tx) empty(island, boundary string, moved map[string]string) error {
	f := store.WorkItemFilter{Boundary: island}
	for _, s := range liveStates {
		f.Statuses = append(f.Statuses, string(s))
	}
	rows, err := t.Items(f)
	if err != nil {
		return err
	}
	for i := len(rows) - 1; i >= 0; i-- { // oldest first, so it is joined into
		old, err := t.item(rows[i].ID)
		if err != nil {
			return err
		}
		into, err := t.recreate(old, boundary)
		if err != nil {
			return err
		}
		moved[old.ID] = into.ID
	}
	// Links between the island's items now name the new ones.
	for _, id := range moved {
		it, err := t.item(id)
		if err != nil {
			return err
		}
		for i, r := range it.Related {
			if to := moved[r.Item]; to != "" {
				it.Related[i].Item = to
			}
		}
		for i, n := range it.NotSame {
			if to := moved[n]; to != "" {
				it.NotSame[i] = to
			}
		}
	}
	notes, err := t.NotesOf(island, "", "", t.now.Unix(), 0)
	if err != nil {
		return err
	}
	for _, r := range notes {
		var n Note
		if err := json.Unmarshal([]byte(r.Doc), &n); err != nil {
			return err
		}
		n.ID, n.Boundary, n.Rev = newID("n_", t.now), boundary, 0
		if to := moved[n.Item]; to != "" {
			n.Item = to
		}
		if err := t.putNote(&n); err != nil {
			return err
		}
		if err := t.endNote(r); err != nil {
			return err
		}
	}
	return nil
}

func (t *tx) recreate(old *Item, boundary string) (*Item, error) {
	refs, err := t.RefsOf(old.ID)
	if err != nil {
		return nil, err
	}
	// The boundary may already know this work through a ref.
	var into *Item
	for _, r := range refs {
		row, ok, err := t.Ref(boundary, r.Kind, r.Hash)
		if err != nil {
			return nil, err
		}
		if !ok || How(row.How) == Judged || How(r.How) == Judged {
			continue
		}
		it, err := t.current(row.ItemID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if it.Boundary == boundary && it.Status.Live() {
			into = it
			break
		}
	}
	if into == nil {
		c := *old
		c.ID, c.Boundary, c.Rev = newID("w_", t.now), boundary, 0
		c.Refs, c.Related = nil, append([]Related{}, old.Related...)
		c.NotSame = append([]string{}, old.NotSame...)
		c.Helpers, c.Watching = append([]Helper{}, old.Helpers...), append([]string{}, old.Watching...)
		c.Owner.Sessions = append([]string{}, old.Owner.Sessions...)
		into = &c
		created := old.CreatedAt
		t.add(into)
		into.CreatedAt = created
	} else {
		t.absorb(into, old)
	}
	for _, r := range refs {
		row, ok, err := t.Ref(boundary, r.Kind, r.Hash)
		if err != nil {
			return nil, err
		}
		if ok {
			if _, err := t.current(row.ItemID); err == nil {
				continue
			} else if !errors.Is(err, ErrNotFound) {
				return nil, err
			}
		}
		if err := t.setRef(into, Ref{Kind: r.Kind, Key: r.Ref}, How(r.How), r.EventID, row); err != nil {
			return nil, err
		}
	}
	events, err := t.WorkTx.Events(old.ID, "", 0)
	if err != nil {
		return nil, err
	}
	for _, ev := range events {
		if err := t.MoveEvent(ev.EventID, boundary, into.ID); err != nil {
			return nil, err
		}
	}
	return into, t.close(old, into)
}

// close drops an item in favour of another.
func (t *tx) close(old, into *Item) error {
	if err := t.move(old, Dropped); err != nil {
		return err
	}
	old.JoinedInto = into.ID
	if old.Owner.Kind != "" {
		old.Owner, old.Epoch = Owner{}, old.Epoch+1
	}
	return nil
}

func expiry(at int64, keep time.Duration) int64 { return at + int64(keep/time.Second) }
