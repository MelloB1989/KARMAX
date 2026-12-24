package workclaim

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

const (
	askedGroup = "workclaim"
	askedFor   = 30 * 24 * time.Hour
	// askAfter is how long after the operator's lease ran out they are asked
	// whether they still have the item.
	askAfter = 12 * time.Hour
)

// Took tells the owner an item was taken from. The caller has made sure that
// the operator, or whoever has it now, may have it.
func (d *Desk) Took(ctx context.Context, got work.Claimed) error {
	if !d.On() || !got.Won || got.Previous == nil || got.Previous.Kind == "" {
		return nil
	}
	return d.stop(ctx, got.Item, *got.Previous, got.Item.ID, fmt.Sprint(got.Item.Epoch))
}

// Displaced tells the owners an item lost without a claim, by a join or because
// it was dismissed, to stop. A sweep lists such an item until this has worked;
// one stop is one message, however often it is asked for.
func (d *Desk) Displaced(ctx context.Context, listed work.Item) error {
	if !d.On() {
		return nil
	}
	for _, m := range listed.OwnerMoves {
		if !m.Lost() || m.Told {
			continue
		}
		if err := d.stop(ctx, listed, m.Owner, m.Item, fmt.Sprint(m.Epoch), fmt.Sprint(m.At)); err != nil {
			return err
		}
	}
	listed.Epoch = 0 // of no owner: that the item may need a new one is not settled here
	return d.rec.MarkTold(ctx, listed)
}

// stop tells an owner that the item is somebody else's. had is the item as they
// knew it; with when it was lost, it makes the message one.
func (d *Desk) stop(ctx context.Context, it work.Item, was work.Owner, had string, when ...string) error {
	what, why := it.ID, "it is not yours any more"
	if had != it.ID {
		what = had + ", which is part of " + it.ID + " now"
	}
	if it.Owner.Kind != "" {
		why = named(it.Owner) + " has it now"
	}
	return d.sendTo(ctx, Message{ID: deliveryID(append([]string{"stop", had, named(was)}, when...)...), Kind: Stop, Item: it.ID, About: it.Title, Urgent: was.Kind != work.Operator,
		Say: fmt.Sprintf("Stop working on %s: %s. Change and send nothing more. Write down where you stopped, what is unfinished and what is not pushed: "+
			"karmax work note %s \"…\".", what, why, it.ID)}, was)
}

// Take makes an item the operator's: taken when they said so, inferred when it
// follows from what they did. The caller has the proof that it was them.
func (d *Desk) Take(ctx context.Context, item, session string, how work.Taking) (work.Claimed, error) {
	got, err := d.rec.Claim(ctx, work.Claim{Item: item, By: work.Actor{Kind: work.Operator, Session: session}, Taken: how})
	if err != nil {
		return got, err
	}
	return got, d.Took(ctx, got)
}

// GiveBack hands the operator's item to the orchestrator, which gets a turn.
func (d *Desk) GiveBack(ctx context.Context, item string) (work.Item, error) {
	it, err := d.rec.Release(ctx, item, work.Actor{Kind: work.Operator}, work.Actor{Kind: work.Orchestrator})
	if err != nil || !d.On() {
		return it, err
	}
	say := "The operator gave this work back. Read the item, see what they changed, claim it and carry on."
	if n := d.meanwhile(it.ID); n > 0 {
		say += fmt.Sprintf(" %d event(s) came while they had it; they are on the item, and none was answered by you.", n)
	}
	return it, d.send(ctx, Message{ID: deliveryID("yours", it.ID, fmt.Sprint(it.Epoch)), Kind: Yours, Item: it.ID, About: it.Title, Say: say})
}

// Act is something the operator was seen to do: a commit or push on a branch,
// a change of a PR, a commit that names one. Viewing only makes them watch.
type Act struct {
	Boundary string
	Refs     []work.Ref
	Session  string
	Viewed   bool
}

