package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"go.uber.org/zap"
)

// When the model is down.
//
// A turn that fails having done nothing says little: its message may be one no
// turn can take, or the model may be out for everybody. So the model is asked
// something else. If that fails too, nothing is wrong with the messages: they
// wait, the operator is told once, and once more when it is over. If it
// answers, the failure is the messages' own, and only theirs.

const (
	laneProbeFirst = 15 * time.Second // from finding the model down to asking it again
	laneProbeMax   = time.Minute
	laneProbeTime  = 2 * time.Minute
	laneLoneFails  = 3 // events failing one after another, alone, before the turns are to blame
	laneOutState   = "outage"
)

const laneProbePrompt = "KARMAX is checking that you can answer. Reply with the single word OK, and do nothing else."

// outage is a time in which turns do not work.
type outage struct {
	Since time.Time `json:"since"`
	Why   string    `json:"why"`
	// ByTurns: the model answers when asked, and still turn after turn fails.
	// They go on one at a time, a while apart, until one works.
	ByTurns bool `json:"by_turns,omitempty"`
	// Told, and where: whoever heard of it hears of its end.
	Told    bool   `json:"told,omitempty"`
	Channel string `json:"channel,omitempty"`
	Chat    string `json:"chat,omitempty"`
	// Failed is what was given up on during it, to be told with its end.
	Failed []string `json:"failed,omitempty"`
	// Unsure is what was given up on that may have been done all the same.
	Unsure []string `json:"unsure,omitempty"`
}

// errHeld is a turn that failed because the model is down. Its events wait.
var errHeld = errors.New("waits for the model")

// failedIdle decides what becomes of a turn that failed having done nothing.
func (l *lanes) failedIdle(b *turnBatch, in turnInput, lead bus.Event, started time.Time, cause error) error {
	a := l.a
	l.mu.Lock()
	down := l.out != nil && !l.out.ByTurns
	l.mu.Unlock()
	if !down {
		err := a.probeModel(b)
		if a.lanesStopped(b) {
			return errCut
		}
		if err != nil {
			l.log.Warn("the model is down; events wait for it", zap.NamedError("turn_failed", cause), zap.NamedError("asked_again", err))
			l.goDown(rootCause(cause), false)
			down = true
		}
	}
	// Out of time and nobody can say what it did: also with the model down it is
	// not run again.
	ranOut := errors.Is(cause, ErrRanOutOfTime)
	doubt := ranOut && errors.Is(cause, ErrMayHaveActed)
	if down && !doubt {
		if !l.toRunAgain(b) {
			l.armProbe() // the others wait all the same
			return nil
		}
		l.holdBack(b)
		l.tellDown()
		l.armProbe()
		return errHeld
	}
	// One that ran out of time is not tried in parts: each would take as long.
	if !ranOut && len(b.sends) == 0 {
		if !l.toRunAgain(b) {
			return nil
		}
		if l.withoutTheRest(b, cause) || l.inHalves(b, cause) {
			return errInParts
		}
		l.mu.Lock()
		b.waits = false
		l.mu.Unlock()
	}
	var did *turnDid
	left := a.leftLines(in.events)
	if ranOut {
		did = l.aboutTurn(b, started, cause)
		did.Unread = doubt
		l.at("given-up")
		l.leaveOpen(b, did, left)
		l.remember(b, did)
		a.cutOwner(lead, in.events)
	}
	l.mu.Lock()
	if b.ended { // since it failed: its answer was said
		l.mu.Unlock()
		if ranOut {
			l.closeOpen(did.ID)
		}
		l.armProbe()
		return nil
	}
	l.lone++
	// With the model down no other turn starts, so these are few: each is told
	// of at once, for the news of an outage says that nothing is lost.
	now := doubt && l.out != nil && !l.out.ByTurns
	if l.out != nil && !now {
		gaveUp := &l.out.Failed
		if doubt {
			gaveUp = &l.out.Unsure
		}
		if ranOut {
			for _, e := range in.events {
				*gaveUp = append(*gaveUp, truncateStr(eventHeadline(e), 200))
			}
		} else {
			*gaveUp = append(*gaveUp, truncateStr(eventHeadline(lead), 200))
		}
	}
	quiet, enough := l.out != nil, l.lone >= laneLoneFails
	l.mu.Unlock()
	if now {
		in.unsure = true
		l.tellActed(in, lead, l.actedText(in, started, did, cause))
		l.armProbe() // which tells of the outage
		return cause
	}
	if quiet {
		l.log.Warn("an event failed alone while turns are failing", zap.String("event", lead.ID), zap.Error(cause))
		l.saveOutage()
		l.tellDown()
		l.armProbe()
		return cause
	}
	a.log.Error("event handling failed", zap.Error(cause))
	switch {
	case doubt:
		in.unsure = true
		l.tellActed(in, lead, l.actedText(in, started, did, cause))
	case ranOut:
		// The model works, and the turn is longer than its time. Its session is
		// ended, so whoever sent it, the operator hears of it here or nowhere.
		l.tellActed(in, lead, ranOutNotice(rootCause(cause), left))
	default:
		a.afterFailedTurn(in, lead, started, cause)
	}
	if enough {
		l.goDown(rootCause(cause), true)
		l.tellDown()
		l.armProbe()
	}
	return cause
}

