package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workclaim"
	"github.com/MelloB1989/karmax/internal/workroute"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// What the owner of a piece of work means for the daemon: who gets a new
// event, who has to stop, and which task result is not sent. All of it needs
// KARMAX_WORK=on and KARMAX_WORK_CLAIMS=1; without them rt.workDesk() is nil,
// and a nil desk lets everything happen as it always did.

const (
	workStampGroup = "workstamp"
	workStampFor   = 30 * 24 * time.Hour
	// firstOwnerFor is how long after an event its turn may start and still
	// become the item's first owner.
	firstOwnerFor = 10 * time.Minute
)

// workDesk is nil unless claims are enforced.
func (rt *KarmaxRuntime) workDesk() *workclaim.Desk {
	rt.workRecord()
	return rt.work.desk
}

// workOwners reaches the owners from inside the daemon.
type workOwners struct{ rt *KarmaxRuntime }

func (o workOwners) Page(_ context.Context, title, text string) error {
	return o.rt.tellOperator(shown(title, 160), text)
}

func (o workOwners) Give(_ context.Context, to work.Owner, m workclaim.Message) error {
	about := strings.TrimSpace(strings.TrimSpace(m.About) + "\n" + strings.TrimSpace(m.Text))
	switch to.Kind {
	case work.Orchestrator:
		id := "work:" + m.ID
		if m.Missed != "" {
			id += ":missed"
		}
		if err := o.rt.wakeAgentOn(id, "work-item", m.Words()+"\n\nRead it first: `karmax work show "+m.Item+"`.", about, answersOf(m)); err != nil {
			return err
		}
		o.rt.work.turns.gave(m.Item, id, time.Now())
		return nil
	case work.Task:
		return o.rt.giveTask(to, m, about)
	case work.Loop:
		return o.rt.giveLoop(to, m)
	case work.Fleet:
		return o.rt.giveFleet(o.rt.workCtx(), to, m)
	}
	return workclaim.ErrNoWay // the fleet: fleetd has no call for it that the daemon may make
}

// giveTask puts a message into what the task's next round reads.
func (rt *KarmaxRuntime) giveTask(to work.Owner, m workclaim.Message, about string) error {
	if len(to.Sessions) == 0 {
		return workclaim.ErrNoWay
	}
	id := to.Sessions[len(to.Sessions)-1]
	t, found, err := rt.store.GetTask(id)
	if err != nil {
		return err
	}
	switch {
	case found && strings.Contains(t.Progress, m.ID):
		return nil // given before a crash
	case found && (t.Status == store.TaskOpen || t.Status == store.TaskWorking || t.Status == store.TaskBlocked):
	case m.Kind == workclaim.Stop:
		return nil // it has stopped
	default:
		return workclaim.ErrNoWay
	}
	note := "\n\n## News about " + m.Item + " (" + m.ID + ")\n\n" + m.Words()
	if about != "" {
		note += "\n\n" + safety.Fence("KARMAX's own records", about)
	}
	if err := rt.appendTaskProgress(id, note); err != nil {
		return err
	}
	// A task that waits is woken. A round that runs is not cut short: its
	// claim on the task stays, and the next one reads this.
	if !rt.taskRounds.has(id) {
		now := time.Now()
		if err := rt.store.UpdateTask(id, store.TaskUpdate{Status: store.TaskOpen, KeepLastError: true, NextActionAt: &now}); err != nil {
			return err
		}
		rt.kickTasks()
	}
	return nil
}

func (r *taskRounds) has(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running[id]
}

// state is when a task's round began, whether one runs, and whether every
// slot is busy.
func (r *taskRounds) state(id string) (began time.Time, running, full bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.began[id], r.running[id], len(r.running) >= tasksPerRound
}

// giveLoop queues an event for the loop whose run has the item. A loop takes
// only the events it listens for, so nothing else can be said to it.
func (rt *KarmaxRuntime) giveLoop(to work.Owner, m workclaim.Message) error {
	if len(to.Sessions) == 0 {
		return workclaim.ErrNoWay
	}
	name, status, found, err := rt.store.LoopRunName(to.Sessions[len(to.Sessions)-1])
	if err != nil {
		return err
	}
	running := found && status == store.TurnRunning
	if m.Kind == workclaim.Stop && found && !running {
		return nil
	}
	l, known := rt.loopkitLoops[name]
	if m.Kind != workclaim.Event || !running || !known {
		return workclaim.ErrNoWay
	}
	rec, found, err := rt.store.LogEventByID(m.Log)
	if err != nil {
		return err
	}
	if !found || !slices.Contains(l.Events, rec.Kind) {
		return workclaim.ErrNoWay
	}
	return rt.deliverToLoops(rt.workCtx(), []string{name}, eventTrigger(loggedEvent(rec)))
}

