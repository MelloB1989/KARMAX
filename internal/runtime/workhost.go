package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workclaim"
	"github.com/MelloB1989/karmax/internal/workroute"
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
	asks   *workProposals  // nil while the record is off
	desk   *workclaim.Desk // nil unless claims are enforced (workdesk.go)
	ctx    context.Context // the daemon's, for what outlives a call
	turns  workTurns       // the turns given to the orchestrator, by item

	// With one actor (workone.go): place puts one event on its item now,
	// resolve names an event's item, fleet reaches fleet owners, and matters
	// bounds the sessions of matters.
	place   func(context.Context, bus.Event) (string, bool)
	resolve func(context.Context, bus.Event) string
	fleet   fleetFollowup
	matters *matterSessions
}

// workRecord is the record of live work, for everything in the daemon that
// reads or writes it. With KARMAX_WORK unset it is there and does nothing.
func (rt *KarmaxRuntime) workRecord() *work.Engine {
	h := &rt.work
	h.once.Do(func() {
		log := rt.log.Named("work")
		o := work.Options{Mode: work.ModeFromEnv(), Claims: work.ClaimsFromEnv(), Filter: workFilter, Log: log}
		if o.Mode != work.Off {
			o.Install = rt.installID()
		}
		h.engine = work.New(rt.store, o)
		if h.engine.Status().Mode == work.Off {
			return
		}
		if h.engine.Status().Mode == work.On && h.engine.Status().Claims {
			take, answer, sessions, unread := workOneOptions(os.Getenv)
			h.desk = workclaim.New(h.engine, rt.store, workclaim.Options{Hands: workOwners{rt}, Handled: rt.turnOf, Busy: rt.workBusy, Log: log,
				OneActor: true, TakeUp: take, AnswerWait: answer, UrgentWait: workUrgentWait(os.Getenv), BeginWait: workBeginWait(os.Getenv), Uptake: rt.workUptake, AtTheWire: func(o work.Owner) bool { return o.Kind == work.Orchestrator }})
			h.fleet = fleetFollowupFor()
			desk := h.desk
			comms.SetAnswerCheck(func(ctx context.Context, event, who, text string) (bool, string, string, error) {
				return desk.Speak(ctx, event, who, text)
			})
			if rt.harness != nil {
				h.matters = &matterSessions{max: sessions, close: rt.harness.CloseIfIdle}
			}
			workOneLog(log, take, answer, sessions, unread)
		}
		h.asks = &workProposals{st: rt.store, svc: h.engine, desk: h.desk, log: log, now: time.Now, agent: rt.loopDefaultAgent,
			own: rt.fromOperator, account: rt.operatorAccount, gap: rt.approvalGap}
	})
	return h.engine
}

// operatorAccount reports an account that is the operator's. The directory
// knows those on WhatsApp only; an id on another channel may look the same.
func (rt *KarmaxRuntime) operatorAccount(channel, id string) bool {
	return channel == "whatsapp" && id != "" && rt.who.IsOperator(id)
}

// approvalGap is why no message can prove to be the operator's, which a change
// to the record of work needs; "" when one can. It guards every
// approval, so it holds on an install with no WhatsApp channel too.
func (rt *KarmaxRuntime) approvalGap() string {
	switch {
	case os.Getenv("WHATSAPP_WEBHOOK_SECRET") == "":
		return "WHATSAPP_WEBHOOK_SECRET is not set, so anybody who reaches the webhook can write as the operator; set it for KARMAX and as the bridge's --secret"
	case !slices.ContainsFunc(builtin.OperatorChats(), func(chat string) bool {
		return !strings.HasSuffix(chat, "@g.us") && rt.who.IsOperator(chat)
	}):
		return "WHATSAPP_OPERATOR_CHATS names no number of the operator's own"
	}
	return ""
}

// approvalTrouble is the approvalGap worth telling: "" on an install with no
// WhatsApp channel, where no message is taken for an approval at all.
func (rt *KarmaxRuntime) approvalTrouble() string {
	if rt.cfg == nil || !slices.ContainsFunc(rt.cfg.Comms.Channels, func(ch config.ChannelConfig) bool {
		return ch.Type == "whatsapp"
	}) {
		return ""
	}
	return rt.approvalGap()
}

// workAsks is how the operator is asked for what only they may change; nil
// while the record is off.
func (rt *KarmaxRuntime) workAsks() *workProposals {
	rt.workRecord()
	return rt.work.asks
}