// toRunAgain claims a failed turn's messages for another run: a late answer to
// them is not said from here on. It reports false when one was said already.
func (l *lanes) toRunAgain(b *turnBatch) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b.waits = !b.ended
	return b.waits
}

// ranOutNotice is what the operator hears of a turn which did nothing in the
// time it had.
func ranOutNotice(why string, left []string) string {
	return "I couldn't finish something that came in: " + why + ".\nNothing was done, and it is not tried again on its own:\n• " +
		strings.Join(left, "\n• ") + "\nSay \"do it\" and I'll handle it."
}

// goDown notes that turns stopped working.
func (l *lanes) goDown(why string, byTurns bool) {
	l.mu.Lock()
	switch {
	case l.out == nil:
		l.out, l.probeWait = &outage{Since: l.clock.Now(), Why: why, ByTurns: byTurns}, laneProbeFirst
	default:
		l.out.ByTurns = l.out.ByTurns && byTurns
	}
	l.trial = false
	var acks []func()
	for _, q := range l.queues { // nothing is "on it"
		if q.ack != nil {
			acks, q.ack = append(acks, q.ack), nil
		}
	}
	l.mu.Unlock()
	for _, stop := range acks {
		stop()
	}
	l.saveOutage()
}

// holdBack puts a turn's events back to wait, as they were.
func (l *lanes) holdBack(b *turnBatch) {
	undo := func() error { return l.st.SplitTurnBatch(b.id, false) }
	if b.again {
		undo = func() error { return l.st.ForgetTurnStart(b.id) }
	}
	if b.saved {
		if err := undo(); err != nil {
			l.log.Warn("could not put a turn's events back; it is tried again", zap.String("turn", b.id), zap.Error(err))
			l.owe(undo)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, w := range b.events {
		w.tried = true
	}
	if b.again {
		for _, q := range b.lanes {
			q.again = append([]*turnBatch{b}, q.again...)
		}
		return
	}
	l.putBack(b, b.events)
}

// putBack returns events to their lanes, in their place. Held under mu.
func (l *lanes) putBack(b *turnBatch, ws []*waiting) {
	for _, w := range ws {
		for _, q := range b.lanes {
			if q.key == w.lane {
				q.insert(w)
			}
		}
	}
}

// inHalves puts the events of a turn back to be tried again in two halves: one
// of them may be what it failed on.
func (l *lanes) inHalves(b *turnBatch, cause error) bool {
	if len(b.events) < 2 {
		return false
	}
	half := (len(b.events) + 1) / 2
	return l.inParts(b, cause, false, b.events[:half], b.events[half:])
}

func (l *lanes) inParts(b *turnBatch, cause error, unshown bool, parts ...[]*waiting) bool {
	if b.saved {
		if err := l.st.SplitTurnBatch(b.id, false); err != nil {
			l.log.Warn("could not take a failed turn apart; all of it fails", zap.String("turn", b.id), zap.Error(err))
			return false
		}
	}
	l.log.Warn("a turn failed; trying again in parts", zap.String("turn", b.id), zap.Int("events", len(b.events)), zap.Int("parts", len(parts)), zap.Error(cause))
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, ws := range parts {
		part := &turnPart{size: len(ws), unshown: unshown}
		for _, w := range ws {
			w.part = part
		}
		l.putBack(b, ws)
	}
	return true
}

// blocked reports whether these events must wait for the model. Held under mu.
func (l *lanes) blocked(take []*waiting, session bool) bool {
	return l.out != nil && !l.trial && (session || take[0].tried)
}

// armProbe has the model asked again after a while.
func (l *lanes) armProbe() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.out == nil || l.closed || l.probeStop != nil {
		return
	}
	wait := l.probeWait
	if l.probeWait = 2 * wait; l.probeWait > laneProbeMax {
		l.probeWait = laneProbeMax
	}
	l.probeStop = l.clock.AfterFunc(wait, l.probe)
}

func (l *lanes) probe() {
	l.mu.Lock()
	l.probeStop = nil
	if l.out == nil || l.closed || l.ctx.Err() != nil {
		l.mu.Unlock()
		return
	}
	l.wg.Add(1)
	l.mu.Unlock()
	go func() {
		defer l.wg.Done()
		l.tellDown() // if it could not be said before
		err := l.a.probeModel(nil)
		if l.ctx.Err() != nil {
			return
		}
		l.mu.Lock()
		byTurns := l.out != nil && l.out.ByTurns
		if err != nil && byTurns {
			l.out.ByTurns = false // now it is the model
		}
		if err == nil && byTurns {
			l.trial = true
		}
		l.mu.Unlock()
		switch {
		case err != nil:
			l.log.Info("the model is still down", zap.Error(err))
			l.armProbe()
		case !byTurns || l.nothingWaits():
			l.back()
		default:
			l.pump()
		}
	}()
}

// back is the model answering again: what waited is worked.
func (l *lanes) back() {
	l.mu.Lock()
	o := l.out
	if o == nil {
		l.mu.Unlock()
		return
	}
	l.out, l.lone, l.trial = nil, 0, false
	if l.probeStop != nil {
		l.probeStop()
		l.probeStop = nil
	}
	waited := asTheyAre(l.waitingEvents())
	l.mu.Unlock()
	l.log.Info("turns work again", zap.Int("waiting", len(waited)), zap.Duration("down", l.clock.Now().Sub(o.Since)))
	l.saveState(laneOutState, "")
	l.pump()
	if o.Told || len(o.Failed)+len(o.Unsure) > 0 {
		if err := l.a.tellOutage(o, outageOver(o, l.clock.Now(), l.a.whatWaits(waited))); err != nil {
			l.log.Warn("could not say that the model is back", zap.Error(err))
		}
	}
}

// modelBack is the news that the model answers, from outside the lanes. It may
// be another session's, so the model is asked, only sooner.
func (l *lanes) modelBack() {
	l.mu.Lock()
	early := l.probeStop // nil: it is being asked now
	if early != nil {
		early()
	}
	l.mu.Unlock()
	if early != nil {
		l.probe()
	}
}

// worked notes a turn that went through: turns are not what fails.
func (l *lanes) worked(b *turnBatch) {
	l.dealtWith(b)
	l.mu.Lock()
	l.lone = 0
	over := l.out != nil && l.out.ByTurns && b.thinks
	l.mu.Unlock()
	if over {
		l.back()
	}
}

// tellDown says that the model is down and what waits for it, once an outage.
func (l *lanes) tellDown() {
	l.telling.Lock()
	defer l.telling.Unlock()
	l.mu.Lock()
	if l.out == nil || l.out.Told {
		l.mu.Unlock()
		return
	}
	o, waits := *l.out, asTheyAre(l.waitingEvents())
	l.mu.Unlock()
	for _, w := range waits {
		if w.operator {
			o.Channel, _ = w.evt.Payload["karmax_channel_id"].(string)
			o.Chat, _ = w.evt.Payload["channel_id"].(string)
		}
	}
	if err := l.a.tellOutage(&o, outageBegan(&o, l.a.whatWaits(waits))); err != nil {
		l.log.Warn("could not say that the model is down; trying again", zap.Error(err))
		return
	}
	l.mu.Lock()
	if l.out != nil {
		l.out.Told, l.out.Channel, l.out.Chat = true, o.Channel, o.Chat
	}
	l.mu.Unlock()
	l.saveOutage()
}

func (l *lanes) saveOutage() {
	l.mu.Lock()
	raw := []byte(nil)
	if l.out != nil {
		raw, _ = json.Marshal(l.out)
	}
	l.mu.Unlock()
	l.saveState(laneOutState, string(raw))
}

// waitingEvents is everything that waits for a turn. Held under mu.
func (l *lanes) waitingEvents() []*waiting {
	seen := map[*waiting]bool{}
	var out []*waiting
	add := func(ws []*waiting) {
		for _, w := range ws {
			if !seen[w] {
				seen[w] = true
				out = append(out, w)
			}
		}
	}
	for _, q := range l.queues {
		add(q.events)
		for _, b := range q.again {
			add(b.events)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].pos < out[j].pos })
	return out
}