// workCtx outlives the attempt that starts a loop's run with it.
func (rt *KarmaxRuntime) workCtx() context.Context {
	if rt.work.ctx != nil {
		return rt.work.ctx
	}
	return context.Background()
}

// eventTrigger is an event as the loops that listen for it get it.
func eventTrigger(evt bus.Event) loopkit.Trigger {
	payload := map[string]any{"event_kind": string(evt.Kind), "event_id": evt.ID}
	for k, v := range evt.Payload {
		payload[k] = v
	}
	// Carried so a trigger that waits in the queue can be judged again when it
	// finally runs.
	if !evt.Timestamp.IsZero() {
		payload[payloadEventAt] = evt.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	markTriggerCause(evt, payload)
	return loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: payload}
}

// turnOf is the turn that got an event by today's route. A turn that failed
// had it too: its own retry brings it back.
func (rt *KarmaxRuntime) turnOf(event string) work.Actor {
	if _, found, err := rt.store.AgentTurnByEvent(event); err != nil || !found {
		return work.Actor{}
	}
	return work.Actor{Kind: work.Orchestrator, Session: event}
}

// workFirsts makes whoever handles an event today the first owner of its item,
// for as long as that turn runs. An event is placed beside its turn, so the
// turn may start after it: it is looked for again for a while. What is lost in
// a restart is only that the item stays free.
type workFirsts struct {
	desk *workclaim.Desk
	svc  work.Service
	rt   *KarmaxRuntime
	now  func() time.Time

	mu   sync.Mutex
	free map[string]freeItem // by the event's id in the log
}

type freeItem struct {
	item string
	at   time.Time
}

// arrived is told of every event that was put on an item.
func (f *workFirsts) arrived(ctx context.Context, ev workroute.Event, got workroute.Result) {
	it := got.Placed.Item
	if it.Owner.Kind == "" {
		f.mu.Lock()
		if f.free == nil {
			f.free = map[string]freeItem{}
		}
		f.free[ev.BusID] = freeItem{it.ID, f.now()}
		f.mu.Unlock()
		return
	}
	a := workclaim.Arrival{Event: ev.ID, Log: ev.BusID, Item: it.ID, What: ev.What,
		Unsure: got.Placed.How == work.Unsure, Others: got.Decision.Others}
	if f.desk.OneActor() {
		f.rt.arrivalOf(&a, ev)
	}
	f.desk.Arrived(ctx, a)
}

func (f *workFirsts) tick(ctx context.Context) error {
	failed := []error{f.letGo(ctx)}
	f.mu.Lock()
	free := make(map[string]freeItem, len(f.free))
	for event, a := range f.free {
		if f.now().Sub(a.at) > firstOwnerFor {
			delete(f.free, event)
			continue
		}
		free[event] = a
	}
	f.mu.Unlock()
	for event, a := range free {
		t, found, err := f.rt.store.AgentTurnByEvent(event)
		if err != nil || !found {
			failed = append(failed, err)
			continue
		}
		if t.Status == store.TurnRunning {
			_, err = f.desk.Begin(ctx, a.item, f.rt.turnOf(event))
			failed = append(failed, err)
		}
		f.mu.Lock()
		delete(f.free, event)
		f.mu.Unlock()
	}
	return errors.Join(failed...)
}

// letGo frees the items of turns and loop runs that ended well. Left alone they
// would look like dead owners, and the work would be done a second time.
func (f *workFirsts) letGo(ctx context.Context) error {
	var failed []error
	for _, kind := range []work.OwnerKind{work.Orchestrator, work.Loop} {
		items, err := f.svc.List(ctx, work.Query{Owner: kind, Limit: 1000})
		failed = append(failed, err)
		for _, it := range items {
			if len(it.Owner.Sessions) == 0 || slices.ContainsFunc(it.Owner.Sessions, func(id string) bool { return !f.rt.endedWell(kind, id) }) {
				continue
			}
			// A turn's request that became a task takes its work along.
			var next work.Actor
			if t, found, err := f.rt.store.GetTaskForRequest(it.Owner.Sessions[0]); kind == work.Orchestrator && err == nil && found && f.rt.sessionAlive(work.Task, t.ID) == work.Alive {
				next = work.Actor{Kind: work.Task, Session: t.ID}
			}
			_, err := f.svc.Release(ctx, it.ID, work.Actor{Kind: kind, Session: it.Owner.Sessions[0], Epoch: it.Epoch}, next)
			if err != nil && !errors.Is(err, work.ErrStale) && !errors.Is(err, work.ErrOwned) && !errors.Is(err, work.ErrState) {
				failed = append(failed, err)
			}
		}
	}
	return errors.Join(failed...)
}