// startWork places every event on a piece of work, beside the turns: nobody is
// woken, delayed or answered differently because of it. Only lanes, with the
// record on, wait to hear the item (itemResolver). Without KARMAX_WORK it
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
		rt.api.SetWorkGap(rt.approvalTrouble)
		rt.api.SetWorkWords(workWords(rt.store), workFilter)
	}
	if gap := rt.approvalTrouble(); gap != "" {
		log.Warn("nobody can approve a change to the record of work: " + gap)
	}
	policy, unread := workPolicy(os.Getenv)
	if len(unread) > 0 {
		log.Warn("work: settings that cannot be read are left as tuned", zap.Strings("settings", unread))
	}
	if idle := workIdle(policy, st.Claims && rt.workDesk().On()); len(idle) > 0 {
		log.Warn("work: settings that do nothing as set", zap.Strings("settings", idle))
		if rt.api != nil {
			rt.api.SetWorkIdle(idle)
		}
	}
	router := workroute.New(svc, rt.store, workroute.Options{
		Decide: rt.workDecider(log), Words: workWords(rt.store), Filter: workFilter,
		Model: strings.TrimSpace(os.Getenv("KARMAX_WORK_MODEL")), Log: log, Policy: policy,
	})
	log.Info("placing events on work items", zap.String("mode", string(st.Mode)), zap.Int("calls_per_day", workroute.CallsPerDay))
	if st.Mode == work.On && rt.agents != nil {
		for _, a := range rt.agents.List() {
			a.SetItemResolver(itemResolver(router.Route, log))
			if rt.oneActor() {
				a.SetMatterOf(rt.matterOf)
				a.SetAnswering(true)
				a.SetWorkNote(rt.workNote)
			}
		}
	}
	go router.Run(ctx)
	go everyMinute(ctx, asks.tick)
	reader := &workReader{st: rt.store, route: router.Route, skipped: router.Skipped, log: log}
	sweep := rt.newSweeper().sweep
	if desk := rt.workDesk(); desk.On() {
		rt.work.ctx = ctx
		firsts := &workFirsts{desk: desk, svc: svc, rt: rt, now: time.Now}
		reader.placed = firsts.arrived
		rt.work.place = workPlacer(router.Route, firsts.arrived)
		rt.work.resolve = itemResolver(router.Route, log)
		go workBeat(ctx, desk, log, func(ctx context.Context) {
			// In this order: a turn that ended well is no dead owner, and what a
			// dead one was still to be told goes to the next.
			err := firsts.tick(ctx)
			sweep(ctx)
			if err = errors.Join(err, desk.Tick(ctx)); err != nil && ctx.Err() == nil {
				log.Warn("work: not every owner could be told; trying again", zap.Error(err))
			}
		})
	} else {
		go everyMinute(ctx, sweep)
	}
	go reader.run(ctx)
}

// itemWait is how long a turn waits to hear which item its event is on.
const itemWait = 8 * time.Second

// itemResolver tells the lanes which item an event is on: the one the router
// chose, by asking the router itself. The reader comes to the event later and
// gets the same answer without a question. In shadow no turn waits for this.
// An event the router could not decide about is on no item here.
func itemResolver(route func(context.Context, workroute.Event) (workroute.Result, error), log *zap.Logger) func(context.Context, bus.Event) string {
	return func(ctx context.Context, evt bus.Event) string {
		ev, skip := workroute.FromBus(evt)
		if skip != "" {
			return ""
		}
		ctx, cancel := context.WithTimeout(ctx, itemWait)
		got := make(chan string, 1)
		go func() {
			defer cancel()
			defer func() {
				if p := recover(); p != nil {
					log.Error("placing an event for its turn panicked", zap.String("event", evt.ID), zap.Any("panic", p))
					got <- ""
				}
			}()
			r, err := route(ctx, ev)
			if err != nil {
				log.Warn("a turn starts without its event's work item", zap.String("event", evt.ID), zap.Error(err))
			}
			if r.Decision.How == workroute.Undecided {
				// Nothing said which work it is on: its new item is no reason
				// to part it from the messages it came with.
				got <- ""
				return
			}
			got <- r.Placed.Item.ID
		}()
		select {
		case item := <-got:
			return item
		case <-ctx.Done(): // another event of the company may hold the router
			select {
			case item := <-got:
				return item
			default:
				return ""
			}
		}
	}
}