func (l *lanes) nothingWaits() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.waitingEvents()) == 0
}

// OutageTold reports an outage this agent has told the operator of.
func (a *Agent) OutageTold() bool {
	l := a.laneSet()
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out != nil && l.out.Told
}

// probeModel asks the model for one word, over the way every turn takes. b is
// the turn that asks, when one does: it may have the session.
func (a *Agent) probeModel(b *turnBatch) error {
	brain := a.thinkingBrain()
	if brain == nil {
		return errors.New("there is no model")
	}
	ctx, cancel := context.WithTimeout(circle.Own(a.runCtx(), circle.ByUpkeep), laneProbeTime)
	defer cancel()
	l := a.laneSet()
	l.mu.Lock()
	has := b != nil && b.session
	l.mu.Unlock()
	if has {
		ctx = a.laneContext(ctx, b)
	} else {
		var leave func()
		ctx, leave = a.enterSession(ctx, nil, brain)
		defer leave()
	}
	ctx = WithTurnContext(ctx, "")
	if p, ok := brain.(prober); ok {
		return p.Probe(ctx, laneProbePrompt)
	}
	said, _, err := brain.ProcessMessageWithheld(ctx, laneProbePrompt, nil, nil)
	return answered(said, err)
}

// prober is a brain that can be asked something that is no part of its
// conversations.
type prober interface {
	Probe(ctx context.Context, prompt string) error
}

