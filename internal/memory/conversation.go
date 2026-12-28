package memory

import (
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// Conversation is what the turns of one conversation were shown of memory. A
// session that stays open, or is taken up again, still has it all before it.
type Conversation struct {
	id   string
	mu   sync.Mutex
	seen Source // Apart and Unsure alone
	keep func(Source)
}

// also adds what was shown, and keeps it when that changes anything.
func (c *Conversation) also(s Source) {
	c.mu.Lock()
	defer c.mu.Unlock()
	was := c.seen
	c.seen.Apart, c.seen.Unsure = was.Apart || s.Apart, was.Unsure || s.Unsure
	if c.keep != nil && (c.seen.Apart != was.Apart || c.seen.Unsure != was.Unsure) {
		c.keep(c.seen)
	}
}

func (c *Conversation) was() Source {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen
}

// In says that the turn is part of a conversation: it is shown what that was
// shown before, and the conversation keeps what the turn is shown.
func (t *Turn) In(c *Conversation) {
	if t == nil || c == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.of = append(t.of, c)
	c.also(t.seen)
}

const (
	conversationGroup = "conversation-shown"
	// conversationKept is longer than a conversation is left alone. One that is
	// taken up later still is of unknown origin.
	conversationKept = 90 * 24 * time.Hour
)

// Conversations knows the conversations of a store, after a restart too.
type Conversations struct {
	db   *store.Store
	mu   sync.Mutex
	open map[string]*Conversation
}

func NewConversations(db *store.Store) *Conversations {
	return &Conversations{db: db, open: map[string]*Conversation{}}
}

// Of is the conversation that goes on under key now. id names it, and begun
// says that a turn of it has ended before: one not begun, with another id than
// the last, is a new one. What a begun one was shown before this was kept is
// not known.
func (c *Conversations) Of(key, id string, begun bool) *Conversation {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if held := c.open[key]; held != nil && (begun || held.id == id) {
		c.save(key, held.id, held.was()) // for as long again
		return held
	}
	value, found, err := c.db.KVGet(conversationGroup, key)
	if err != nil { // not kept: the next turn asks again
		return &Conversation{id: id, seen: Source{Apart: true, Unsure: true}}
	}
	was, marks, _ := strings.Cut(value, " ")
	conv := &Conversation{id: id}
	switch {
	case found && (begun || was == id):
		conv.id = was
		conv.seen.Apart, conv.seen.Unsure = strings.Contains(marks, "apart"), strings.Contains(marks, "unsure")
	case begun:
		conv.seen.Unsure = true
	}
	conv.keep = func(s Source) { c.save(key, conv.id, s) }
	conv.keep(conv.seen)
	c.open[key] = conv
	return conv
}

func (c *Conversations) save(key, id string, seen Source) {
	value := id + " "
	if seen.Apart {
		value += "apart "
	}
	if seen.Unsure {
		value += "unsure"
	}
	// A row that cannot be written is one that is not found: unknown.
	if err := c.db.KVSet(conversationGroup, key, value, conversationKept); err != nil {
		_ = c.db.KVDelete(conversationGroup, key)
	}
}
