package agent

import (
	"context"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"strconv"
	"strings"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/policy"
	"go.uber.org/zap"
)

// What System One decided, as the turn sees it.
//
// The router screened this event already, so the turn reads the verdict rather
// than forming its own opinion. An event that was never screened yields a zero
// Screening, and every branch below treats that as "do what KARMAX always did".

// Screener decides what happens to an event before a turn spends anything on
// it. A false second return means the event is finished here: it was dropped,
// or filed, and no brain is woken. Nil, or an agent with none installed,
// handles every event exactly as it did before reflex.
type Screener func(ctx context.Context, evt bus.Event) (bus.Event, bool)

// SetScreener installs System One.
func (a *Agent) SetScreener(s Screener) {
	a.mu.Lock()
	a.screener = s
	a.screens.Store(s != nil)
	a.mu.Unlock()
}

// Decider asks System One a set of typed questions outside the event screen.
type Decider func(ctx context.Context, state any, qs loopkit.Questions) (*loopkit.Decision, error)

// SetDecider installs the Jev decider used for the agent's own judgement calls.
func (a *Agent) SetDecider(d Decider) {
	a.mu.Lock()
	a.decider = d
	a.mu.Unlock()
}

// screen runs the installed screener, if any.
//
// It happens on the conversation's own mailbox worker rather than in the event
// router, and that placement is load-bearing: the router delivers events one at
// a time, so a network call there would put every screening in series behind
// every other. Here they run concurrently across conversations, and stay
// ordered within one.
// hasScreener reports whether System One looks at events before a turn.
func (a *Agent) hasScreener() bool { return a.screens.Load() }

func (a *Agent) screen(evt bus.Event) (bus.Event, bool) {
	a.mu.RLock()
	s := a.screener
	a.mu.RUnlock()
	if s == nil {
		return evt, true
	}
	return s(a.runCtx(), evt)
}

// Screening is the verdict carried on an event's metadata.
type Screening struct {
	Screened bool
	Action   string
	Effort   string
	Urgency  float64
	Risk     float64
	Approval bool
	Reason   string
}

// screeningOf reads the verdict off an event.
func screeningOf(evt bus.Event) Screening {
	if len(evt.Meta) == 0 {
		return Screening{}
	}
	action := evt.Meta[bus.MetaReflexAction]
	if action == "" {
		return Screening{}
	}
	s := Screening{
		Screened: true,
		Action:   action,
		Effort:   evt.Meta[bus.MetaReflexEffort],
		Approval: evt.Meta[bus.MetaReflexApproval] == "required",
		Reason:   evt.Meta[bus.MetaReflexReason],
	}
	s.Urgency, _ = strconv.ParseFloat(evt.Meta[bus.MetaReflexUrgency], 64)
	s.Risk, _ = strconv.ParseFloat(evt.Meta[bus.MetaReflexRisk], 64)
	return s
}

// brainFor picks the engine for this turn.
//
// This is where screening pays for itself. Every turn used to go to the coding
// harness whenever one was wired — minutes of latency and a full session for a
// message that needed one sentence. A verdict of "trivial" routes to the API
// session instead, which answers in a second; "heavy" and "delegate" keep the
// harness, which is what it is for.
//
// Conservative on purpose: only an explicit trivial verdict redirects, and only
// when there is an API session to redirect to. Anything unscreened, unsure or
// unrouteable lands on the engine it always used.
func (a *Agent) brainFor(evt bus.Event) Brain {
	c, on := a.turnCircle(evt)
	return a.brainWith(a.runSet().main, evt, on && !c.Own())
}

