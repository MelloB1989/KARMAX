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
	"github.com/MelloB1989/karmax/internal/comms"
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
	// Conversation is who the item belongs to; zero when it is in none.
	Conversation bus.Conversation
	// Audience is who can read the conversation, as the source knows it;
	// empty when the item is in none.
	Audience comms.Audience
	// AddressedToUs marks an item that speaks to the account: a direct
	// message, a mention, a request made of it.
	AddressedToUs bool
	// Thread is the provider's id of the thread the item replies in; empty
	// when it is in none.
	Thread string
	// Recurs marks a key that comes again once its seen mark lapses (a spike
	// of the same issue): each time, at At, is an item of its own.
	Recurs bool
	// NoOutsideText says that every text in the item was written by the
	// provider or by whoever runs the operator's own account, so nobody outside
	// can put words in it. Its turn may then read memory as the operator's
	// although it can also send. It is said where the item is made, after going
	// through its fields one by one; left out, the item is strict. A new place
	// that makes items has to be listed in TestEverySourceSaysWhoWritesItsText.
	NoOutsideText bool
	Data          map[string]any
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
	if e.Conversation.Valid() || e.Audience != "" {
		ev.Payload[comms.PayloadAudience] = string(comms.ParseAudience(string(e.Audience)))
	}
	if e.AddressedToUs {
		ev.Payload[comms.PayloadAddressedToUs] = true
	}
	if e.Thread != "" {
		ev.Payload[comms.PayloadThread] = e.Thread
	}
	ev = bus.WithConversation(ev, e.Conversation)
	// The same item always has the same id, so publishing it again after
	// its seen mark failed, or a crash between the two, is a no-op.
	ev.ID = EventID(e)
	ev.Meta = map[string]string{"source": e.Source, "account": e.Account}
	if e.NoOutsideText {
		ev.Meta[metaNoOutsideText] = "true"
	}
	return ev.By(bus.CauseSource)
}

// metaNoOutsideText carries NoOutsideText in Meta and never in the payload,
// which for a webhook is written by whoever posted it.
const metaNoOutsideText = "source.no_outside_text"

// NoOutsideText reports an event whose source says that nobody outside wrote
// any of it.
func NoOutsideText(evt bus.Event) bool {
	_, is := FromBusEvent(evt)
	return is && evt.Meta[metaNoOutsideText] == "true"
}

// NoInbox is why a polling source has no full-inbox check: it has no inbox;
// it reads at its own pace and an unread item waits at the provider.
const NoInbox = "a poller has no inbox: an unread item waits at the provider"

// ReadOnly is why a polling source has no send checks: it only reads; what is
// sent on its account goes through acting tools, which do not use comms.Manager.
const ReadOnly = "a source only reads: sends on its account go through acting tools, outside comms.Manager"

// EventID is an item's bus id: its source, account and key.
func EventID(e Event) string {
	id := "src:" + e.Source + ":" + strings.ToLower(e.Account) + ":" + e.Key
	if e.Recurs {
		id += "@" + e.At.UTC().Format(time.RFC3339)
	}
	return id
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

// Offer publishes the item under key if it is new, and marks it seen only once
// publish succeeds, so an item whose publish fails is offered again on the
// next poll. A crash between the two publishes it twice, never zero times.
func (s Seen) Offer(key string, publish func() error) (bool, error) {
	if _, ok, err := s.Get(s.Group, key); err != nil || ok {
		return false, err
	}
	if err := publish(); err != nil {
		return false, err
	}
	return true, s.Set(s.Group, key, "1", s.TTL)
}

// First reports whether key is new, and marks it seen.
func (s Seen) First(key string) (bool, error) {
	if _, ok, err := s.Get(s.Group, key); err != nil || ok {
		return false, err
	}
	return true, s.Set(s.Group, key, "1", s.TTL)
}
