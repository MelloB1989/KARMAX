package memory

import (
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// Conversation is what the turns of one conversation were shown of memory. A
// session that stays open, or is taken up again, still has it all before it.
type Conversation struct {
	id    string
	mu    sync.Mutex
	seen  Source   // Apart and Unsure alone
	chats []Source // see Turn.chats
	keep  func(*Conversation)
}

// also adds what was shown, and keeps it when that changes anything.
func (c *Conversation) also(seen Source, chats []Source) {
	c.mu.Lock()
	defer c.mu.Unlock()
	was, had := c.seen, len(c.chats)
	c.seen.Apart, c.seen.Unsure = was.Apart || seen.Apart, was.Unsure || seen.Unsure
	for _, one := range chats {
		c.chats = withChat(c.chats, one)
	}
	if c.keep != nil && (c.seen.Apart != was.Apart || c.seen.Unsure != was.Unsure || len(c.chats) != had) {
		c.keep(c)
	}
}

func (c *Conversation) was() (Source, []Source) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen, c.chats
}

// In says that the turn is part of a conversation: it is shown what that was
// shown before, and the conversation keeps what the turn is shown, by the
// conversations it was part of before too: it may repeat what they answered.
func (t *Turn) In(c *Conversation) {
	if t == nil || c == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !slices.Contains(t.of, c) {
		t.of = append(t.of, c)
	}
	c.also(t.seen, t.chats)
	for _, before := range t.of {
		if before != c {
			c.also(before.was())
		}
	}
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
		held.mu.Lock()
		defer held.mu.Unlock()
		c.save(key, held) // for as long again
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
		conv.read(marks)
	case begun:
		conv.seen.Unsure = true
	}
	conv.keep = func(conv *Conversation) { c.save(key, conv) }
	conv.keep(conv)
	c.open[key] = conv
	return conv
}

// save writes the row of a conversation whose mu is held, or that nobody else has.
func (c *Conversations) save(key string, conv *Conversation) {
	marks := []string{conv.id}
	if conv.seen.Apart {
		marks = append(marks, "apart")
	}
	if conv.seen.Unsure {
		marks = append(marks, "unsure")
	}
	for _, one := range conv.chats {
		kind := "one:"
		switch _, open := one.openTo(); {
		case open:
			kind = "open:"
		case one.several():
			kind = "several:"
		}
		marks = append(marks, kind+url.QueryEscape(one.Conversation))
	}
	// A row that cannot be written is one that is not found: unknown.
	if err := c.db.KVSet(conversationGroup, key, strings.Join(marks, " "), conversationKept); err != nil {
		_ = c.db.KVDelete(conversationGroup, key)
	}
}

// read is what save wrote after the id.
func (c *Conversation) read(marks string) {
	for _, m := range strings.Fields(marks) {
		kind, chat, named := strings.Cut(m, ":")
		switch key, err := url.QueryUnescape(chat); {
		case m == "apart":
			c.seen.Apart = true
		case named && err == nil:
			one := Source{Conversation: key, Group: kind == "several"}
			if kind == "open" {
				one = openCopy(key)
			}
			c.chats = append(c.chats, one)
		default: // "unsure", or not to be read
			c.seen.Unsure = true
		}
	}
}
