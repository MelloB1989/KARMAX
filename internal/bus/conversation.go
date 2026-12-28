package bus

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Conversation is who an inbound message belongs to, in words every channel
// shares: the channel it came on, the conversation within that channel, and
// the person who wrote it.
//
// It is the one standard way the orchestrator tells people apart. Each
// source or comms adapter sets it, in one place, on every message event it
// emits (WithConversation); everything downstream asks ConversationOf and
// never switches on the channel. An event without one (a scheduled job, a
// loop, an alarm) belongs to no conversation. See docs/CONVERSATIONS.md.
type Conversation struct {
	// Channel names the medium: "gchat", "gmail", "github", "whatsapp",
	// "slack", … Lower case, no colons.
	Channel string `json:"channel"`
	// ID is the conversation within the channel: a DM or space, a mail
	// thread, an issue. Stable for as long as the conversation lasts, and
	// distinct per account where one channel serves several.
	ID string `json:"id"`
	// Person is who wrote this message, when known (an address, a handle).
	// Informational: it does not take part in the key.
	Person string `json:"person,omitempty"`
	// Wider is the ID of the chat this conversation is a part of, where a
	// channel has such: the space or the channel of a thread. Whoever reads the
	// one reads the other. Empty for a conversation that is a whole chat. It
	// does not take part in the key.
	Wider string `json:"wider,omitempty"`
}

// PayloadConversation is the payload field a conversation travels in.
const PayloadConversation = "conversation"

// Valid reports whether c names a conversation.
func (c Conversation) Valid() bool {
	return strings.TrimSpace(c.Channel) != "" && strings.TrimSpace(c.ID) != ""
}

// maxKeyID is the longest conversation id kept readable in a key; a longer
// one (or one with characters a key should not carry) is shortened and
// suffixed with a hash of the whole.
const maxKeyID = 64

// Key is the conversation's stable key, "conv:<channel>:<id>". The same
// conversation always gives the same key, across restarts and processes, so
// it can name a session that outlives any one of them.
func (c Conversation) Key() string {
	if !c.Valid() {
		return ""
	}
	return "conv:" + keyPart(strings.ToLower(strings.TrimSpace(c.Channel)), 32) + ":" + keyPart(strings.TrimSpace(c.ID), maxKeyID)
}

// keyPart keeps s as it is when it is short and plain; otherwise it keeps a
// readable prefix of the plain characters and appends a hash of the whole,
// so two different ids never share a key.
func keyPart(s string, max int) string {
	plain := true
	for _, r := range s {
		if !keyRune(r) {
			plain = false
			break
		}
	}
	if plain && len(s) <= max {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= 24 {
			break
		}
		if keyRune(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	sum := sha256.Sum256([]byte(s))
	return b.String() + "-" + hex.EncodeToString(sum[:])[:12]
}

func keyRune(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	case r == '.', r == '_', r == '-', r == '@', r == '/', r == '#', r == '+':
		return true
	}
	return false
}

// WithConversation returns evt carrying c in its payload. An invalid c
// leaves evt as it is.
func WithConversation(evt Event, c Conversation) Event {
	if !c.Valid() {
		return evt
	}
	if evt.Payload == nil {
		evt.Payload = map[string]any{}
	}
	m := map[string]any{"channel": strings.ToLower(strings.TrimSpace(c.Channel)), "id": strings.TrimSpace(c.ID)}
	if p := strings.TrimSpace(c.Person); p != "" {
		m["person"] = p
	}
	if w := strings.TrimSpace(c.Wider); w != "" {
		m["wider"] = w
	}
	evt.Payload[PayloadConversation] = m
	return evt
}

// ConversationOf is the conversation an event belongs to, and whether it has
// one. It reads the payload field whether the event was built in this process
// or read back from the event log (where it is a JSON object).
func ConversationOf(evt Event) (Conversation, bool) {
	if evt.Payload == nil {
		return Conversation{}, false
	}
	var c Conversation
	switch v := evt.Payload[PayloadConversation].(type) {
	case Conversation:
		c = v
	case *Conversation:
		if v != nil {
			c = *v
		}
	case map[string]any:
		c.Channel, _ = v["channel"].(string)
		c.ID, _ = v["id"].(string)
		c.Person, _ = v["person"].(string)
		c.Wider, _ = v["wider"].(string)
	case map[string]string:
		c = Conversation{Channel: v["channel"], ID: v["id"], Person: v["person"], Wider: v["wider"]}
	default:
		return Conversation{}, false
	}
	return c, c.Valid()
}
