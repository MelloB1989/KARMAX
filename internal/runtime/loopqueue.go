package runtime

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Events that arrive while a loop is already running.
//
// The single-flight lease exists because a four-minute run on a two-minute
// schedule used to pile up and answer the same WhatsApp message twice. For a
// SCHEDULE that guard is free: skipping a tick loses nothing, because the next
// tick does the same work.
//
// For an EVENT it was destroying data. The trigger carries a message that
// exists nowhere else in the pipeline — the bus offset has already advanced —
// so returning early threw it away permanently. On the worst day that was 1559
// dropped WhatsApp messages, and the failure the operator saw was an assistant
// they had tagged by name sitting silent.
//
// So an event waits instead. One pending trigger per conversation, latest
// winning: two messages in one chat while a pass is in flight become one
// follow-up pass, which is what the lease was protecting against in the first
// place, while two messages in different chats both survive.

// maxPendingPerLoop bounds the queue. A loop far enough behind that this many
// distinct conversations are waiting has a problem no queue fixes, and an
// unbounded map here would be a way to run the daemon out of memory.
const maxPendingPerLoop = 256

// pendingTriggers holds what arrived during a run.
type pendingTriggers struct {
	mu     sync.Mutex
	byLoop map[string]map[string]queuedRun
	order  map[string][]string

	// quiet holds the conversations waiting to go quiet (startWhenQuiet).
	quiet map[string]*quietWait
	clock func() time.Time
	after func(time.Duration, func()) (stop func())
}

// queuedRun is a run waiting for its loop: what woke it, and which attempt on
// which execution it is ("" when its row, or a new one, says).
type queuedRun struct {
	loopkit.Trigger
	attempt   int
	execution string
	at        time.Time // when its trigger was recorded
}

// waitingRun is a run as the queue keeps it.
func (rt *KarmaxRuntime) waitingRun(loop string, t loopkit.Trigger, attempt int, execution string) queuedRun {
	r := queuedRun{Trigger: t, attempt: attempt, execution: execution, at: time.Now()}
	if key := triggerKey(loop, t); key != "" && rt.store != nil {
		if row, found, err := rt.store.GetLoopTrigger(key); err == nil && found {
			r.at = row.CreatedAt
		}
	}
	return r
}

// noteQueued records that a run's trigger waits for its loop.
func (rt *KarmaxRuntime) noteQueued(loop string, t loopkit.Trigger, attempt int) {
	key := triggerKey(loop, t)
	if key == "" || rt.store == nil {
		return
	}
	if err := rt.store.QueueLoopTrigger(key, attempt); err != nil {
		rt.log.Warn("could not record that a loop trigger waits", zap.String("loop", loop), zap.Error(err))
	}
}

// quietWait is a conversation that has not gone quiet yet.
type quietWait struct {
	first  time.Time
	latest loopkit.Trigger
	stop   func()
}

func newPendingTriggers() *pendingTriggers {
	return &pendingTriggers{
		byLoop: make(map[string]map[string]queuedRun),
		order:  make(map[string][]string),
		quiet:  make(map[string]*quietWait),
		clock:  time.Now,
		after: func(d time.Duration, f func()) func() {
			t := time.AfterFunc(d, f)
			return func() { t.Stop() }
		},
	}
}

// maxLoopQuiet bounds how long a conversation that never goes quiet waits.
const maxLoopQuiet = time.Minute

// loopQuiet reads KARMAX_COALESCE_LOOPS: how long a chat must be silent before
// a loop runs for it. Unset, or anything but a positive duration, is off.
func loopQuiet() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(os.Getenv("KARMAX_COALESCE_LOOPS")))
	if err != nil || d < 0 {
		return 0
	}
	return d
}

// startWhenQuiet runs a loop for an event it has recorded. With
// KARMAX_COALESCE_LOOPS set, a chat's messages wait until the chat has been
// quiet that long, and one pass answers them: the latest starts it, and
// finishing it closes the ones before, as when they queue behind a run. The
// operator's own chat and urgent events do not wait, and take what was waiting
// with them. While it waits a trigger is pending on disk, so a crash replays it.
func (rt *KarmaxRuntime) startWhenQuiet(ctx context.Context, l loopkit.Loop, t loopkit.Trigger) {
	quiet, key := loopQuiet(), conversationOf(t)
	if quiet == 0 || t.Kind != loopkit.TriggerEvent || strings.HasPrefix(key, "event:") {
		go rt.runLoopDurable(ctx, l, t, 1)
		return
	}
	run := func(t loopkit.Trigger) {
		if ctx.Err() != nil {
			return // stopping: its row is still pending, and the next start replays it
		}
		rt.runLoopDurable(ctx, l, t, 1)
	}
	if rt.neverWaits(t) {
		rt.pending.dropQuiet(l.Name, key)
		go run(t)
		return
	}
	rt.pending.whenQuiet(l.Name, key, t, quiet, run)
}

