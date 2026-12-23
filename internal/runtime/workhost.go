package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workroute"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

const (
	workPoll  = 2 * time.Second
	workBatch = 100
	workSweep = time.Minute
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

// startWork places every event on a piece of work, beside the turns: nobody is
// woken, delayed or answered differently because of it. Without KARMAX_WORK it
// only sends GitLoom what was still queued when it was switched off.
func (rt *KarmaxRuntime) startWork(ctx context.Context) {
	mode, log := work.ModeFromEnv(), rt.log.Named("work")
	svc := work.New(rt.store, work.Options{Mode: mode, Claims: work.ClaimsFromEnv(), Filter: workFilter, Log: log})
	if gl, ok := memory.GitLoomConfigFromEnv(defaultNamespace(rt.cfg)); ok {
		if gl.BaseURL == "" {
			gl.BaseURL = gitloomCloud
		}
		go work.NewCopier(svc, work.NewStateClient(gl.BaseURL, gl.Namespace+"-state", gl.APIKey)).Run(ctx)
	}
	if mode == work.Off {
		return
	}
	if rt.api != nil {
		rt.api.SetWork(svc)
	}
	router := workroute.New(svc, rt.store, workroute.Options{
		Decide: rt.workDecider(log), Words: workWords(rt.store),
		Model: strings.TrimSpace(os.Getenv("KARMAX_WORK_MODEL")), Log: log,
	})
	log.Info("placing events on work items", zap.String("mode", string(mode)), zap.Int("calls_per_day", workroute.CallsPerDay))
	go router.Run(ctx)
	go (&workSweeper{svc: svc, alive: rt.workAlive, log: log}).run(ctx, workSweep)
	go (&workReader{st: rt.store, route: router.Route, skipped: router.Skipped, log: log}).run(ctx)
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
