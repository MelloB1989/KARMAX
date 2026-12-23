package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/selfcare"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workroute"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

const (
	workPoll  = 2 * time.Second
	workBatch = 100
	// gitloomCloud is the GitLoom client's own default, which it does not export.
	gitloomCloud = "https://api.gitloom.cloud"
	// workTries is how often one event is tried before the reader moves on.
	workTries = 3
	// workTooOld: after a long stop, older events are left alone. Old events
	// are never placed in bulk.
	workTooOld = 24 * time.Hour
	workGroup  = "workroute"
	workPlace  = "cursor"
)

// workHost holds the one engine of this process. Two would sweep, copy and
// count failures apart from each other.
type workHost struct {
	once   sync.Once
	engine *work.Engine
	asks   *workProposals // nil while the record is off
}

// workRecord is the record of live work, for everything in the daemon that
// reads or writes it. With KARMAX_WORK unset it is there and does nothing.
func (rt *KarmaxRuntime) workRecord() *work.Engine {
	h := &rt.work
	h.once.Do(func() {
		log := rt.log.Named("work")
		h.engine = work.New(rt.store, work.Options{Mode: work.ModeFromEnv(), Claims: work.ClaimsFromEnv(), Filter: workFilter, Log: log})
		if h.engine.Status().Mode == work.Off {
			return
		}
		h.asks = &workProposals{st: rt.store, svc: h.engine, log: log, now: time.Now, agent: rt.loopDefaultAgent,
			own: func(agentID, chatID string) bool {
				if rt.agents == nil {
					return false
				}
				a, ok := rt.agents.Get(agentID)
				return ok && a != nil && a.IsKnownOperatorChat(chatID)
			}}
	})
	return h.engine
}

// workAsks is how the operator is asked for what only they may change; nil
// while the record is off.
func (rt *KarmaxRuntime) workAsks() *workProposals {
	rt.workRecord()
	return rt.work.asks
}

// startWork places every event on a piece of work, beside the turns: nobody is
// woken, delayed or answered differently because of it. Without KARMAX_WORK it
// only sends GitLoom what was still queued when it was switched off.
func (rt *KarmaxRuntime) startWork(ctx context.Context) {
	svc, log := rt.workRecord(), rt.log.Named("work")
	if gl, ok := memory.GitLoomConfigFromEnv(defaultNamespace(rt.cfg)); ok {
		if gl.BaseURL == "" {
			gl.BaseURL = gitloomCloud
		}
		go work.NewCopier(svc, work.NewStateClient(gl.BaseURL, gl.Namespace+"-state", gl.APIKey)).Run(ctx)
	}
	st, asks := svc.Status(), rt.workAsks()
	if st.Mode == work.Off {
		return
	}
	if rt.api != nil {
		rt.api.SetWork(svc)
		rt.api.SetWorkAsk(asks.ask)
	}
	router := workroute.New(svc, rt.store, workroute.Options{
		Decide: rt.workDecider(log), Words: workWords(rt.store), Tell: rt.tellOutage,
		Model: strings.TrimSpace(os.Getenv("KARMAX_WORK_MODEL")), Log: log,
	})
	log.Info("placing events on work items", zap.String("mode", string(st.Mode)), zap.Int("calls_per_day", workroute.CallsPerDay))
	go router.Run(ctx)
	go everyMinute(ctx, rt.newSweeper().sweep)
	go everyMinute(ctx, asks.tick)
	go (&workReader{st: rt.store, route: router.Route, skipped: router.Skipped, log: log}).run(ctx)
}

func (rt *KarmaxRuntime) newSweeper() *workSweeper {
	svc := rt.workRecord()
	s := &workSweeper{svc: svc, alive: rt.workAlive, log: rt.log.Named("work")}
	if st := svc.Status(); st.Mode == work.On && st.Claims {
		s.hands = &workHands{get: svc.Get, st: rt.store, wake: rt.wakeAgent, tell: rt.tellOperator}
	}
	return s
}

func everyMinute(ctx context.Context, f func(context.Context)) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f(ctx)
		}
	}
}

// tellOutage says once that the decision model refuses the account, and once
// that it answers again. With the self-check on, a bill to pay is told by that:
// it hears of every call (selfcare.Called) and would say it a second time.
func (rt *KarmaxRuntime) tellOutage(_ context.Context, o workroute.Outage) error {
	at := func(t time.Time) string { return t.Local().Format("2 Jan 15:04") }
	switch {
	case !o.Until.IsZero():
		return rt.tellOperator("The decision model answers again, since "+at(o.Until),
			"It had stopped on "+at(o.Since)+": "+o.Reason+". What was missed is looked at again.")
	case o.Reason == workroute.NoCredits && rt.selfcare != nil && rt.selfcare.checker != nil:
		return nil
	}
	return rt.tellOperator("KARMAX needs you: the decision model refuses its account since "+at(o.Since),
		"It says "+o.Reason+". Until that is put right, events are sorted by plain facts only and messages are handled without its judgement.")
}

// tellOperator reaches them without asking a model whether it is urgent: the
// model may be what is down. The app keeps it whatever the channels do. One
// title is told once in a few hours, so the title has to name the occasion.
func (rt *KarmaxRuntime) tellOperator(title, text string) error {
	builtin.PushAppNotificationUrgent(rt.store, rt.loopDefaultAgent, "alert", title, text)
	// It reports nothing, so look: a full disk must not count as told.
	there, err := rt.store.NotifiedRecently(rt.loopDefaultAgent, "alert", title, time.Hour)
	if err == nil && !there {
		err = errors.New("the notification was not kept")
	}
	return err
}

