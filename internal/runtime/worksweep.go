package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// workSweeper lets expired leases go and purges what is past keeping. A sweep
// may name the same item again until somebody has seen to it, so every answer
// is taken in full, and nothing is done or said twice about one state of an
// item.
//
// In shadow, and while claims are not enforced, nobody is woken: what a sweep
// asks for is only logged, and the record is not told that it was seen to.
type workSweeper struct {
	svc   work.Owners
	alive func(context.Context, work.Item) work.Liveness
	log   *zap.Logger
	hands *workHands // nil: only log
	said  map[string]bool
}

// owed is what a sweep asks to be done about an item.
type owed struct {
	what string
	item work.Item
}

// key is one state of an item: a new owner or a new death is a new one.
func (o owed) key() string {
	return fmt.Sprintf("%s/%d/%d/%s", o.item.ID, o.item.Epoch, o.item.DeadOwners, o.what)
}

const (
	owedTurn   = "its owner is gone; it needs a new one"
	owedPerson = "three owners died; tell the operator"
	// The item's OwnerMoves name who to stop.
	owedStop = "it was taken from an owner, who must stop"
)

func (s *workSweeper) sweep(ctx context.Context) {
	// Unpushed work is unknown here, which never takes an item from the operator.
	out, err := s.svc.Sweep(ctx, work.Sweep{Every: sweepEvery, Alive: s.alive})
	if err != nil && ctx.Err() == nil {
		s.log.Warn("could not sweep the work items", zap.Error(err)) // what it did before that still counts
	}
	var all []owed
	there := map[string]bool{}
	for _, l := range []struct {
		what  string
		items []work.Item
	}{
		{owedPerson, out.Stuck},
		{owedTurn, out.Redeliver},
		{owedTurn, out.TakenOver},
		{owedTurn, out.Ownerless}, // the ones above again, and those still owed from before
		{owedStop, out.Displaced},
		{"its fold crashed; it is done again", out.Unfolded},
	} {
		for _, it := range l.items {
			o := owed{l.what, it}
			if o.what == owedTurn && it.Owner.Kind == "" && it.DeadOwners >= workMostDead {
				o.what = owedPerson
			}
			if !there[o.key()] {
				there[o.key()] = true
				all = append(all, o)
			}
		}
	}
	for _, o := range all {
		if !s.said[o.key()] {
			s.log.Info("work: "+o.what, zap.String("item", o.item.ID), zap.Int64("epoch", o.item.Epoch))
		}
	}
	if err == nil {
		s.said = there
	}
	if s.hands != nil {
		if err := s.hands.see(ctx, all); err != nil && ctx.Err() == nil {
			s.log.Warn("work: not everything a sweep asked for was done; trying again", zap.Error(err))
		}
	}
}

const (
	sweepEvery  = time.Minute
	workWakeMax = 20 // items named in one turn
	// workMostDead: after as many owners the record calls an item stuck.
	workMostDead = 3
)

// workHands finds items that lost their owner a new one: the orchestrator, or
// the operator where owner after owner died on it. The record goes on listing
// an item until it is told that this was done, so what fails is tried at the
// next sweep, over restarts too.
type workHands struct {
	told func(context.Context, work.Item) error
	wake func(id, job, prompt, about string) error
	tell func(title, text string) error
	stop func(context.Context, work.Item) error // tells the record itself
}

func (h *workHands) see(ctx context.Context, all []owed) error {
	var failed []error
	var turn []work.Item
	for _, o := range all {
		switch o.what {
		case owedTurn:
			turn = append(turn, o.item)
		case owedStop:
			failed = append(failed, h.stop(ctx, o.item))
		case owedPerson:
			err := h.tell(fmt.Sprintf("KARMAX needs you: %q keeps failing", shown(o.item.Title, 80)),
				fmt.Sprintf("%d sessions in a row stopped while they had it, so nobody works on it now. Item %s of %s.", o.item.DeadOwners, o.item.ID, o.item.Boundary))
			if err == nil {
				err = h.owned(ctx, o.item)
			}
			failed = append(failed, err)
		}
	}
	if len(turn) > 0 {
		slices.SortFunc(turn, func(a, b work.Item) int { return strings.Compare(a.ID, b.ID) })
		failed = append(failed, h.giveTurn(ctx, turn[:min(len(turn), workWakeMax)]))
	}
	return errors.Join(failed...)
}

// owned says that an item's lost owner was seen to, and nothing about others
// that the same item still has to stop.
func (h *workHands) owned(ctx context.Context, it work.Item) error {
	it.OwnerMoves = nil
	return h.told(ctx, it)
}

// giveTurn wakes the orchestrator once for all of them. Its id is made of what
// it is about, so a crash before the record is told does not wake it twice.
func (h *workHands) giveTurn(ctx context.Context, turn []work.Item) error {
	var about, keys strings.Builder
	for _, it := range turn {
		fmt.Fprintf(&about, "%s (%s, %s): %s\n", it.ID, it.Boundary, it.Status, shown(it.Title, 120))
		keys.WriteString(owed{owedTurn, it}.key() + "\n")
	}
	sum := sha256.Sum256([]byte(keys.String()))
	if err := h.wake("work:sweep:"+hex.EncodeToString(sum[:12]), "work-ownerless",
		"The sessions that had these pieces of work stopped before they were finished. For each one: look at it with "+
			"`karmax work show <item>`, claim it and carry on where it stopped, or finish or drop it if nothing is owed any more. "+
			"What was already sent or done must not be done again.", about.String()); err != nil {
		return err
	}
	var failed []error
	for _, it := range turn {
		failed = append(failed, h.owned(ctx, it))
	}
	return errors.Join(failed...)
}

// workAlive says whether an item's owner still runs. One live session is
// enough, and only sessions known to have ended make it dead.
func (rt *KarmaxRuntime) workAlive(_ context.Context, it work.Item) work.Liveness {
	life := work.Dead
	for _, id := range it.Owner.Sessions {
		switch rt.sessionAlive(it.Owner.Kind, id) {
		case work.Alive:
			return work.Alive
		case work.LifeUnknown:
			life = work.LifeUnknown
		}
	}
	if len(it.Owner.Sessions) == 0 {
		return work.LifeUnknown
	}
	return life
}

// sessionAlive looks a session up where its kind keeps its own record: a turn
// by its event or harness session, a loop run and a task by their ids. Fleet
// agents are fleetd's, which the daemon does not ask, so they are unknown.
func (rt *KarmaxRuntime) sessionAlive(kind work.OwnerKind, id string) work.Liveness {
	if rt.harness != nil && rt.harness.Busy(id) {
		return work.Alive
	}
	status, found, err := "", false, error(nil)
	switch kind {
	case work.Orchestrator:
		var t store.AgentTurn
		t, found, err = rt.store.AgentTurnByEvent(id)
		status = t.Status
	case work.Loop:
		status, found, err = rt.store.LoopRunStatus(id)
	case work.Task:
		var t store.Task
		t, found, err = rt.store.GetTask(id)
		status = t.Status
	}
	if err != nil || !found {
		return work.LifeUnknown
	}
	switch {
	case kind != work.Task && status == store.TurnRunning: // loop runs use the same word
		return work.Alive
	case kind != work.Task:
		return work.Dead
	}
	switch status {
	case store.TaskDone, store.TaskFailed, store.TaskCancelled:
		return work.Dead
	}
	return work.Alive // open, blocked or paused: it is still the task's
}
