package workclaim

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// follow keeps an event's row with the item the event is on now. A split, a
// settle or a join moves the event; its promise moves with it in one stored
// step: to the new item's owner with what is left of the waiting time, or to
// today's route when nobody owns it. An answer already given goes along as
// such, and one already being worked on, by today's route or by an owner
// that took it up, stays with who works on it. The old owner, if it had the
// news and loses it, is told it is not theirs.
func (d *Desk) follow(ctx context.Context, key string) (ActorRow, error) {
	r, err := d.storedRow(key)
	if err != nil || r.Who == "" || r.Event == "" || r.Lapsed {
		return r, err
	}
	var now string
	if err := d.st.WorkRead(func(t *store.WorkTx) error {
		ev, found, err := t.Event(r.Event)
		if found {
			now = ev.ItemID
		}
		return err
	}); err != nil || now == "" || now == r.Item {
		return r, err
	}
	it, err := d.item(ctx, now)
	if err != nil {
		return r, err
	}
	was := r
	after, _, err := d.change(key, func(x *ActorRow, found bool) bool {
		if !found || x.Item != was.Item {
			return false // moved already, by another
		}
		x.Item = it.ID
		switch {
		case x.Spoke != "":
			// answered: the answer goes along as such
		case x.Who == WhoRoute:
			// today's route is on it: it keeps it, whoever has the item now
		case it.Owner.Kind == "" || !it.Status.Live():
			x.Who, x.Why, x.Redo, x.Took = WhoRoute, "it moved to "+it.ID+", which nobody has", true, false
		case x.Took && x.kept(d.o.Now()):
			// the owner already working on it keeps it, though another has the item now
		case named(it.Owner) != x.Owner || x.Who != WhoOwner:
			x.Who, x.Owner, x.Took, x.Held, x.Why, x.Redo = WhoOwner, named(it.Owner), false, it.Owner.Kind == work.Operator, "", false
		}
		return true
	})
	if err != nil || after.Item != it.ID || was.Item == it.ID {
		return after, err
	}
	var failed []error
	if was.Took && was.Spoke == "" && (after.Owner != was.Owner || after.Who != WhoOwner) {
		failed = append(failed, d.keep(Message{ID: deliveryID("moved", was.Item, key), Kind: Late, Item: was.Item, Event: was.Event, Log: was.Log,
			Say: fmt.Sprintf("What you were given about %s is not yours any more: it moved to %s. Do not answer it.", was.Item, it.ID)}))
	}
	if after.Who == WhoOwner && after.Spoke == "" && after.Owner != was.Owner {
		left := time.Until(time.Unix(after.Due, 0))
		if d.o.Now != nil {
			left = time.Unix(after.Due, 0).Sub(d.o.Now())
		}
		say := "Something that was on another item came to work you have."
		if after.Ask {
			say += fmt.Sprintf(" Somebody waits for an answer: %s left.", left.Round(time.Minute))
		}
		failed = append(failed, d.keep(Message{ID: deliveryID("event", it.ID, after.Event), Kind: Event, Item: it.ID, Event: after.Event, Log: after.Log,
			Say: say, Ask: after.Ask}))
	}
	if after.Who == WhoRoute && after.Redo && was.Who != WhoRoute {
		failed = append(failed, d.routeActs(ctx, after, key))
	}
	for _, e := range failed {
		if e != nil {
			d.log.Warn("work: a moved event's owners could not all be told", zap.String("event", key), zap.Error(e))
		}
	}
	return d.storedRow(key)
}

// lapse marks every row older than the longest wait as lapsed, once, when
// one actor is switched on: nobody acts on a matter that old.
func (d *Desk) lapse() {
	if !d.o.OneActor {
		return
	}
	take, answer := d.limits()
	longest := max(take, answer)
	cut := d.o.Now().Add(-longest).Unix()
	rows, err := d.st.KVList(actorGroup)
	if err != nil {
		d.log.Warn("work: old promises could not be read", zap.Error(err))
		return
	}
	n := 0
	for _, kv := range rows {
		var r ActorRow
		if json.Unmarshal([]byte(kv.Value), &r) != nil {
			continue
		}
		if r.open() {
			// Rows written before the sweep kept an index of open ones.
			if err := d.st.KVSet(openGroup, kv.Key, "", actorKept); err != nil {
				d.log.Warn("work: an open promise could not be listed for the sweep", zap.String("event", kv.Key), zap.Error(err))
			}
		}
		if r.Lapsed || r.Spoke != "" || r.last() >= cut || r.Who == WhoRoute && !r.Redo {
			continue
		}
		if _, _, err := d.change(kv.Key, func(x *ActorRow, found bool) bool {
			if !found || x.Lapsed || x.Spoke != "" || x.last() >= cut {
				return false
			}
			x.Lapsed, x.Redo = true, false
			n++
			return true
		}); err != nil {
			d.log.Warn("work: an old promise could not be marked lapsed", zap.String("event", kv.Key), zap.Error(err))
		}
	}
	if n > 0 {
		d.log.Info("work: promises older than the longest wait lapsed at start; nobody acts on them", zap.Int("lapsed", n), zap.Duration("longest", longest))
	}
}

// last is the latest a row was promised, spoken for or due.
func (r ActorRow) last() int64 { return max(r.Due, r.At, r.SpokeAt) }