func (rt *KarmaxRuntime) endedWell(kind work.OwnerKind, id string) bool {
	if rt.harness != nil && rt.harness.Busy(id) {
		return false
	}
	if kind == work.Orchestrator {
		t, found, err := rt.store.AgentTurnByEvent(id)
		return err == nil && found && (t.Status == store.TurnOK || t.Status == store.TurnHandedOff)
	}
	_, status, found, err := rt.store.LoopRunName(id)
	return err == nil && found && status == "ok"
}

// workStamps are the items a task works on, each with the epoch it was given.
// They are kept from round to round, so a task that was replaced while it
// waited is known to have been.
func (rt *KarmaxRuntime) workStamps(ctx context.Context, taskID string) []workclaim.Stamp {
	desk := rt.workDesk()
	if !desk.On() {
		return nil
	}
	had := map[string]int64{}
	raw, _, err := rt.store.KVGet(workStampGroup, taskID)
	if err == nil && raw != "" {
		err = json.Unmarshal([]byte(raw), &had)
	}
	items, err2 := rt.workRecord().List(ctx, work.Query{Owner: work.Task, Session: taskID, Limit: 1000})
	for _, it := range items {
		had[it.ID] = it.Epoch
	}
	if err = errors.Join(err, err2); err == nil && len(items) > 0 {
		doc, _ := json.Marshal(had)
		err = rt.store.KVSet(workStampGroup, taskID, string(doc), workStampFor)
	}
	if err != nil {
		rt.log.Warn("work: which items a task has could not be read or kept", zap.String("task", taskID), zap.Error(err))
	}
	out := []workclaim.Stamp{}
	for id, epoch := range had {
		out = append(out, workclaim.Stamp{Item: id, By: work.Actor{Kind: work.Task, Session: taskID, Epoch: epoch}})
	}
	return out
}

// workReplaced says whether the work of a task has another owner by now. The
// round's result then goes to that owner and to nobody else, and the task ends
// unless it has other work.
func (rt *KarmaxRuntime) workReplaced(ctx context.Context, task store.Task, text string) bool {
	replaced, left := false, 0
	for _, s := range rt.workStamps(ctx, task.ID) {
		if rt.workDesk().Result(ctx, s, fmt.Sprintf("task:%s:%d", task.ID, task.Attempts+1), "Task: "+shown(task.Title, 120), workFilter(text)) {
			left++
		} else {
			replaced = true
		}
	}
	if !replaced {
		return false
	}
	at := time.Now().Add(2 * time.Minute)
	u := store.TaskUpdate{Status: store.TaskWorking, NextActionAt: &at}
	if left == 0 {
		u = store.TaskUpdate{Status: store.TaskCancelled, LastError: "the work has another owner now"}
	}
	if err := rt.store.UpdateTask(task.ID, u); err != nil {
		rt.log.Warn("could not end a task whose work has another owner", zap.String("task", task.ID), zap.Error(err))
	}
	return true
}

// workTurns remembers the last turn the orchestrator was given about each
// item, so that news for it waits while that turn runs (workclaim's Busy).
type workTurns struct {
	mu   sync.Mutex
	last map[string]givenTurn
}

type givenTurn struct {
	id string
	at time.Time
}

// workQueued is how long a turn given and not yet begun counts as running.
const workQueued = 2 * time.Minute

func (w *workTurns) gave(item, id string, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.last == nil {
		w.last = map[string]givenTurn{}
	}
	w.last[item] = givenTurn{id, at}
}

// busy: the orchestrator's last turn about the item runs, or waits to begin.
// Tasks and loops are not asked: a task's running round reads what came at
// its next one, and a loop's queue joins what waits.
func (rt *KarmaxRuntime) workBusy(to work.Owner, item string) bool {
	if to.Kind != work.Orchestrator {
		return false
	}
	w := &rt.work.turns
	w.mu.Lock()
	g, ok := w.last[item]
	w.mu.Unlock()
	if !ok {
		return false
	}
	t, found, err := rt.store.AgentTurnByEvent(g.id)
	switch {
	case err != nil:
		return false
	case found:
		return t.Status == store.TurnRunning
	}
	return time.Since(g.at) < workQueued
}
