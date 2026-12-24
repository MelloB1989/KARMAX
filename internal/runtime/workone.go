package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workclaim"
	"github.com/MelloB1989/karmax/internal/workroute"
)

// One matter, one actor. With KARMAX_WORK=on and KARMAX_WORK_CLAIMS=1 exactly
// one of an item's owner and today's route acts on each event (see
// workclaim/actor.go); this file is the runtime's side of it: the router asks
// before it opens a turn, a matter the orchestrator owns gets a session of its
// own, and a fleet owner is reached as fleetd's follow-up. Without claims none
// of it runs, and nothing is read or written.
//
//	KARMAX_WORK_TAKE_UP=30m      how long an owner has to take up news that asks nothing
//	KARMAX_WORK_ANSWER_WAIT=10m  how long a person who asked waits for the owner; then today's route answers
//	KARMAX_WORK_SESSIONS=4       how many sessions of matters may live at once; 0: none, every turn in the main one

const workSessionsDefault = 4

// workOneOptions are the limits above. A value that cannot be read is left at
// its default and named.
func workOneOptions(get func(string) string) (take, answer time.Duration, sessions int, unread []string) {
	dur := func(k string) time.Duration {
		v := strings.TrimSpace(get(k))
		if v == "" {
			return 0
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			unread = append(unread, k)
			return 0
		}
		return d
	}
	take, answer, sessions = dur("KARMAX_WORK_TAKE_UP"), dur("KARMAX_WORK_ANSWER_WAIT"), workSessionsDefault
	if v := strings.TrimSpace(get("KARMAX_WORK_SESSIONS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			unread = append(unread, "KARMAX_WORK_SESSIONS")
		} else {
			sessions = n
		}
	}
	return take, answer, sessions, unread
}

// workUrgentWait is KARMAX_WORK_URGENT_WAIT (default 2m): how long an owner
// has for what the screen or the source calls urgent.
func workUrgentWait(get func(string) string) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(get("KARMAX_WORK_URGENT_WAIT")))
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

// oneActor reports that the router asks who acts.
func (rt *KarmaxRuntime) oneActor() bool {
	d := rt.workDesk()
	return d != nil && d.On() && d.OneActor()
}

// workActs is asked by the router before it opens a turn for an event: false
// when the event's owner acts on it and today's route stays silent. What the
// daemon reads, stores and remembers of the event goes on either way: those
// are not turns. The operator's own talk with KARMAX is always today's route's.
func (rt *KarmaxRuntime) workActs(a *agent.Agent, evt bus.Event) bool {
	if !rt.oneActor() || evt.Kind == bus.EventScheduledJob || evt.Kind == bus.EventTimerFired {
		return true
	}
	if a != nil && (a.InOperatorChat(evt) || a.FromOperator(evt)) {
		return true
	}
	desk := rt.workDesk()
	ctx := rt.workCtx()
	v := desk.Turn(ctx, evt.ID)
	if v == workclaim.Undecided {
		// Not placed yet: the reader polls the log, the router does not wait
		// for it. Placed here, and Arrived writes who acts, in one step.
		item, placed := rt.work.placeNow(ctx, evt)
		if !placed {
			return true // no matter: as it always was
		}
		if v = desk.Turn(ctx, evt.ID); v == workclaim.Undecided {
			v = desk.Claim(ctx, item, evt.ID, evt.ID, "nobody owns it")
		}
	}
	return v != workclaim.Silent
}

// RouteActs gives an event back to today's route after its first turn was
// silent: the owner could not be reached, or let the promise lapse. The turn
// is told why, so it can name the owner.
func (o workOwners) RouteActs(ctx context.Context, item, event, log, why string) error {
	if log == "" {
		log = event
	}
	rec, found, err := o.rt.store.LogEventByID(log)
	if err != nil {
		return err
	}
	if found && rec.AgentID != "" {
		return o.rt.routeToAgent(loggedEvent(rec))
	}
	// No agent's turn of its own (a loop's event, or one no longer logged):
	// the orchestrator gets it, once, as it did before.
	return o.rt.wakeAgent("work-route-"+event, "work-item", "This was for "+why+". It is yours to deal with now; name them. "+
		"Read it first: `karmax work show "+item+"`.", "item "+item+", event "+event)
}

// workNote is what a turn of today's route is told when it answers for an
// owner: from the stored row, never from the event.
func (rt *KarmaxRuntime) workNote(evt bus.Event) string {
	if !rt.oneActor() {
		return ""
	}
	r, err := rt.workDesk().Who(evt.ID)
	if err != nil || r.Who != workclaim.WhoRoute || r.Owner == "" {
		return ""
	}
	return "This is yours to answer now: " + r.Why + ". It is about work item " + r.Item +
		" (`karmax work show " + r.Item + "`). Say briefly that the one who has this work could not answer in time; promise nothing for them."
}