// neverWaits reports an event urgent at its source, or the operator's own in
// one of their chats: what they write in somebody else's waits with the rest.
func (rt *KarmaxRuntime) neverWaits(t loopkit.Trigger) bool {
	if urgent, _ := t.Payload["urgent"].(bool); urgent {
		return true
	}
	k := &loopKit{rt: rt, agentID: rt.loopDefaultAgent, trigger: t}
	return k.inOperatorsOwnChat() && k.triggerFromOperator()
}

// whenQuiet runs run with the latest trigger once the conversation is quiet,
// or has waited maxLoopQuiet.
func (p *pendingTriggers) whenQuiet(loop, key string, t loopkit.Trigger, quiet time.Duration, run func(loopkit.Trigger)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	id, now := loop+"\x00"+key, p.clock()
	w := p.quiet[id]
	if w == nil {
		w = &quietWait{first: now}
		p.quiet[id] = w
	} else {
		w.stop()
	}
	w.latest = t
	wait := quiet
	if left := w.first.Add(maxLoopQuiet).Sub(now); left < wait {
		wait = left
	}
	w.stop = p.after(wait, func() {
		p.mu.Lock()
		if p.quiet[id] != w || w.latest.Payload["event_id"] != t.Payload["event_id"] {
			p.mu.Unlock()
			return // a later message took over as this fired
		}
		delete(p.quiet, id)
		p.mu.Unlock()
		run(t)
	})
}

func (p *pendingTriggers) dropQuiet(loop, key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w := p.quiet[loop+"\x00"+key]; w != nil {
		w.stop()
		delete(p.quiet, loop+"\x00"+key)
	}
}

// add records a trigger to run once the loop is free, reporting whether it was
// kept. Of two triggers for one conversation the later recorded stays, whichever
// asks last: finishing it closes the earlier one, and not the reverse.
func (p *pendingTriggers) add(loop string, r queuedRun) bool {
	key := conversationOf(r.Trigger)

	p.mu.Lock()
	defer p.mu.Unlock()

	queue, ok := p.byLoop[loop]
	if !ok {
		queue = make(map[string]queuedRun)
		p.byLoop[loop] = queue
	}
	if have, already := queue[key]; already {
		if have.at.After(r.at) {
			return true
		}
	} else {
		if len(queue) >= maxPendingPerLoop {
			return false
		}
		p.order[loop] = append(p.order[loop], key)
	}
	// Latest wins: the newer message is the one worth answering, and the pass
	// re-reads the thread anyway.
	queue[key] = r
	return true
}

// take removes and returns everything waiting for a loop, oldest conversation
// first so a chat that has waited longest is not starved by a busier one.
func (p *pendingTriggers) take(loop string) []queuedRun {
	p.mu.Lock()
	defer p.mu.Unlock()

	queue := p.byLoop[loop]
	if len(queue) == 0 {
		delete(p.byLoop, loop)
		delete(p.order, loop)
		return nil
	}
	out := make([]queuedRun, 0, len(queue))
	for _, key := range p.order[loop] {
		if t, ok := queue[key]; ok {
			out = append(out, t)
		}
	}
	delete(p.byLoop, loop)
	delete(p.order, loop)
	return out
}

// waiting reports how many conversations are queued, for the status view.
func (p *pendingTriggers) waiting(loop string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.byLoop[loop])
}

