package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// The agent's side of its lanes. Every function here does nothing, or what it
// always did, when KARMAX_COALESCE is unset.

// laneDeps are what tests replace.
type laneDeps struct {
	clock laneClock
	store laneStore
	step  func(string)
}

func (a *Agent) laneSet() *lanes {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.lanes
}

// settleLanes waits, on a restart within the process, for the turn the stopped
// agent was in: starting beside it would run its events twice.
func (a *Agent) settleLanes() {
	a.mu.RLock()
	l, running := a.lanes, a.status == StatusRunning
	a.mu.RUnlock()
	if l == nil || running {
		return
	}
	l.close()
	if !l.wait(laneCloseWait) {
		a.log.Warn("the last turn has not ended; starting anyway", zap.Duration("waited", laneCloseWait))
	}
}

// openLanes builds the lanes KARMAX_COALESCE asks for, or nil. They hold what
// arrives until loadLanes has read what was left. Held under mu.
func (a *Agent) openLanes() *lanes {
	cfg, err := LaneConfigFromEnv()
	if err != nil {
		a.log.Error("events are not coalesced", zap.Error(err))
	}
	if cfg == nil || a.store == nil {
		return nil
	}
	st, clock := laneStore(a.store), laneClock(wallClock{})
	if a.laneDeps.store != nil {
		st = a.laneDeps.store
	}
	if a.laneDeps.clock != nil {
		clock = a.laneDeps.clock
	}
	l := newLanes(a.ctx, a, *cfg, st, clock)
	l.step, l.loading = a.laneDeps.step, true
	return l
}

// loadLanes takes up what the last run left. With lanes off that goes back to
// the recovery every other event uses.
func (a *Agent) loadLanes() {
	l := a.laneSet()
	if l == nil {
		if a.store == nil {
			return
		}
		if n, err := a.store.ReleaseLanes(a.def.ID); err != nil {
			a.log.Warn("could not hand back events left in lanes", zap.Error(err))
		} else if n > 0 {
			a.log.Info("lanes are off; the turn journal resumes what they had waiting", zap.Int("events", n))
		}
		return
	}
	a.mu.RLock()
	// The engine is wired after the agent starts. What is left from before
	// waits for it, so a restart does not answer from the fallback.
	hold := a.harnessBrain == nil
	a.mu.RUnlock()
	l.load(hold)
	if hold {
		l.clock.AfterFunc(laneHold, l.release)
	}
}

func (a *Agent) releaseLanes() {
	if l := a.laneSet(); l != nil {
		l.release()
	}
}

// SetItemResolver gives lanes a way to name the work item an event is about,
// so events in different lanes about one item share a turn. "" is none.
func (a *Agent) SetItemResolver(f func(context.Context, bus.Event) string) {
	a.mu.Lock()
	a.itemFor = f
	a.mu.Unlock()
}

func (a *Agent) itemOf(ctx context.Context, e bus.Event) string {
	a.mu.RLock()
	f := a.itemFor
	a.mu.RUnlock()
	if f == nil {
		return ""
	}
	return strings.TrimSpace(f(ctx, e))
}

// JoinItems makes what waits for one item wait for another: two that turned
// out to be the same.
func (a *Agent) JoinItems(from, to string) error {
	l := a.laneSet()
	if l == nil {
		return nil
	}
	return l.moveItem(from, to)
}

// CurrentBatch is the turn holding the session: its id, and the events it is
// for. "" when none is, or without lanes.
func (a *Agent) CurrentBatch() (id string, eventIDs []string) {
	l := a.laneSet()
	if l == nil {
		return "", nil
	}
	b := l.currentTurn()
	if b == nil {
		return "", nil
	}
	for _, w := range b.events {
		eventIDs = append(eventIDs, w.evt.ID)
	}
	return b.id, eventIDs
}

// RecordSend writes down that the turn holding the session is about to send.
// Call the result with what became of it; not calling it leaves the outcome
// unknown, which is what a crash in between is.
func (a *Agent) RecordSend(channelID, chat, thread, content string) func(sent bool) {
	if l := a.laneSet(); l != nil {
		if b := l.currentTurn(); b != nil {
			return l.recordSend(b, channelID, chat, thread, content)
		}
	}
	return func(bool) {}
}

// executeRecorded runs a tool, recording it first when it sends something.
func (a *Agent) executeRecorded(ctx context.Context, t tools.Tool, input map[string]any) (tools.ToolResult, error) {
	_, acts := t.(tools.SendsAsOperator)
	if !acts && tools.CanonicalName(t.Manifest().Name) != "comms_send" {
		return t.Execute(ctx, input)
	}
	first := func(keys ...string) string {
		for _, k := range keys {
			if s, _ := input[k].(string); strings.TrimSpace(s) != "" {
				return s
			}
		}
		return ""
	}
	content := first("content", "text", "message", "body")
	if content == "" {
		raw, _ := json.Marshal(input)
		content = string(raw)
	}
	channel := first("channel_id")
	if acts {
		channel = t.Manifest().Name
	}
	done := a.RecordSend(channel, first("target", "to"), first("thread", "thread_id"), content)
	res, err := t.Execute(ctx, input)
	done(err == nil && !res.IsError)
	return res, err
}