// placeNow puts one event on its item now, as the reader would, and tells the
// desk: the item it is on, and whether it is on one.
func (h *workHost) placeNow(ctx context.Context, evt bus.Event) (string, bool) {
	if h.place == nil {
		return "", false
	}
	return h.place(ctx, evt)
}

// matterSessions bounds how many sessions of matters live at once. A matter
// beyond the bound waits for an idle one to close; when none is idle its turn
// goes to the agent's main session, as every turn did before.
type matterSessions struct {
	mu    sync.Mutex
	max   int
	order []string // by last use, oldest first
	close func(key string) bool
}

// admit says whether key may have its own session now.
func (m *matterSessions) admit(key string) bool {
	if m == nil || m.max <= 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, k := range m.order {
		if k == key {
			m.order = append(append(m.order[:i:i], m.order[i+1:]...), key)
			return true
		}
	}
	for len(m.order) >= m.max {
		closed := false
		for i, k := range m.order {
			if m.close(k) {
				m.order, closed = append(m.order[:i:i], m.order[i+1:]...), true
				break
			}
		}
		if !closed {
			return false
		}
	}
	m.order = append(m.order, key)
	return true
}

// matterKey is the session a matter's turns go to.
func matterKey(agentKey, item string) string { return agentKey + "/work/" + item }

// matterOf is the matter an event's turn belongs in, when it has a session of
// its own: an item the orchestrator owns, with one actor on.
func (rt *KarmaxRuntime) matterOf(ctx context.Context, evt bus.Event) string {
	if !rt.oneActor() {
		return ""
	}
	item, _ := evt.Payload["work_item"].(string)
	if item == "" {
		if p, ok := evt.Payload["payload"].(map[string]any); ok {
			item, _ = p["work_item"].(string)
		}
	}
	if item == "" && rt.work.resolve != nil {
		item = rt.work.resolve(ctx, evt)
	}
	if item == "" {
		return ""
	}
	it, err := rt.workRecord().Get(ctx, item)
	if err != nil || it.Owner.Kind != work.Orchestrator || !it.Status.Live() {
		return ""
	}
	return it.ID
}

// fleetFollowup reaches an owner that is a fleet task, as fleetctl's follow-up
// does; fleetd keeps it until the agent can take it, so it never goes into a
// turn that is typing or asking. nil without fleetctl.
type fleetFollowup interface {
	Followup(ctx context.Context, task, from, text string) error
	// Thread is the texts of a task's messages so far.
	Thread(ctx context.Context, task string) ([]string, error)
}

type fleetctlFollowup struct{ desk *fleetDesk }

func (f fleetctlFollowup) Followup(ctx context.Context, task, from, text string) error {
	_, err := f.desk.run(ctx, "followup", "--from", from, "--", task, text)
	return err
}