// conversationOf decides what coalesces with what.
//
// Two messages in one chat must not produce two replies — that is the whole
// reason the lease is here. Two messages in different chats have no such
// relationship and must both be answered. An event in no conversation is only
// ever itself.
//
// Nor does a run woken from a wait coalesce with anything: it carries on work
// already begun, which no later message's pass would finish.
func conversationOf(t loopkit.Trigger) string {
	if id := payloadString(t.Payload, "event_id"); store.IsResumeEventID(id) {
		return "event:" + id
	}
	if c, ok := bus.ConversationOf(bus.Event{Payload: t.Payload}); ok {
		source, _ := t.Payload["source"].(string)
		account, _ := t.Payload["account"].(string)
		return c.Key() + "|" + source + ":" + strings.ToLower(account) + addressedBy(t.Payload)
	}
	for _, key := range []string{"channel_id", "chat_id", "chat"} {
		if id, _ := t.Payload[key].(string); id != "" {
			return key + ":" + id + addressedBy(t.Payload)
		}
	}
	if id := payloadString(t.Payload, "event_id"); id != "" {
		return "event:" + id
	}
	return "event:" + uuid.NewString()
}

// addressedBy keeps a group message that speaks to the assistant from being replaced by later chatter.
func addressedBy(p map[string]any) string {
	mentions, _ := p["mentions_me"].(bool)
	quoted, _ := p["quoted_is_from_me"].(bool)
	if mentions || quoted {
		return toMe + payloadString(p, "sender_id")
	}
	// A source's event keeps its own fields under data.
	data, _ := p["data"].(map[string]any)
	for _, field := range []string{"mentions_me", "mentioned"} {
		if yes, _ := data[field].(bool); yes {
			for _, who := range []string{"sender", "user"} {
				if sender := payloadString(data, who); sender != "" {
					return toMe + sender
				}
			}
			return toMe
		}
	}
	return ""
}

// toMe marks the key of a message that speaks to the assistant.
const toMe = "|to-me:"

func payloadString(p map[string]any, field string) string {
	s, _ := p[field].(string)
	return s
}

// drainPending runs whatever queued up while a loop held the lease.
//
// Recursion is deliberate and safe: each drained trigger takes the lease in
// turn, and anything arriving during THAT run queues behind it again. The
// queue is emptied before the runs start, so a loop that is permanently busy
// cannot build a chain that never unwinds.
func (rt *KarmaxRuntime) drainPending(parent context.Context, l loopkit.Loop) {
	waiting := rt.pending.take(l.Name)
	if len(waiting) == 0 {
		return
	}
	if parent.Err() != nil {
		rt.log.Warn("dropping queued events because the daemon is shutting down",
			zap.String("loop", l.Name), zap.Int("events", len(waiting)))
		return
	}
	rt.log.Info("running events that arrived while the loop was busy",
		zap.String("loop", l.Name), zap.Int("events", len(waiting)))

	for _, r := range waiting {
		t := r.Trigger
		// Waiting behind long runs can age a message past the point where
		// answering it helps anyone.
		if queuedTooLong(t) {
			rt.log.Warn("dropped a queued event that went stale while waiting",
				zap.String("loop", l.Name), zap.String("conversation", conversationOf(t)))
			rt.markTrigger(l.Name, t, store.LoopTriggerDone, false)
			continue
		}
		go rt.runLoopOn(parent, l, t, r.attempt, r.execution)
	}
}

// payloadEventAt carries an event's own time through a loop trigger.
const payloadEventAt = "event_at"

// queuedTooLong applies the freshness rule to a trigger that has been waiting.
// A trigger with no recorded time is not evidence of age and is run.
func queuedTooLong(t loopkit.Trigger) bool {
	raw, _ := t.Payload[payloadEventAt].(string)
	if raw == "" {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return false
	}
	kind, _ := t.Payload["event_kind"].(string)
	_, stale := staleEvent(bus.Event{Kind: bus.EventKind(kind), Timestamp: at})
	return stale
}

// tooStaleForLoops applies the agent router's freshness rule to loops.
//
// The router has refused stale events for a long time — a conversation is
// perishable, and answering a seven-week-old message is worse than not
// answering it. The loop subscribers never had the same check, so when history
// was replayed onto the bus on 27 Sep the router logged "skipped an event too
// old to act on" for each one while wa-monitor, reading the same events, went
// on to reply to three-month-old conversations in ten chats. Same event, same
// age, opposite outcome, because only one of the two readers asked how old it
// was.
func (rt *KarmaxRuntime) tooStaleForLoops(evt bus.Event) bool {
	age, stale := staleEvent(evt)
	if stale {
		rt.log.Warn("loops skipped an event too old to act on",
			zap.String("kind", string(evt.Kind)), zap.String("event", evt.ID),
			zap.Duration("age", age.Round(time.Minute)))
	}
	return stale
}
