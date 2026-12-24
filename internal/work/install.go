package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// Two KARMAX installs on one GitLoom namespace would each take the other's
// items for its own and work on them twice. So one install at a time keeps the
// record. It says so in one row, which it writes at every start, naming the
// version it replaces, and looks at again while it runs. An install that finds
// another's row there writes nothing, here or in GitLoom, until TakeInstall.

const (
	markerKey  = mapBoundary + "/install/current"
	checkEvery = time.Minute
)

type marker struct {
	V       int    `json:"v"`
	Rev     int64  `json:"rev"`
	Install string `json:"install"`
	// Since is when this install began to keep the record, in Unix seconds.
	Since   int64  `json:"since"`
	WriteID string `json:"write_id"`
}

func (m marker) String() string {
	name := m.Install
	if len(name) > 12 {
		name = name[:12]
	}
	return fmt.Sprintf("%s, since %s", name, time.Unix(m.Since, 0).UTC().Format("2006-01-02 15:04 MST"))
}

// refusedBy is ErrInstall with the other install's name.
type refusedBy string

func (e refusedBy) Is(err error) bool { return err == ErrInstall }
func (e refusedBy) Error() string {
	return fmt.Sprintf("%v (install %s), so nothing is written here. To move it to this machine, stop the other one and run: karmax work install take",
		ErrInstall, string(e))
}

// stateGetter is a StateClient that can read one row.
type stateGetter interface {
	Get(ctx context.Context, key string) (StateRemote, error)
}

func (e *Engine) TakeInstall(ctx context.Context) error {
	if e.o.Mode == Off {
		return ErrOff
	}
	if err := e.st.WorkTx(func(t *store.WorkTx) error {
		row, _, err := t.Install()
		if err != nil {
			return err
		}
		row.Take = true
		return t.PutInstall(row)
	}); err != nil {
		return err
	}
	select {
	case e.wake <- struct{}{}:
	default:
	}
	return nil
}

// install is this install's row, with an id made for it if it has none.
func (e *Engine) install() (row store.WorkInstallRow, err error) {
	if err = e.st.WorkRead(func(t *store.WorkTx) (err error) { row, _, err = t.Install(); return }); err != nil {
		return
	}
	id := short(e.o.Install)
	if id == "" {
		id = row.Install
	}
	if id == "" {
		id = newID("", e.o.Now())
	}
	if id == row.Install {
		return
	}
	err = e.st.WorkTx(func(t *store.WorkTx) error {
		if row, _, err = t.Install(); err != nil {
			return err
		}
		row.Install = id
		return t.PutInstall(row)
	})
	return
}

// keep makes sure that this install keeps the record, before anything is sent
// or taken from GitLoom. ErrInstall means another one does.
func (c *Copier) keep(ctx context.Context) error {
	me, err := c.e.install()
	if err != nil {
		return err
	}
	if c.kept && !me.Take {
		get, ok := c.c.(stateGetter)
		if !ok || absent(c.e.o.Now(), c.checked.Unix()) < checkEvery {
			return nil
		}
		got, err := get.Get(ctx, markerKey)
		if errors.Is(err, ErrStateMissing) {
			return c.mark(ctx, me) // GitLoom was emptied
		}
		if err != nil {
			return err
		}
		var ours store.StateRow
		if err := c.e.st.WorkRead(func(t *store.WorkTx) (err error) { ours, _, err = t.State(markerKey); return }); err != nil {
			return err
		}
		// The same install id with another write is a copy of this database
		// that was started since.
		if stampOf(string(got.Value)).writeID == ours.WriteID {
			c.checked = c.e.o.Now()
			return nil
		}
		var m marker
		_ = json.Unmarshal(got.Value, &m)
		if stampOf(string(got.Value)).rev < ours.Rev {
			return c.mark(ctx, me) // GitLoom went back to a backup
		}
		return c.refuse(m)
	}
	return c.mark(ctx, me)
}

// mark writes the row in this install's name, over its own older one, or over
// another's when told to take it.
func (c *Copier) mark(ctx context.Context, me store.WorkInstallRow) error {
	var ours store.StateRow
	if err := c.e.st.WorkRead(func(t *store.WorkTx) (err error) { ours, _, err = t.State(markerKey); return }); err != nil {
		return err
	}
	now := c.e.o.Now().UTC()
	m := c.marking
	if m.WriteID == "" || m.Install != me.Install {
		m = marker{V: 1, Rev: ours.Rev + 1, Install: me.Install, Since: now.Unix(), WriteID: newID("", now)}
		var last marker
		if json.Unmarshal([]byte(ours.Value), &last) == nil && last.Install == m.Install {
			m.Since = last.Since
		}
		c.marking = m
	}
	version := ours.Version
	for range 5 {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		at, err := c.c.Put(ctx, markerKey, version, StatePut{Boundary: mapBoundary, Value: b})
		var conflict *StateConflict
		if errors.As(err, &conflict) && conflict.Current != nil && stampOf(string(conflict.Current.Value)).writeID == m.WriteID {
			// It arrived, and the answer did not.
			at, b, err = conflict.Current.Version, conflict.Current.Value, nil
			m.Rev = stampOf(string(b)).rev
		}
		switch {
		case err == nil:
			c.kept, c.checked, c.blocked, c.marking = true, now, false, marker{}
			err = c.e.st.WorkTx(func(t *store.WorkTx) error {
				if err := t.PutState(store.StateRow{Key: markerKey, Boundary: mapBoundary, Rev: m.Rev, Value: string(b), WriteID: m.WriteID,
					WrittenAt: now.UnixMilli(), Version: at, Status: store.StateSent}); err != nil {
					return err
				}
				return t.PutInstall(store.WorkInstallRow{Install: me.Install})
			})
			if err == nil {
				c.e.wrote(nil)
			}
			return err
		case errors.Is(err, ErrStateMissing), errors.As(err, &conflict) && conflict.Current == nil:
			if version == 0 {
				return err
			}
			version = 0
		case conflict != nil:
			var got marker
			if err := json.Unmarshal(conflict.Current.Value, &got); err != nil || got.Install == "" {
				return fmt.Errorf("work: GitLoom's install row cannot be read: %w", errors.Join(err, errOdd))
			}
			// A copy of this database has the same id. Once one of the two is
			// refused, it does not come back by itself.
			mine := got.Install == m.Install && (me.Refused == "" || got.WriteID == ours.WriteID)
			if !mine && !me.Take {
				return c.refuse(got)
			}
			version, m.Rev = conflict.Current.Version, max(m.Rev, got.Rev+1)
			if got.Install == m.Install {
				m.Since = got.Since
			}
		default:
			return err
		}
	}
	return errors.New("work: the install row keeps changing in GitLoom")
}

// refuse stops every write to this database until TakeInstall.
func (c *Copier) refuse(other marker) error {
	c.kept = false
	who := other.String()
	if err := c.e.st.WorkTx(func(t *store.WorkTx) error {
		row, _, err := t.Install()
		if err != nil || row.Refused == who {
			return err
		}
		row.Refused = who
		return t.PutInstall(row)
	}); err != nil {
		return err
	}
	err := refusedBy(who)
	c.e.wrote(err)
	return err
}