func (f fleetctlFollowup) Thread(ctx context.Context, task string) ([]string, error) {
	raw, err := f.desk.run(ctx, "result", task, "--json")
	if err != nil {
		return nil, err
	}
	var r struct {
		Reports []struct {
			Text string `json:"text"`
		} `json:"reports"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(r.Reports))
	for _, m := range r.Reports {
		out = append(out, m.Text)
	}
	return out, nil
}

// fleetTried is where a follow-up is written down before it is sent, so a
// crash before the delivery is over does not send it twice.
const fleetTried = "work-fleet-tried"

// fleetFollowupFor is how the runtime finds the fleet; tests have none.
var fleetFollowupFor = newFleetFollowup

func newFleetFollowup() fleetFollowup {
	d, ok := newFleetDesk().(*fleetDesk)
	if !ok || d == nil {
		return nil
	}
	return fleetctlFollowup{d}
}

// giveFleet gives a fleet owner its news as a follow-up of its task.
func (rt *KarmaxRuntime) giveFleet(ctx context.Context, to work.Owner, m workclaim.Message) error {
	f := rt.work.fleet
	if f == nil || len(to.Sessions) == 0 || m.Kind == workclaim.Stop {
		return workclaim.ErrNoWay
	}
	task := to.Sessions[len(to.Sessions)-1]
	mark := "[karmax delivery " + m.ID + "]"
	text := m.Words() + "\n\nRead it first: `karmax work show " + m.Item + "`."
	if o := m.Origin(); o != "" {
		text += "\n\n" + o
	}
	text += "\n\n" + mark
	// Tried before (a crash came between the send and its record): look for
	// it in the task's messages. If fleetd cannot say, once is better than
	// twice: it is not sent again, and today's route acts, naming the owner.
	if _, tried, err := rt.store.KVGet(fleetTried, m.ID); err != nil {
		return err
	} else if tried {
		thread, err := f.Thread(ctx, task)
		if err != nil {
			rt.log.Warn("work: fleetd could not say whether a follow-up arrived; it is not sent twice", zap.String("delivery", m.ID), zap.Error(err))
			return fmt.Errorf("%w: fleetd could not say whether %s arrived", workclaim.ErrNoWay, m.ID)
		}
		for _, t := range thread {
			if strings.Contains(t, mark) {
				return nil // it arrived
			}
		}
	}
	if err := rt.store.KVSet(fleetTried, m.ID, task, 7*24*time.Hour); err != nil {
		return err
	}
	return f.Followup(ctx, task, "karmax", text)
}

// workOneLog says once at start what one actor runs with.
func workOneLog(log *zap.Logger, take, answer time.Duration, sessions int, unread []string) {
	if len(unread) > 0 {
		log.Warn("work: settings that cannot be read are left as they were", zap.Strings("settings", unread))
	}
	log.Info("work: one actor per event", zap.Duration("take_up", take), zap.Duration("answer_wait", answer), zap.Int("sessions", sessions))
}

// workPlacer places one event now, as the reader does.
func workPlacer(route func(context.Context, workroute.Event) (workroute.Result, error), arrived func(context.Context, workroute.Event, workroute.Result)) func(context.Context, bus.Event) (string, bool) {
	return func(ctx context.Context, evt bus.Event) (string, bool) {
		ev, skip := workroute.FromBus(evt)
		if skip != "" {
			return "", false
		}
		got, err := route(ctx, ev)
		if err != nil || got.Placed.Item.ID == "" {
			return "", false
		}
		arrived(ctx, ev, got)
		return got.Placed.Item.ID, true
	}
}

var _ = os.Getenv

// arrivalOf fills in for the desk who handles an event today, whether somebody
// waits for an answer, and where it came from and where an answer goes.
func (rt *KarmaxRuntime) arrivalOf(a *workclaim.Arrival, ev workroute.Event) {
	a.Handler = work.Actor{Kind: work.Orchestrator, Session: ev.BusID}
	a.From, a.Where = ev.From, ev.Where
	if len(ev.Arrival.Chats) > 0 {
		a.Chat = ev.Arrival.Chats[0]
	}
	if ev.InThread && len(ev.ReplyTo) > 0 {
		a.Thread = ev.ReplyTo[0]
	}
	if rec, found, err := rt.store.LogEventByID(ev.BusID); err == nil && found {
		evt := loggedEvent(rec)
		a.FromOperator = rt.fromOperator(evt)
		a.Urgent = evt.Kind == bus.EventSystemCritical
		if ag, ok := rt.agents.Get(evt.AgentID); ok && ag != nil && ag.Urgent(evt) {
			a.Urgent = true // what the screen or the source says
		}
	}
	a.Person = !a.FromOperator && ev.MessageID != "" && a.Chat != "" && asksSomething(ev.Text, ev.Where)
}

// asksSomething: a message somebody waits for an answer to. A direct chat
// always; elsewhere a question.
func asksSomething(text, where string) bool {
	return strings.Contains(where, " dm chat ") || strings.Contains(text, "?")
}

// matterSession is the session a turn goes to: its matter's own when it has
// one and the bound lets it live; else, and for a question that could not
// wait for it, a one-off session of the matter's (its record only, no
// history), closed after the turn. Never the agent's main session.
func (rt *KarmaxRuntime) matterSession(ctx context.Context, key string) string {
	item := agent.MatterOf(ctx)
	if item == "" || !rt.oneActor() {
		return key
	}
	k := matterKey(key, item)
	if !agent.MatterOnce(ctx) && rt.work.matters.admit(k) {
		return k
	}
	return k + matterOnceMark + strconv.FormatInt(time.Now().UnixNano(), 36)
}

// matterOnceMark is in the key of a one-off session of a matter.
const matterOnceMark = "/once/"

// oneOff reports a one-off session's key: closed after its turn.
func oneOff(key string) bool { return strings.Contains(key, matterOnceMark) }

// answersOf is the key of the event news asks its owner to answer; "" when
// it is for information, or not about one event.
func answersOf(m workclaim.Message) string {
	if m.Kind != workclaim.Event || m.Info || m.Event == "" {
		return ""
	}
	return workclaim.TurnKey(m.Event, m.Log)
}
