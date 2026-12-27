package agentchat

import (
	"errors"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// ErrOpen is a container whose code or mirrors any of its users can open. A
// chat's OS user is one: no chat runs there.
type ErrOpen struct{ error }

func (e ErrOpen) Unwrap() error { return e.error }

// unclosed is a script's end by closed(), nil for any other.
func unclosed(err error) error {
	if e := (interface{ ExitCode() int })(nil); errors.As(err, &e) && e.ExitCode() == 44 {
		return ErrOpen{err}
	}
	return nil
}

// unfit is why no chat runs on an agent, and when it is looked at again.
type unfit struct {
	why   string
	until time.Time
}

const unfitFor = 10 * time.Minute

// passOver leaves an agent that is not closed: the turn goes to another, and does not count as a try.
func (m *Manager) passOver(c Chat, open ErrOpen) {
	m.Log("chats: none runs on %s: %v", c.Turn.Agent, open)
	m.mu.Lock()
	m.unfits[c.Turn.Agent] = unfit{open.Error(), time.Now().Add(unfitFor)}
	m.mu.Unlock()
	m.turnNow(c, func(x *Chat) []ledger.ChatMessage {
		x.Turn, x.Tries, x.Moves = nil, x.Tries-1, x.Moves+1
		return nil
	})
	m.wake()
}

// Unfit are the agents on which no chat runs now for what their containers leave open, and why.
func (m *Manager) Unfit() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	for a, u := range m.unfits {
		if u.until.After(time.Now()) {
			out[a] = u.why
		}
	}
	return out
}

// firstSpare is the first user id for a chat whose own is taken in a container:
// so far up that no chat's number comes to it, for a chat takes the same id to
// every agent, and two of a host may see each other's processes.
const firstSpare = firstUID + 100_000_000

// spareUID is one that no chat of the ledger has and no folder of the container. m.mu is held.
func (m *Manager) spareUID(highest int) int {
	top := max(highest, firstSpare)
	for _, c := range m.chats {
		top = max(top, c.uid())
	}
	return top + 1
}
