package bus

import (
	"strings"
	"time"

	"github.com/google/uuid"
)

type EventKind string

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

// stableNS namespaces derived event ids, so they never collide with a random
// one.
var stableNS = uuid.MustParse("6f1d8a0e-4c2b-5e7a-9b3d-1a2b3c4d5e6f")

// StableID is a deterministic, UUID-shaped event id for parts: the same parts
// always name the same event. Publishing an event under an id already in the
// log is a no-op, so a producer that may publish one thing twice (a poller
// that crashed before marking it seen, a sender retrying a webhook) names it
// with StableID and the second publish is absorbed.
func StableID(parts ...string) string {
	return uuid.NewSHA1(stableNS, []byte(strings.Join(parts, "\x00"))).String()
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
)
