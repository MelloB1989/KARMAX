package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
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
// asks for is only logged, and no item is marked as told, because nobody was.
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
)

func (s *workSweeper) sweep(ctx context.Context) {
	// Unpushed work is unknown here, which never takes an item from the operator.
	out, err := s.svc.Sweep(ctx, work.Sweep{Alive: s.alive})
	if err != nil && ctx.Err() == nil {
		s.log.Warn("could not sweep the work items", zap.Error(err)) // what it did before that still counts
	}
	var all []owed
	for _, l := range []struct {
		what  string
		items []work.Item
	}{
		{owedTurn, out.Redeliver},
		{owedTurn, out.TakenOver},
		{owedPerson, out.Stuck},
		{"its fold crashed; it is done again", out.Unfolded},
	} {
		for _, it := range l.items {
			all = append(all, owed{l.what, it})
		}
	}
	said := map[string]bool{}
	for _, o := range all {
		if said[o.key()] = true; !s.said[o.key()] {
			s.log.Info("work: "+o.what, zap.String("item", o.item.ID), zap.Int64("epoch", o.item.Epoch))
		}
	}
	if err == nil {
		s.said = said
	}
	if s.hands != nil {
		if err := s.hands.see(ctx, all); err != nil && ctx.Err() == nil {
			s.log.Warn("work: not everything a sweep asked for was done; trying again", zap.Error(err))
		}
	}
}

const (
	workSeenGroup = "worksweep"
	// workSeenFor outlasts the 14 days after which an item counts as quiet.
	workSeenFor = 30 * 24 * time.Hour
	workWakeMax = 20 // items named in one turn
)

// workHands finds items that lost their owner a new one, once for each state
// of an item: the orchestrator, or the operator where a sweep says that owner
// after owner died on it.
type workHands struct {
	get  func(context.Context, string) (work.Item, error)
	st   *store.Store
	wake func(id, job, prompt, about string) error
	tell func(title, text string) error
	left map[string]owed // could not be done yet
}

func (h *workHands) see(ctx context.Context, asked []owed) error {
	todo := map[string]owed{}
	for k, o := range h.left {
		todo[k] = o
	}
	for _, o := range asked {
		if o.what == owedTurn || o.what == owedPerson {
			todo[o.key()] = o
		}
	}
	var failed []error
	turn := []owed{}
	for _, k := range slices.Sorted(maps.Keys(todo)) {
		o := todo[k]
		_, seen, err := h.st.KVGet(workSeenGroup, k)
		switch {
		case err != nil:
			failed = append(failed, err)
		case seen || h.moved(ctx, o):
			delete(todo, k)
		case o.what == owedPerson:
			err := h.tell(fmt.Sprintf("KARMAX needs you: %q keeps failing", shown(o.item.Title, 80)),
				fmt.Sprintf("%d sessions in a row stopped while they had it, so nobody works on it now. Item %s of %s.", o.item.DeadOwners, o.item.ID, o.item.Boundary))
			if err == nil {
				err = h.done(todo, k)
			}
			failed = append(failed, err)
		default:
			turn = append(turn, o)
		}
	}
	if len(turn) > 0 {
		failed = append(failed, h.giveTurn(todo, turn[:min(len(turn), workWakeMax)]))
	}
	h.left = todo
	return errors.Join(failed...)
}

// moved: somebody saw to it since the sweep.
func (h *workHands) moved(ctx context.Context, o owed) bool {
	it, err := h.get(ctx, o.item.ID)
	return err == nil && (!it.Status.Live() || (owed{o.what, it}).key() != o.key())
}

// giveTurn wakes the orchestrator once for all of them. Its id is made of what
// it is about, so a crash before that is noted does not wake it twice.
func (h *workHands) giveTurn(todo map[string]owed, turn []owed) error {
	var about, keys strings.Builder
	for _, o := range turn {
		fmt.Fprintf(&about, "%s (%s, %s): %s\n", o.item.ID, o.item.Boundary, o.item.Status, shown(o.item.Title, 120))
		keys.WriteString(o.key() + "\n")
	}
	sum := sha256.Sum256([]byte(keys.String()))
	if err := h.wake("work:sweep:"+hex.EncodeToString(sum[:12]), "work-ownerless",
		"The sessions that had these pieces of work stopped before they were finished. For each one: look at it with "+
			"`karmax work show <item>`, claim it and carry on where it stopped, or finish or drop it if nothing is owed any more. "+
			"What was already sent or done must not be done again.", about.String()); err != nil {
		return err
	}
	var failed []error
	for _, o := range turn {
		failed = append(failed, h.done(todo, o.key()))
	}
	return errors.Join(failed...)
}

func (h *workHands) done(todo map[string]owed, k string) error {
	if err := h.st.KVSet(workSeenGroup, k, "1", workSeenFor); err != nil {
		return err
	}
	delete(todo, k)
	return nil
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
