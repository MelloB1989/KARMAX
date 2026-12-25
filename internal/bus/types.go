package bus

import (
	"time"

	"github.com/google/uuid"
)

type EventKind string

// PayloadSenderVerified is set on an event by whoever checked that it was
// signed, or came with a secret, and by nothing else.
const PayloadSenderVerified = "sender_verified"

const (
	EventAgentStarted   EventKind = "agent.started"
	EventAgentStopped   EventKind = "agent.stopped"
	EventAgentFailed    EventKind = "agent.failed"
	EventAgentMessage   EventKind = "agent.message"
	EventWebhookFired   EventKind = "webhook.fired"
	EventScheduledJob   EventKind = "scheduler.job"
	EventMemoryUpdated  EventKind = "memory.updated"
	EventToolCalled     EventKind = "tool.called"
	EventToolResult     EventKind = "tool.result"
	EventUserDefined    EventKind = "user.defined"
	EventCommsMessage   EventKind = "comms.message"
	EventCommsSent      EventKind = "comms.sent"
	EventSystemCritical EventKind = "system.critical"
	EventTimerFired     EventKind = "timer.fired"
	EventDelegationDone EventKind = "delegation.completed"
	// EventHarnessBackgroundTurn is a turn a harness session ran without being
	// asked: another Claude Code session messaged it while it was idle.
	EventHarnessBackgroundTurn EventKind = "harness.turn.background"
)

type Event struct {
	ID        string            `json:"id"`
	Kind      EventKind         `json:"kind"`
	AgentID   string            `json:"agent_id,omitempty"`
	Timestamp time.Time         `json:"timestamp"`
	Payload   map[string]any    `json:"payload"`
	Meta      map[string]string `json:"meta,omitempty"`
	// Seq is the log position, set on read. Zero on an event not yet appended.
	Seq int64 `json:"seq,omitempty"`
}

func NewEvent(kind EventKind, agentID string, payload map[string]any) Event {
	return Event{
		ID:        uuid.New().String(),
		Kind:      kind,
		AgentID:   agentID,
		Timestamp: time.Now(),
		Payload:   payload,
	}
}

// Subscriber names. The name IS the durable offset key, so these are constants
// rather than strings at the call site — a typo would silently create a second
// subscriber that replays from the beginning.
const (
	SubLoopSchedule = "loops.schedule"
	SubLoopEvent    = "loops.event"
	SubLoopWebhook  = "loops.webhook"
	// SubWaiters watches every kind: what a parked run is waiting on is decided
	// when the recipe runs, not when the daemon starts.
	SubWaiters        = "waiters"
	SubLoopTimer      = "loops.timer"
	SubRecipeSchedule = "recipes.schedule"
	SubRecipeTimer    = "recipes.timer"
	SubRecipeEvent    = "recipes.event"
	SubAgentRouter    = "agents.router"
	SubCritical       = "alerts.critical"
)

// Meta keys carrying System One's verdict on an event.
//
// They live here rather than with the screener because both ends need them and
// the agent cannot import the runtime that routes to it. An event with none of
// these was never screened, and must be handled as if reflex did not exist.
const (
	MetaReflexAction   = "reflex.action"
	MetaReflexEffort   = "reflex.effort"
	MetaReflexUrgency  = "reflex.urgency"
	MetaReflexRisk     = "reflex.risk"
	MetaReflexApproval = "reflex.approval"
	MetaReflexReason   = "reflex.reason"

	// MetaOwnWords is, on the event of a turn over several messages, what its
	// own message says; its text then has the words of all of them.
	MetaOwnWords = "turn.own_words"

	// MetaReflexOpen marks an event the screener could not judge (it is down)
	// and let through: no verdict was given on it.
	MetaReflexOpen = "reflex.open"
)