func answered(said string, err error) error {
	if err == nil && strings.TrimSpace(said) == "" {
		return errors.New("the model returned nothing")
	}
	return err
}

// tellOutage says it where the operator wrote last, or as a report.
func (a *Agent) tellOutage(o *outage, text string) error {
	if o.Channel != "" && o.Chat != "" && a.commsSend != nil {
		return a.sendStatus(o.Channel, o.Chat, text)
	}
	a.sendReport(text)
	return nil
}

func outageBegan(o *outage, waits string) string {
	what := "I can't think right now"
	if o.ByTurns {
		what = fmt.Sprintf("My last %d turns failed, though the model answers", laneLoneFails)
	}
	return fmt.Sprintf("⚠️ %s: %s. %s I keep trying, and will tell you when it works again. Nothing needs to be sent twice.",
		what, orDefault(o.Why, "no answer"), waits)
}

func outageOver(o *outage, now time.Time, waits string) string {
	s := fmt.Sprintf("✅ It works again, after %s. %s", outageLength(now.Sub(o.Since)), waits)
	if n := len(o.Failed); n > 0 {
		s += fmt.Sprintf("\nI could not handle %d of them, and nothing was done for these:\n• %s", n, strings.Join(o.Failed[:min(n, 10)], "\n• "))
	}
	if n := len(o.Unsure); n > 0 {
		s += fmt.Sprintf("\nI can't tell whether %d of them were done, so look before asking again:\n• %s", n, strings.Join(o.Unsure[:min(n, 10)], "\n• "))
	}
	return s
}

func outageLength(d time.Duration) string {
	if d < time.Minute {
		return "less than a minute"
	}
	return strings.TrimSuffix(d.Round(time.Minute).String(), "0s")
}

// asTheyAre copies events to be read outside mu: a screening rewrites those
// that still wait. Held under mu.
func asTheyAre(ws []*waiting) []*waiting {
	out := make([]*waiting, len(ws))
	for i, w := range ws {
		c := *w
		out[i] = &c
	}
	return out
}

// whatWaits says how many events wait and from where.
func (a *Agent) whatWaits(ws []*waiting) string {
	if len(ws) == 0 {
		return "Nothing is waiting."
	}
	from, order := map[string]int{}, []string{}
	for _, w := range ws {
		who := a.fromWhere(w.evt)
		if from[who]++; from[who] == 1 {
			order = append(order, who)
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return from[order[i]] > from[order[j]] })
	var parts []string
	rest := 0
	for i, who := range order {
		if i < 6 {
			parts = append(parts, fmt.Sprintf("%d from %s", from[who], who))
		} else {
			rest += from[who]
		}
	}
	if rest > 0 {
		parts = append(parts, fmt.Sprintf("%d from %d other places", rest, len(order)-6))
	}
	if len(ws) == 1 {
		return "1 message is waiting, from " + order[0] + "."
	}
	return fmt.Sprintf("%d messages are waiting: %s.", len(ws), strings.Join(parts, ", "))
}

// FromWhere names the chat or the source an event came from.
func (a *Agent) FromWhere(e bus.Event) string { return a.fromWhere(e) }

// fromWhere names the chat or the source an event came from.
func (a *Agent) fromWhere(e bus.Event) string {
	if a.isOperatorMessage(e) {
		return "you"
	}
	if e.Kind == bus.EventCommsMessage {
		for _, k := range []string{"chat_name", "sender_name"} {
			if s, _ := e.Payload[k].(string); strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return a.recipientName(chatOf(e))
	}
	if src, ok := sources.FromBusEvent(e); ok {
		name := tools.ServiceName(src.Source)
		if src.Account != "" {
			name += " (" + src.Account + ")"
		}
		if c, ok := bus.ConversationOf(e); ok && c.Person != "" {
			name = c.Person + " on " + name
		}
		return name
	}
	if e.Kind == bus.EventWebhookFired {
		if route, _ := e.Payload["route"].(string); route != "" {
			return "the webhook " + route
		}
	}
	return string(e.Kind)
}

var _ laneStore = (*store.Store)(nil)
