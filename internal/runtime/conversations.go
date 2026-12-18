package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/harness"
)

// Conversation sessions: each conversation an agent has gets a harness
// session of its own (agent.ConversationSessionKey), and this is what keeps
// them within what the host can run.
//
//   - At most max turns for conversations are in flight at once; a turn
//     waits for a slot (bounded by its own deadline). Turns within one
//     conversation are already in order: the agent's mailbox serialises them.
//   - At most max conversation sessions run at once: opening another closes
//     the least recently used idle one, which stays resumable.
//   - A conversation whose transcript could not be resumed starts over with a
//     recap of its last exchanges, kept here as they happen.
//
// See docs/CONVERSATIONS.md.
type conversationSessions struct {
	sup   *harness.Supervisor
	slots chan struct{}
	max   int
	kv    recapStore
}

// recapStore is the slice of the store a recap is kept in.
type recapStore interface {
	KVSet(group, key, value string, ttl time.Duration) error
	KVGet(group, key string) (string, bool, error)
}

const (
	recapGroup = "harness-conversation-recap"
	// recapTurns is how many exchanges a recap keeps, and recapClip how much
	// of each side: enough to pick a conversation up, not to replay it.
	recapTurns = 8
	recapClip  = 600
	recapTTL   = 30 * 24 * time.Hour
)

func newConversationSessions(sup *harness.Supervisor, max int, kv recapStore) *conversationSessions {
	if max <= 0 {
		max = 4
	}
	return &conversationSessions{sup: sup, slots: make(chan struct{}, max), max: max, kv: kv}
}

// isConversationKey selects the sessions this caps.
func isConversationKey(key string) bool { return strings.Contains(key, agent.ConversationMarker) }

// acquire waits for a turn slot for key and makes room for its session. The
// returned func gives the slot back. A turn that runs out of time waiting is
// not sent, and says so (harness.ErrTurnNotSent): it is retried, not failed.
func (c *conversationSessions) acquire(ctx context.Context, key string) (func(), error) {
	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %d conversations already in flight (%v)", harness.ErrTurnNotSent, c.max, ctx.Err())
	}
	if !c.live(key) {
		c.sup.MakeRoom(isConversationKey, c.max, key)
	}
	return func() { <-c.slots }, nil
}

func (c *conversationSessions) live(key string) bool {
	for _, k := range c.sup.Live() {
		if k == key {
			return true
		}
	}
	return false
}

// count is how many conversation sessions are running, for /api/busy.
func (c *conversationSessions) count() int {
	if c == nil {
		return 0
	}
	n := 0
	for _, k := range c.sup.Live() {
		if isConversationKey(k) {
			n++
		}
	}
	return n
}

type recapEntry struct {
	At    time.Time `json:"at"`
	User  string    `json:"user,omitempty"`
	Reply string    `json:"reply,omitempty"`
}

// remember keeps one exchange of key's conversation for its recap.
func (c *conversationSessions) remember(key, user, reply string, at time.Time) {
	if c == nil || c.kv == nil {
		return
	}
	user, reply = clipRecap(user), clipRecap(reply)
	if user == "" && reply == "" {
		return
	}
	entries := c.entries(key)
	entries = append(entries, recapEntry{At: at.UTC(), User: user, Reply: reply})
	if len(entries) > recapTurns {
		entries = entries[len(entries)-recapTurns:]
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return
	}
	_ = c.kv.KVSet(recapGroup, key, string(raw), recapTTL)
}

func (c *conversationSessions) entries(key string) []recapEntry {
	raw, ok, err := c.kv.KVGet(recapGroup, key)
	if err != nil || !ok {
		return nil
	}
	var out []recapEntry
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

// recap is what a conversation's fresh session is told of the conversation
// so far, oldest first; "" when nothing was kept.
func (c *conversationSessions) recap(key string) string {
	if c == nil || c.kv == nil {
		return ""
	}
	entries := c.entries(key)
	if len(entries) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("RECAP OF THIS CONVERSATION SO FAR (your earlier session for it could not be resumed; " +
		"these are its last exchanges, oldest first, shortened). Carry on from here: do not greet or introduce yourself again.\n")
	for _, e := range entries {
		fmt.Fprintf(&b, "- %s\n", e.At.Format(time.RFC3339))
		if e.User != "" {
			fmt.Fprintf(&b, "  Message: %s\n", e.User)
		}
		if e.Reply != "" {
			fmt.Fprintf(&b, "  You: %s\n", e.Reply)
		}
	}
	return b.String()
}

func clipRecap(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > recapClip {
		return string(r[:recapClip]) + "…"
	}
	return s
}