// answerFrom delivers a turn's answer to the chat it came from, on record.
func (a *Agent) answerFrom(b *turnBatch, channelID, target, reply string) {
	l := a.laneSet()
	if b == nil || l == nil {
		a.deliverFallbackReply(channelID, target, reply)
		return
	}
	if b.maybeAnswered {
		// The run that was cut off may have answered already. Nobody can tell
		// from here, and an answer sent twice cannot be taken back.
		a.log.Warn("not sending an answer that may already have been sent", zap.String("turn", b.id), zap.String("chat", target))
		builtin.PushAppNotification(a.store, a.def.ID, "undelivered", "An answer may not have been delivered",
			fmt.Sprintf("KARMAX stopped while answering %s, and cannot tell whether that went. Its answer: %s", shortTarget(target), truncateStr(reply, 1500)))
		return
	}
	done := l.recordSend(b, channelID, target, "", reply)
	done(a.deliverFallbackReply(channelID, target, reply))
}

// needsSession reports whether a turn over these events uses the session.
// Those that do not never wait for it.
func (a *Agent) needsSession(ws []*waiting) bool {
	if len(ws) == 1 && isHarnessLoop(ws[0].evt) {
		return false
	}
	evts := make([]bus.Event, len(ws))
	for i, w := range ws {
		evts[i] = w.evt
	}
	lead := turnInput{events: evts}.lead()
	if _, cheap := a.cheapBrain(lead); cheap {
		return false
	}
	return !(screeningOf(lead).Effort == effortHeavy && a.commsSend != nil && a.isOperatorMessage(lead) && a.owner() != nil)
}

// takeSession waits for the session on behalf of a lane turn that was started
// without it and turned out to need it.
func (a *Agent) takeSession(in turnInput, brain Brain) func() {
	l := a.laneSet()
	if in.batch == nil || in.batch.session || l == nil || brain != a.thinkingBrain() {
		return func() {}
	}
	leave := l.enter(a.ctx, rankOperator, turnBudget(brain))
	l.setCurrent(nil, in.batch)
	return func() {
		l.setCurrent(in.batch, nil)
		leave()
	}
}

// enterSession waits for the session on behalf of a chat or an ask.
func (a *Agent) enterSession(ctx context.Context, req *Request, brain Brain) (leave func()) {
	l := a.laneSet()
	if l == nil {
		return func() {}
	}
	rank := rankOperator
	if req != nil && req.Kind == RequestAsk {
		rank = rankOther
	}
	return l.enter(ctx, rank, turnBudget(brain))
}

// errCut is a turn ended by the agent stopping rather than by itself.
var errCut = errors.New("stopped during the turn")

// runLaneTurn is handleOne for a lane's turn.
func (a *Agent) runLaneTurn(b *turnBatch) (err error) {
	in := turnInput{events: b.evts(), batch: b}
	lead := in.lead()
	b.before = a.sentTo(chatOf(lead))
	defer func() {
		if r := recover(); r != nil {
			err = a.panicked(lead, r)
		}
	}()
	a.mu.Lock()
	a.lastEvent = time.Now()
	a.mu.Unlock()

	started := time.Now()
	if err := a.handleTurn(in); err != nil {
		if a.lanesStopped(b) {
			return errCut
		}
		a.turnFailed(in, lead, started, err)
		return err
	}
	a.resetEventErrors()
	return nil
}

// sentTo is the ids of the last messages sent to a chat.
func (a *Agent) sentTo(chat string) map[string]bool {
	if chat == "" {
		return nil
	}
	rows, err := a.store.ListChannelMessages(chat, 20)
	if err != nil {
		return nil
	}
	ids := map[string]bool{}
	for _, r := range rows {
		if strings.EqualFold(r.Direction, "outbound") {
			ids[r.ID] = true
		}
	}
	return ids
}

func (a *Agent) lanesStopped(b *turnBatch) bool { return b.ctx != nil && b.ctx.Err() != nil }

// ackFor is the "on it" for a turn: the one its lane started while the message
// waited, or a new one.
func (a *Agent) ackFor(in turnInput, evt bus.Event) func() {
	if in.batch == nil || len(in.batch.acks) == 0 {
		return a.startAckWatchdog(evt)
	}
	return func() {
		for _, stop := range in.batch.acks {
			stop()
		}
	}
}

func eventIDs(events []bus.Event) []string {
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = e.ID
	}
	return out
}