// wakeAgent gives the default agent a turn. What it is about is data from
// KARMAX's own records, which strangers' messages are part of. The same id
// again is the same turn.
func (rt *KarmaxRuntime) wakeAgent(id, job, prompt, about string) error {
	ev := bus.NewEvent(bus.EventScheduledJob, rt.loopDefaultAgent, map[string]any{
		"job_id": job, "job_name": job, "agent_id": rt.loopDefaultAgent,
		"payload": map[string]any{"loop": job, "prompt": prompt + "\n\n" + safety.Fence("KARMAX's own records", about)},
	})
	if id != "" {
		ev.ID = id
	}
	return rt.bus.Publish(ev)
}

// workFilter masks secrets in what the record keeps. The full filter comes to
// internal/safety with the memory writes; it replaces this one here.
var workFilter = maskSecrets

// workDecider asks the decision model over a client of its own. The one that
// screens events pauses after a few failures, and routing's failures must not
// pause it.
func (rt *KarmaxRuntime) workDecider(log *zap.Logger) workroute.Decider {
	ev, err := reflex.New(rt.cfg.Reflex, log)
	if err != nil || ev == nil {
		log.Warn("no decision model; only facts put two events on one item", zap.Error(err))
		return nil
	}
	return func(ctx context.Context, state any, questions loopkit.Questions) (*loopkit.Decision, error) {
		encoded, err := json.Marshal(questions)
		if err != nil {
			return nil, err
		}
		qs, err := reflex.ParseQuestions(encoded)
		if err != nil {
			return nil, err
		}
		res, err := ev.Ask(ctx, state, qs)
		if ctx.Err() == nil {
			selfcare.Called(decisionModel, err)
		}
		if err != nil {
			return nil, err
		}
		return decisionOf(res), nil
	}
}

func workWords(st *store.Store) func(context.Context, string) (workroute.Event, bool) {
	return func(_ context.Context, id string) (workroute.Event, bool) {
		rec, ok, err := st.LogEventByID(id)
		if err != nil || !ok {
			return workroute.Event{}, false
		}
		ev, skip := workroute.FromBus(loggedEvent(rec))
		return ev, skip == ""
	}
}

func loggedEvent(rec store.LogEvent) bus.Event {
	return bus.Event{ID: rec.ID, Kind: bus.EventKind(rec.Kind), AgentID: rec.AgentID, Timestamp: rec.CreatedAt,
		Payload: rec.Payload, Meta: rec.Meta, Seq: rec.Seq}
}

// workReader follows the event log and keeps its own place. It is not a bus
// subscriber on purpose: the log is kept for as long as a subscriber has not
// read it, so one that was switched off would stop the pruning for ever.
type workReader struct {
	st    *store.Store
	route func(context.Context, workroute.Event) (workroute.Result, error)
	// skipped keeps why an event has no item.
	skipped func(ctx context.Context, id string, at time.Time, why workroute.Skip) error
	log     *zap.Logger
}

func (w *workReader) run(ctx context.Context) {
	t := time.NewTicker(workPoll)
	defer t.Stop()
	for {
		if err := w.catchUp(ctx); err != nil && ctx.Err() == nil {
			w.log.Warn("could not read the event log", zap.Error(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// catchUp places everything logged since the last time. The first time ever it
// only notes where the log ends.
func (w *workReader) catchUp(ctx context.Context) error {
	v, found, err := w.st.KVGet(workGroup, workPlace)
	if err != nil {
		return err
	}
	at, err := strconv.ParseInt(v, 10, 64)
	if !found || err != nil {
		if at, err = w.st.LogHead(store.DefaultWorkspace); err != nil {
			return err
		}
		return w.st.KVSet(workGroup, workPlace, strconv.FormatInt(at, 10), 0)
	}
	for ctx.Err() == nil {
		recs, err := w.st.LogEventsAfter(store.DefaultWorkspace, at, nil, workBatch) // a webhook may come under any kind
		if err != nil || len(recs) == 0 {
			return err
		}
		for _, rec := range recs {
			at = rec.Seq
			ev, skip := workroute.FromBus(loggedEvent(rec))
			if skip == workroute.Own && rec.Seq != recs[len(recs)-1].Seq {
				continue
			}
			w.place(ctx, rec, ev, skip)
			if ctx.Err() != nil {
				return nil // stopped halfway: the event is read again next time
			}
			if err := w.st.KVSet(workGroup, workPlace, strconv.FormatInt(at, 10), 0); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *workReader) place(ctx context.Context, rec store.LogEvent, ev workroute.Event, skip workroute.Skip) {
	if skip == workroute.Own || time.Since(rec.CreatedAt) > workTooOld {
		return
	}
	var err error
	for try := range workTries {
		if err = w.try(ctx, rec, ev, skip); err == nil || ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(try+1) * 200 * time.Millisecond):
		}
	}
	w.log.Warn("an event has no work item", zap.String("event", rec.ID), zap.String("kind", rec.Kind), zap.Error(err))
}

func (w *workReader) try(ctx context.Context, rec store.LogEvent, ev workroute.Event, skip workroute.Skip) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	if skip != "" {
		return w.skipped(ctx, rec.ID, rec.CreatedAt, skip)
	}
	_, err = w.route(ctx, ev)
	return err
}