func (rt *KarmaxRuntime) newSweeper() *workSweeper {
	svc := rt.workRecord()
	s := &workSweeper{svc: svc, alive: rt.workAlive, log: rt.log.Named("work")}
	if st := svc.Status(); st.Mode == work.On && st.Claims {
		s.hands = &workHands{told: svc.MarkTold, wake: rt.wakeAgent, tell: rt.tellOperator, stop: rt.workDesk().Displaced}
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

// tellPaired tells the operator of a phone that was just paired, in their own
// chat where one is known: whoever holds the full token can pair one, and it
// speaks as the operator. No policy and no model decides whether it is worth
// saying, and pairing does not wait for it.
func (rt *KarmaxRuntime) tellPaired(d store.Device) {
	id := d.ID[:min(8, len(d.ID))]
	title := fmt.Sprintf("A new phone was paired with KARMAX: %q (%s).", d.Name, id)
	text := "It can chat as you now, and can approve things from " + d.CreatedAt.Add(api.NewPhoneWait).Local().Format("2 Jan 15:04") +
		". If it is not yours, remove it: karmax device revoke " + id
	builtin.PushAppNotificationQuiet(rt.store, rt.loopDefaultAgent, "alert", title, text)
	if rt.reportOperator == nil {
		rt.log.Warn("a phone was paired and no chat of the operator's is known to say so in", zap.String("device", id))
		return
	}
	go func() {
		full := title + " " + text
		if _, err := rt.deliverWith(store.Delivery{Key: "paired:" + d.ID, Content: full}, func() error { return rt.reportOperator(full) }); err != nil {
			rt.log.Error("could not tell the operator of a new phone", zap.String("device", id), zap.Error(err))
		}
	}()
}

// wakeAgent gives the default agent a turn. What it is about is data from
// KARMAX's own records, which strangers' messages are part of. The same id
// again is the same turn.
func (rt *KarmaxRuntime) wakeAgent(id, job, prompt, about string) error {
	return rt.wakeAgentOn(id, job, prompt, about, "")
}

// wakeAgentOn is wakeAgent for a turn that answers an event as its owner
// (workone.go): answers is the event's key, "" for none.
func (rt *KarmaxRuntime) wakeAgentOn(id, job, prompt, about, answers string) error {
	payload := map[string]any{
		"job_id": job, "job_name": job, "agent_id": rt.loopDefaultAgent,
		"payload": map[string]any{"loop": job, "prompt": prompt + "\n\n" + safety.Fence("KARMAX's own records", about)},
	}
	if answers != "" {
		payload[agent.WorkAnswersKey] = answers
	}
	ev := bus.NewEvent(bus.EventScheduledJob, rt.loopDefaultAgent, payload).By(bus.CauseSetter)
	if id != "" {
		ev.ID = id
	}
	return rt.bus.Publish(ev)
}

// workFilter masks secrets in what the record keeps. What is sent to the
// decision model is masked harder, where every call passes (internal/reflex).
var workFilter = safety.Mask

// workDecider asks the decision model as routing: jevgate says which other uses
// come before it.
func (rt *KarmaxRuntime) workDecider(log *zap.Logger) workroute.Decider {
	if rt.reflex == nil {
		log.Warn("no decision model; only facts put two events on one item")
		return nil
	}
	return rt.decide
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
	// placed hears of each event that was put on an item; nil for nobody.
	placed func(ctx context.Context, ev workroute.Event, got workroute.Result)
	log    *zap.Logger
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
	// Read first: such a write fails at once while another process holds the
	// database, instead of holding up every write of this one until it is free.
	keep := func(at int64) error {
		return w.st.WorkTx(func(t *store.WorkTx) error {
			if _, _, err := t.KVGet(workGroup, workPlace); err != nil {
				return err
			}
			return t.KVSet(workGroup, workPlace, strconv.FormatInt(at, 10), 0)
		})
	}
	at, err := strconv.ParseInt(v, 10, 64)
	if !found || err != nil {
		if at, err = w.st.LogHead(store.DefaultWorkspace); err != nil {
			return err
		}
		return keep(at)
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
			if err := keep(at); err != nil {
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
		if errors.Is(err, work.ErrInstall) {
			w.log.Debug("another KARMAX places events", zap.String("event", rec.ID))
			return // status and doctor say so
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
	got, err := w.route(ctx, ev)
	if err == nil && w.placed != nil && got.Placed.Item.ID != "" {
		w.placed(ctx, ev, got)
	}
	return err
}
