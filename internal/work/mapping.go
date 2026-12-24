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
	"go.uber.org/zap"
)

// answers are the different boundaries a level's keys map to.
func (t *tx) answers(keys []string) ([]string, error) {
	var out []string
	for _, k := range keys {
		if k == SelfAccount {
			out = append(out, SelfBoundary)
			continue
		}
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
		if k = short(k); k != "" && !contains(out, k) {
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
	if err == nil {
		a = cleanArrival(a)
		e.remember(ctx, place{Arrival: &a}, b)
	}
	return
}

func (e *Engine) SessionBoundary(ctx context.Context, directory, remote string) (b string, err error) {
	p := place{Directory: DirKey(directory), Remote: RemoteOwner(remote)}
	err = e.read(ctx, func(t *tx) error {
		b, err = t.sessionPlace(p.Directory, p.Remote)
		return err
	})
	if err == nil {
		e.remember(ctx, p, b)
	}
	return
}

// sessionPlace is the boundary of a session's two map keys, either of which
// may be "".
func (t *tx) sessionPlace(dir, owner string) (string, error) {
	var found []string
	at := "" // the directory that decided
	// The nearest mapped directory above the session's counts.
	for d := dir; strings.HasPrefix(d, "dir:/"); d = d[:strings.LastIndexByte(d, '/')] {
		got, err := t.answers([]string{d})
		if err != nil {
			return "", err
		}
		if len(got) > 0 {
			found, at = got, d
			break
		}
	}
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
	case len(found) > 1:
		// Named after both: an island named after one of them belongs to it.
		return islandOf(at + "\n" + owner), nil
	case owner != "":
		return islandOf(owner), nil
	case dir != "":
		return islandOf(dir), nil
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
	} else {
		ref = short(ref)
	}
	if ref == "" || len(ref) > maxDir {
		return "", "", fmt.Errorf("%w: a directory of at most %d characters", ErrInvalid, maxDir)
	}
	if ref == SelfAccount {
		return "", "", fmt.Errorf("%w: %s is KARMAX's own and is not mapped", ErrInvalid, ref)
	}
	if err := checkBoundary(boundary); err != nil {
		return "", "", err
	}
	if IsIsland(boundary) {
		return "", "", fmt.Errorf("%w: %q is an island, which nothing maps to", ErrInvalid, boundary)
	}
	if boundary == SelfBoundary {
		return "", "", fmt.Errorf("%w: %q holds KARMAX's own faults, and nothing maps to it", ErrInvalid, boundary)
	}
	return ref, boundary, nil
}

// errPreview undoes a change that was only asked about.
var errPreview = errors.New("work: only asked")

func (e *Engine) PreviewMapping(ctx context.Context, ref, boundary string) (out Remapped, err error) {
	return e.setMapping(ctx, ref, boundary, true)
}

func (e *Engine) SetMapping(ctx context.Context, ref, boundary string) (out Remapped, err error) {
	return e.setMapping(ctx, ref, boundary, false)
}

func (e *Engine) setMapping(ctx context.Context, ref, boundary string, preview bool) (out Remapped, err error) {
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
		// Unsettled until a sweep finds that everything has followed.
		row.Boundary, row.Rev, row.SeenAt, row.Unsettled = boundary, was+1, t.now.Unix(), true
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
		if _, _, err = t.settle(ref, true, &out); err == nil && preview {
			err = errPreview
		}
		return err
	})
	if errors.Is(err, errPreview) {
		return out, nil
	}
	if err != nil {
		return
	}
	if _, err := e.settleClosed(ctx, ref); err != nil {
		e.log.Warn("work: closed items are still to follow a change of the map; the next sweep goes on", zap.Error(err))
	}
	return
}

// close drops an item in favour of another. What came after its first event
// may be from elsewhere and leave with the other item, so it is not kept here.
func (t *tx) close(old, into *Item) error {
	if err := t.move(old, Dropped); err != nil {
		return err
	}
	old.JoinedInto = into.ID
	old.Summary, old.NextStep, old.WaitingFor, old.Outcome = "", "", "", ""
	old.LastEvent, old.Related, old.Refs = LastEvent{At: old.LastEvent.At}, nil, nil
	if old.Owner.Kind != "" {
		old.Owner, old.Epoch = Owner{}, old.Epoch+1
	}
	return nil
}

func expiry(at int64, keep time.Duration) int64 { return at + int64(keep/time.Second) }
