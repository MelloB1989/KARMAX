package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// How-tos written while the store or the judge was away, each in a document of
// its own, and the sweep that joins those that are one procedure.
//
// The list of them is local. A row is written before its document and goes
// after its document is settled, so a crash costs a comparison made twice and
// never one that is missed.

// howtosPerSweep bounds one pass: each is one decision.
const howtosPerSweep = 5

// uncomparedHowto is one row of the list.
type uncomparedHowto struct {
	Path string `json:"path"`
	// Told and Tried are when it was told and last looked at, in Unix
	// milliseconds.
	Told  int64 `json:"told"`
	Tried int64 `json:"tried,omitempty"`
}

func (m *Manager) uncomparedGroup() string { return "howtos-uncompared:" + m.namespace }

func (m *Manager) setUncompared(u uncomparedHowto) error {
	raw, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return m.db.KVSet(m.uncomparedGroup(), shortHash(u.Path), string(raw), 0)
}

// uncompared are the how-tos that wait, the longest untried first.
func (m *Manager) uncompared() ([]uncomparedHowto, error) {
	rows, err := m.db.KVList(m.uncomparedGroup())
	if err != nil {
		return nil, err
	}
	var out []uncomparedHowto
	for _, r := range rows {
		var u uncomparedHowto
		if err := json.Unmarshal([]byte(r.Value), &u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	slices.SortFunc(out, func(a, b uncomparedHowto) int {
		return cmp.Or(cmp.Compare(a.Tried, b.Tried), cmp.Compare(a.Told, b.Told), cmp.Compare(a.Path, b.Path))
	})
	return out, nil
}

// howtoApart keeps a how-to nobody could compare. Its path is of what it says
// and who says it, so nothing unread is written over and the same words told
// twice are one document.
func (m *Manager) howtoApart(ctx context.Context, remote *gitloomBackend, h Howto, e MemoryEntry, why error) (Saved, error) {
	path := h.ownPath(h.Text(), e.Source.audience(), e.Source.Boundary, map[bool]string{true: "operator"}[e.Source.Operator])
	waiting, err := m.uncompared()
	if err != nil {
		return Saved{}, err
	}
	if slices.ContainsFunc(waiting, func(u uncomparedHowto) bool { return u.Path == path }) {
		return Saved{State: SaveSame, Of: path, Was: h.Text()}, nil
	}
	m.log.Warn("memory: a how-to is kept apart until it can be compared", zap.String("path", path), zap.Error(why))
	if err := m.setUncompared(uncomparedHowto{Path: path, Told: e.CreatedAt.UnixMilli()}); err != nil {
		return Saved{}, err
	}
	saved, err := m.putHowto(ctx, remote, path, h.text("", true), h.cues(), nil, e, "not compared yet")
	if err != nil {
		return Saved{}, errors.Join(err, m.db.KVDelete(m.uncomparedGroup(), shortHash(path)))
	}
	return saved, nil
}

// HowtoSweep is what one JoinHowtos did: how many were joined to another
// document, how many turned out to be procedures of their own, and how many
// still wait.
type HowtoSweep struct{ Joined, Alone, Waiting int }

// JoinHowtos compares a few of the how-tos that were kept apart, now that
// somebody can say what they are. It stops at the first the store or the judge
// does not answer for, and that one goes to the end of the line.
func (m *Manager) JoinHowtos(ctx context.Context) (done HowtoSweep, err error) {
	m.mu.Lock()
	remote, judge := m.remote, m.howtos
	m.mu.Unlock()
	if !HowtosFromEnv() || remote == nil || judge == nil {
		return done, nil
	}
	list, err := m.uncompared()
	if err != nil {
		return done, err
	}
	done.Waiting = len(list)
	tried := 0
	for _, u := range list {
		if tried == howtosPerSweep || ctx.Err() != nil {
			break
		}
		joined, settled, err := m.joinHowto(ctx, remote, judge, u)
		if err != nil {
			u.Tried = time.Now().UnixMilli()
			return done, errors.Join(err, m.setUncompared(u))
		}
		if !settled {
			continue
		}
		tried++
		done.Waiting--
		if joined {
			done.Joined++
		} else {
			done.Alone++
		}
	}
	return done, nil
}

// howtoLost is how long a listed document may be missing before it is taken to
// be forgotten and not merely late.
const howtoLost = 24 * time.Hour

// joinHowto settles one how-to. settled is false while its own write is still
// on its way.
func (m *Manager) joinHowto(ctx context.Context, remote *gitloomBackend, judge HowtoJudge, u uncomparedHowto) (joined, settled bool, err error) {
	// One at a time, so that a how-to told meanwhile waits for one comparison
	// and not for all.
	m.deciding.Lock()
	defer m.deciding.Unlock()
	drop := func() error { return m.db.KVDelete(m.uncomparedGroup(), shortHash(u.Path)) }

	if out := remote.outboxed(); out != nil {
		rows, err := out.unsaved(m.namespace)
		if err != nil || len(forPath(rows, u.Path)) > 0 {
			return false, false, err
		}
	}
	text, err := remote.howtoText(ctx, u.Path)
	if err != nil {
		return false, false, err
	}
	told := time.UnixMilli(u.Told)
	if text == "" {
		if time.Since(told) < howtoLost {
			return false, false, nil
		}
		return false, true, drop()
	}
	from, err := m.howtoSource(u.Path, text)
	if err != nil {
		return false, false, err
	}
	h := parseHowto(text)
	e := MemoryEntry{Role: "system", CreatedAt: told, OccurredAt: firstTime(from.At, told), Source: from}
	held, err := m.howtoBySearch(ctx, remote, judge, h, from, u.Path)
	if err != nil {
		return false, false, err
	}
	if held == nil {
		if alone := h.text("", false); alone != text {
			if _, err := m.putHowto(ctx, remote, u.Path, alone, h.cues(), textsOf(text), e, whyAlone); err != nil {
				return false, false, err
			}
		}
		return false, true, drop()
	}
	// The other takes what this one says, unless it was told later. What the
	// operator said is never given up for what somebody else did.
	later, err := m.toldAt(held.path)
	if err != nil {
		return false, false, err
	}
	if from.Operator && !held.from.Operator || !told.Before(later) {
		if _, err := m.takeHowto(ctx, remote, h, held, e); err != nil {
			return false, false, err
		}
	}
	if err := m.forget(ctx, u.Path); err != nil && !errors.Is(err, ErrNotStored) {
		return false, false, err
	}
	return true, true, drop()
}

// whyAlone is the history of a how-to that only lost its mark.
const whyAlone = "compared: a procedure of its own"

// toldAt is when what a document says now was told, zero when it was not
// written from here.
func (m *Manager) toldAt(path string) (time.Time, error) {
	rows, err := m.db.MemoryHistory(docKey(m.namespace, path), 20)
	i := slices.IndexFunc(rows, func(r store.MemoryHistoryRow) bool { return r.Why != whyAlone })
	if err != nil || i < 0 {
		return time.Time{}, err
	}
	return time.UnixMilli(rows[i].At), nil
}
