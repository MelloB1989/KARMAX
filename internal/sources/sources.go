// Package sources is the shape every event source shares: GitHub, Google
// Calendar and Chat, Slack, AWS, PostHog and the rest each turn what happened
// on one account into an Event, and the runtime publishes it.
//
// An Event travels as webhook.fired, the kind the agent router already
// delivers and reflex already screens, so a new source needs no new routing:
// it is screened, remembered and acted on like any webhook. Its route is
// "source:account", so one account's events stay in order while different
// accounts run side by side.
package sources

import (
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// Event is one thing that happened on a source account.
type Event struct {
	Source  string // "github", "gcal", "gchat", "slack", "aws", "posthog", …
	Account string // which login it came from: a GitHub user, a Google address, an AWS profile
	Type    string // the source's own name for what happened
	Key     string // stable id of the item, for deduplication
	Title   string // one line a person would read
	Summary string // the detail worth deciding on
	URL     string
	At      time.Time
	// Urgent marks what the operator must hear about now: an alarm firing, a
	// bill spike, a person asking them directly.
	Urgent bool
	// Critical marks what must reach the operator even in their quiet hours:
	// production down (an alarm in ALARM), a security alert. Set only from
	// what the source itself knows about the item, never from a model. It
	// implies Urgent.
	Critical bool
	// Expires is when the item stops mattering, when the source knows it: a
	// meeting's start. Something that expires before the operator's quiet
	// hours end cannot wait for them.
	Expires time.Time
	// Condition names the standing condition the item reports, when it is
	// one — an alarm in one account and region — so that a condition
	// flapping pages once. Empty means each item is news of its own. Clears
	// marks an item that says the condition has ended (an alarm back to OK).
	Condition string
	Clears    bool
	// Backlog marks an item published on first sight of an account: it
	// happened before KARMAX was watching, so it is context, not news, and it
	// never pages the operator however urgent it is.
	Backlog bool
	// MemorySynced marks an event from a conversation a memory syncer already
	// reads into long-term memory (see MemorySync): the turn acts on it, and
	// leaves filing what it says to the syncer, so memory holds the
	// conversation once.
	MemorySynced bool
	// Conversation is who the item belongs to, for an item that is a message
	// someone wrote (a chat message, an email, an issue comment): the source
	// sets it in one place, and the orchestrator gives each conversation its
	// own session (docs/CONVERSATIONS.md). Zero for anything else.
	Conversation bus.Conversation
	Data         map[string]any
	// ID is the bus event id. Empty mints a random one; Stable derives one
	// from the item, so a republish after a crash between publishing and
	// marking the item seen is absorbed by the bus log's dedup on id.
	ID string
}

// StableID is a deterministic, UUID-shaped bus event id for parts.
func StableID(parts ...string) string { return bus.StableID(parts...) }

// Stable gives the event a deterministic bus id from its source, account and
// key, plus any version that tells apart two legitimate events of one item.
// The same item publishes under the same id, so at-least-once delivery from
// a polling source does not become a duplicate on the bus.
func (e Event) Stable(version ...string) Event {
	parts := append([]string{e.Source, strings.ToLower(e.Account), e.Key}, version...)
	e.ID = StableID(parts...)
	return e
}

// BusEvent is the event as the agent router delivers it.
func (e Event) BusEvent(agentID string) bus.Event {
	ev := bus.NewEvent(bus.EventWebhookFired, agentID, map[string]any{
		"route":   e.Source + ":" + e.Account,
		"source":  e.Source,
		"account": e.Account,
		"type":    e.Type,
		"key":     e.Key,
		"title":   e.Title,
		"summary": e.Summary,
		"url":     e.URL,
		"urgent":  e.Urgent,
		"data":    e.Data,
	})
	if e.Backlog {
		ev.Payload["backlog"] = true
	}
	if e.Critical {
		ev.Payload["critical"] = true
		ev.Payload["urgent"] = true
	}
	if e.Condition != "" {
		ev.Payload["condition"] = e.Condition
		if e.Clears {
			ev.Payload["clears"] = true
		}
	}
	if !e.Expires.IsZero() {
		ev.Payload["expires_at"] = e.Expires.UTC().Format(time.RFC3339)
	}
	if e.MemorySynced {
		ev.Payload[memorySyncedKey] = true
	}
	if !e.At.IsZero() {
		ev.Timestamp = e.At
	}
	ev = bus.WithConversation(ev, e.Conversation)
	ev.Meta = map[string]string{"source": e.Source, "account": e.Account}
	if e.ID != "" {
		ev.ID = e.ID
	}
	return ev
}

// WatchedSince is the event as seen by KARMAX watching its account since
// firstLook: marked backlog when it happened at or before then. An undated
// event cannot be placed and stays news; a zero firstLook marks nothing; and
// an event its source already marked backlog keeps the mark.
func (e Event) WatchedSince(firstLook time.Time) Event {
	if !firstLook.IsZero() && !e.At.IsZero() && !e.At.After(firstLook) {
		e.Backlog = true
	}
	return e
}

// FirstLook remembers when KARMAX first looked at each account of a source,
// so a polling source can tell what its first read found — which happened
// before KARMAX was watching, and is backlog — from what happened since. The
// time is recorded on the first ask and kept, so a restart does not move it.
type FirstLook struct {
	Group string
	Get   func(group, key string) (string, bool, error)
	Set   func(group, key, value string, ttl time.Duration) error
}

// Since returns when KARMAX first looked at account, recording now (and
// reporting first) when it never has. A record that cannot be read counts as
// none: a first look again marks a lookback's worth as backlog, which is
// better than an account whose events can never be placed.
func (f FirstLook) Since(account string, now time.Time) (since time.Time, first bool, err error) {
	v, ok, err := f.Get(f.Group, account)
	if err != nil {
		return time.Time{}, false, err
	}
	if ok {
		if t, perr := time.Parse(time.RFC3339Nano, v); perr == nil {
			return t, false, nil
		}
	}
	return now, true, f.Set(f.Group, account, now.UTC().Format(time.RFC3339Nano), 0)
}

// Seen remembers which items a polling source has already published.
type Seen struct {
	Group string
	TTL   time.Duration // how long a key is remembered; 0 keeps it
	Get   func(group, key string) (string, bool, error)
	Set   func(group, key, value string, ttl time.Duration) error
}

// Has reports whether key was already marked seen.
func (s Seen) Has(key string) (bool, error) {
	_, ok, err := s.Get(s.Group, key)
	return ok, err
}

// Mark marks key seen. A source marks an item only after publishing it, so a
// crash or a failed publish in between leaves it to be read and told again.
func (s Seen) Mark(key string) error {
	return s.Set(s.Group, key, "1", s.TTL)
}

// First reports whether key is new, and marks it seen. It is for items that
// are never published; one that is must be published before it is Marked.
func (s Seen) First(key string) (bool, error) {
	if _, ok, err := s.Get(s.Group, key); err != nil || ok {
		return false, err
	}
	return true, s.Set(s.Group, key, "1", s.TTL)
}