// OperatorDid makes what the operator works on theirs. It answers with the
// items that changed hands.
func (d *Desk) OperatorDid(ctx context.Context, a Act) (taken []work.Item, err error) {
	if !d.On() {
		return nil, nil
	}
	seen := map[string]bool{}
	for _, ref := range a.Refs {
		it, how, err := d.rec.Lookup(ctx, a.Boundary, ref)
		if errors.Is(err, work.ErrNotFound) || err == nil && (how == work.Judged || seen[it.ID] || !it.Status.Live()) {
			continue // a guess never takes work from its owner
		}
		if err != nil {
			return taken, err
		}
		seen[it.ID] = true
		if a.Viewed {
			if a.Session != "" && it.Owner.Kind != work.Operator {
				if _, err := d.rec.Update(ctx, it.ID, work.Actor{Kind: work.Operator, Session: a.Session}, work.Change{Watch: a.Session}); err != nil {
					return taken, err
				}
			}
			continue
		}
		got, err := d.Take(ctx, it.ID, a.Session, work.Inferred)
		if errors.Is(err, work.ErrState) {
			continue // finished meanwhile
		}
		if err != nil {
			return taken, err
		}
		if it.Owner.Kind != work.Operator {
			taken = append(taken, got.Item)
		}
	}
	return taken, nil
}

// Push is a PR's new head by one of the operator's logins that no session of
// KARMAX or the fleet is known to have made.
type Push struct {
	Boundary string
	Ref      work.Ref
	Head     string
}

// Pushed stops a machine's work on the item until the operator has said whose
// the push is. The owner stays. Once for each head.
func (d *Desk) Pushed(ctx context.Context, p Push) (paused bool, err error) {
	if !d.On() || p.Head == "" {
		return false, nil
	}
	it, how, err := d.rec.Lookup(ctx, p.Boundary, p.Ref)
	if errors.Is(err, work.ErrNotFound) || err == nil && (how == work.Judged || !it.Status.Live() || it.Owner.Kind == "" || it.Owner.Kind == work.Operator) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	key := "push/" + it.ID + "/" + p.Head
	if _, was, err := d.st.KVGet(askedGroup, key); err != nil || was {
		return false, err
	}
	blocked, why := work.Blocked, "the operator: is the new commit on "+p.Ref.Key+" theirs?"
	if _, err := d.rec.Update(ctx, it.ID, work.Actor{Kind: work.Operator}, work.Change{Status: &blocked, WaitingFor: &why}); err != nil {
		return false, err
	}
	if err := d.sendTo(ctx, Message{ID: deliveryID("pause", it.ID, p.Head), Kind: Pause, Item: it.ID, About: it.Title, Urgent: true,
		Say: "Pause: somebody pushed to this work, maybe the operator. Push nothing until they have answered. It is still yours."}, it.Owner); err != nil {
		return true, err
	}
	if err := d.o.Hands.Page(ctx, "Are you working on "+it.Title+"?", fmt.Sprintf("A commit no session of KARMAX made is on %s. %s is paused on it. "+
		"Take the item (karmax work take %s), or say that it goes on.", p.Ref.Key, named(it.Owner), it.ID)); err != nil {
		return true, err
	}
	return true, d.st.KVSet(askedGroup, key, "1", askedFor)
}

// held asks about the items the operator has not touched for long.
func (d *Desk) held(ctx context.Context) error {
	items, err := d.rec.List(ctx, work.Query{Owner: work.Operator, Limit: 1000})
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.Owner.Held && d.o.Now().Unix()-it.Owner.LeaseUntil >= int64(askAfter/time.Second) {
			d.askHeld(ctx, it, "")
		}
	}
	return nil
}

// askHeld asks the operator whether they still have an item: once for each time
// they had it, and once more for each event that cannot wait.
func (d *Desk) askHeld(ctx context.Context, it work.Item, event string) {
	key := fmt.Sprintf("held/%s/%d/%s", it.ID, it.Owner.LeaseUntil, event)
	_, was, err := d.st.KVGet(askedGroup, key)
	if err == nil && !was {
		why := "You have not touched it since " + time.Unix(it.Owner.LeaseUntil, 0).Add(-work.Lease(work.Operator)).Local().Format("2 Jan 15:04") + "."
		if event != "" {
			why = "Something came in for it that cannot wait. " + why
		}
		if err = d.o.Hands.Page(ctx, "Are you still on "+it.Title+"?", why+" KARMAX leaves it alone until you give it back: karmax work give "+it.ID+"."); err == nil {
			err = d.st.KVSet(askedGroup, key, "1", askedFor)
		}
	}
	if err != nil {
		d.log.Warn("work: the operator could not be asked about an item they hold", zap.String("item", it.ID), zap.Error(err))
	}
}

func sameOwner(a, b work.Owner) bool {
	return len(b.Sessions) == 0 && a.Kind == b.Kind || len(b.Sessions) > 0 && owns(a, work.Actor{Kind: b.Kind, Session: b.Sessions[0]})
}