// brainWith is brainFor for a turn whose API session is main, and whose circle
// is decided already: other is a turn of another person or a group.
func (a *Agent) brainWith(main *MainModelSession, evt bus.Event, other bool) Brain {
	if other {
		// Only a harness session of its own answers it. Without the harness
		// there is none, and the API session is the operator's.
		a.mu.RLock()
		hb := a.harnessBrain
		a.mu.RUnlock()
		if hb == nil {
			return cantNowBrain{}
		}
		return hb
	}
	sess, ok := a.cheapWith(main, evt)
	if !ok {
		return a.thinkingWith(main)
	}
	a.log.Debug("reflex routed a trivial turn to the API session",
		zap.String("kind", string(evt.Kind)), zap.String("reason", screeningOf(evt).Reason))
	return sess
}

// cheapBrain is the API session, for a turn screened as trivial, when that is
// not the engine every turn uses anyway.
func (a *Agent) cheapBrain(evt bus.Event) (Brain, bool) {
	if c, on := a.turnCircle(evt); on && !c.Own() {
		return nil, false // the API session is the operator's: another circle has its own
	}
	return a.cheapWith(a.runSet().main, evt)
}

func (a *Agent) cheapWith(sess *MainModelSession, evt bus.Event) (Brain, bool) {
	s := screeningOf(evt)
	if !s.Screened || s.Effort != effortTrivial {
		return nil, false
	}
	a.mu.RLock()
	hb := a.harnessBrain
	a.mu.RUnlock()
	if sess == nil || hb == nil {
		return nil, false
	}
	// The redirect exists to reach something cheaper and faster than the
	// harness. When the API session is itself Claude Code there is no such
	// thing: it is a second session with none of the agent's conversation,
	// and a separate process that can fail on its own. One did — a dead
	// session that answered nothing for four days — and an operator's message
	// routed there as "trivial" got no reply at all.
	if sess.RunsOnClaudeCode() {
		return nil, false
	}
	return sess, true
}

// effortTrivial mirrors reflex.EffortTrivial. Duplicated rather than imported
// because the value travels as a string on the wire, and the agent has no
// business depending on the screener.
const effortTrivial = "trivial"

// context renders the verdict for the model under the default policy.
func (s Screening) context() string { return s.contextFor(policy.Default()) }

// contextFor renders the verdict for the model.
//
// Only the parts that change what the turn should DO are included. Telling a
// model its message scored 0.31 on urgency invites it to talk about the score.
//
// The wording follows the operating policy. Under act-then-report a risky
// event means "be sure", not "ask": the operator decided they are asked about
// the hard floor only. And an escalation means "deal with it now" — KARMAX
// tells the operator about an urgent event itself, after the turn.
func (s Screening) contextFor(p policy.Policy) string {
	if !s.Screened {
		return ""
	}
	floor := strings.Join(p.HardFloor(), "; ")
	var b strings.Builder
	switch s.Action {
	case "escalate":
		if p.ActFirst() {
			b.WriteString("\n[TRIAGE] This is time-critical: deal with it now. The operator is told about it after this turn, with your final reply — so make that reply say plainly what happened and what you did. Ask them first only if what it needs is on the hard floor (" + floor + ").\n")
		} else {
			b.WriteString("\n[TRIAGE] This is time-critical or needs a decision only the operator can make. Deal with it now, and if it is theirs to decide, ask them directly rather than choosing for them.\n")
		}
	case "delegate":
		b.WriteString("\n[TRIAGE] This needs real work — shell, files, code or research. Delegate it to claude_code rather than answering from memory.\n")
	}
	if s.Approval {
		if p.ActFirst() {
			b.WriteString("[TRIAGE] Acting on this is hard to undo (money, a commitment, or a message to someone who is not the operator). Be sure before you act — check memory and the facts. Under the operator's policy you still act without asking unless it is on the hard floor (" + floor + "), which needs their approval through propose.\n")
		} else {
			b.WriteString("[TRIAGE] Acting on this is hard to undo (money, a commitment, or a message to someone who is not the operator). Propose it for approval with propose instead of doing it outright, unless the operator already told you to go ahead.\n")
		}
	}
	return b.String()
}
