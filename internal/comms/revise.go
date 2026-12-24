package comms

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Revised is what a channel learned about a message already said: that its
// author changed it, or that it was taken back. It is handed to the Reviser,
// which is how memory takes back what the message said.
type Revised struct {
	Service string // the channel's type: "whatsapp", "slack", "gchat"
	Account string // the KARMAX channel id the message arrived on
	Chat    string // the provider's conversation id
	// MessageID is the original's id as the provider gives it.
	MessageID string
	Kind      RevisionKind
	// Text is the message's text now, for an edit.
	Text string
	By   string // who edited or deleted it
	At   time.Time
	// Author wrote the original, and Sent is when; zero when not known.
	Author string
	Sent   time.Time
}

// Reviser takes revisions. Revise is called once per edit or deletion that
// was signed and made by the message's author or an admin of its room, in
// the order they were made; an older edit after a newer one is not passed on.
type Reviser interface {
	Revise(ctx context.Context, r Revised) error
}

// SetReviser names who is told of edits and deletions (with
// KARMAX_COMMS_REVISIONS=1). Nil tells nobody.
func (m *Manager) SetReviser(r Reviser) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reviser = r
}

// Members are the people in a room now, and which of them may edit or delete
// anyone's messages there.
type Members struct {
	People []string
	Admins []string
}

// Roster is a channel that can say who is in a room.
type Roster interface {
	// Members of chat; false when the channel cannot tell, which is never a
	// guess of none.
	Members(ctx context.Context, chat string) (Members, bool, error)
}

// CachedRoster keeps a roster's answers for a while, so asking about every
// message costs one provider call per room per TTL. An unknown answer is not
// kept.
type CachedRoster struct {
	Roster Roster
	TTL    time.Duration
	Now    func() time.Time

	mu   sync.Mutex
	seen map[string]cachedMembers
}

type cachedMembers struct {
	m  Members
	at time.Time
}

// Members answers from the cache, or asks.
func (c *CachedRoster) Members(ctx context.Context, chat string) (Members, bool, error) {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	c.mu.Lock()
	if hit, ok := c.seen[chat]; ok && now().Sub(hit.at) < c.TTL {
		c.mu.Unlock()
		return hit.m, true, nil
	}
	c.mu.Unlock()
	m, ok, err := c.Roster.Members(ctx, chat)
	if err != nil || !ok {
		return Members{}, false, err
	}
	c.mu.Lock()
	if c.seen == nil {
		c.seen = map[string]cachedMembers{}
	}
	c.seen[chat] = cachedMembers{m: m, at: now()}
	c.mu.Unlock()
	return m, true, nil
}

// heldRevision is an edit or deletion that came before its message.
type heldRevision struct {
	Kind RevisionKind
	Text string
	By   string
	At   time.Time
	Raw  string `json:",omitempty"` // the provider's id of the original
}

const (
	// heldGroup keeps revisions whose message has not arrived yet, by the
	// message's id on its account; lastRevisionGroup the time of the latest
	// revision applied to each message.
	heldGroup         = "comms.revisions.held"
	lastRevisionGroup = "comms.revisions.last"
	revisionKept      = 7 * 24 * time.Hour
	// revisionLookback is how many of a chat's latest stored messages are
	// searched for a revision's original.
	revisionLookback = 200
	deletedMark      = "deleted"
)

// admitRevision decides whether an edit or deletion stands, and tells the
// Reviser of one that does. It refuses one nothing vouches for, one by
// somebody who neither wrote the message nor runs its room, one older than a
// revision already applied, and any after a deletion. One whose message has
// not arrived is held until it does.
func (m *Manager) admitRevision(ch Channel, msg Message) bool {
	if !Revisions() || m.store == nil || (msg.Revision.Kind != RevisionEdited && msg.Revision.Kind != RevisionDeleted) {
		return true
	}
	log := m.log.With(zap.String("channel_id", ch.ID()), zap.String("revision_of", msg.Revision.Of),
		zap.String("kind", string(msg.Revision.Kind)), zap.String("by", msg.SenderID))
	if msg.SenderUnverified {
		log.Warn("dropped an edit or deletion nothing vouches for")
		return false
	}
	key := ch.ID() + "/" + msg.Revision.Of
	orig, found := m.originalOf(ch, msg.ChannelID, msg.Revision.Of)
	author, said := orig.SenderID, orig.Content
	if !found {
		m.hold(key, msg)
		log.Info("holding an edit or deletion until its message arrives")
		return false
	}
	if !m.mayRevise(ch, msg.ChannelID, author, msg.SenderID) {
		log.Warn("dropped an edit or deletion by somebody who neither wrote the message nor runs the room",
			zap.String("author", author))
		return false
	}
	if msg.Revision.Kind == RevisionEdited && strings.TrimSpace(msg.Content) == strings.TrimSpace(said) {
		log.Info("dropped an edit that leaves the words as they were (a link preview, say)")
		return false
	}
	if !m.newest(key, msg.Revision.Kind, msg.Timestamp) {
		log.Info("dropped an edit or deletion older than one applied already, or after a deletion")
		return false
	}
	m.tellReviser(ch, msg, msg.Revision.Kind, msg.Content, msg.Timestamp, author, orig.CreatedAt)
	return true
}

// applyHeld applies a revision that came before msg, its original: an edit
// gives msg its current text; a deletion turns msg into its own deletion, so
// it is stored blank and runs no turn. A revision by a stranger is dropped.
func (m *Manager) applyHeld(ch Channel, msg *Message) {
	if !Revisions() || m.store == nil || msg.Revision.Kind == RevisionEdited || msg.Revision.Kind == RevisionDeleted {
		return
	}
	key := ch.ID() + "/" + msg.ID
	raw, found, err := m.store.KVGet(heldGroup, key)
	if err != nil || !found {
		return
	}
	_ = m.store.KVDelete(heldGroup, key)
	var h heldRevision
	if json.Unmarshal([]byte(raw), &h) != nil {
		return
	}
	if !m.mayRevise(ch, msg.ChannelID, msg.SenderID, h.By) {
		m.log.Warn("dropped an early edit or deletion by somebody who neither wrote the message nor runs the room",
			zap.String("channel_id", ch.ID()), zap.String("message_id", msg.ID), zap.String("by", h.By))
		return
	}
	if !m.newest(key, h.Kind, h.At) {
		return
	}
	orig := *msg
	if h.Raw != "" {
		orig.Metadata = map[string]any{"revision_of_id": h.Raw}
	}
	orig.Revision.Of = msg.ID
	m.tellReviser(ch, orig, h.Kind, h.Text, h.At, msg.SenderID, msg.Timestamp)
	switch h.Kind {
	case RevisionEdited:
		msg.Content = h.Text
	case RevisionDeleted:
		msg.Revision = Revision{Kind: RevisionDeleted, Of: msg.ID}
	}
}

// hold keeps an early revision; of several, the latest made.
func (m *Manager) hold(key string, msg Message) {
	h := heldRevision{Kind: msg.Revision.Kind, Text: msg.Content, By: msg.SenderID, At: msg.Timestamp}
	if raw, _ := msg.Metadata["revision_of_id"].(string); raw != "" {
		h.Raw = raw
	}
	if old, found, _ := m.store.KVGet(heldGroup, key); found {
		var prev heldRevision
		if json.Unmarshal([]byte(old), &prev) == nil && (prev.Kind == RevisionDeleted || !h.At.After(prev.At)) {
			return
		}
	}
	b, _ := json.Marshal(h)
	if err := m.store.KVSet(heldGroup, key, string(b), revisionKept); err != nil {
		m.log.Warn("could not hold an early edit or deletion", zap.Error(err))
	}
}

// newest records a revision made at at, and reports whether it is later than
// every one applied to the message before; nothing follows a deletion.
func (m *Manager) newest(key string, kind RevisionKind, at time.Time) bool {
	if last, found, _ := m.store.KVGet(lastRevisionGroup, key); found {
		if last == deletedMark {
			return false
		}
		if t, err := time.Parse(time.RFC3339Nano, last); err == nil && !at.After(t) {
			return false
		}
	}
	mark := at.UTC().Format(time.RFC3339Nano)
	if kind == RevisionDeleted {
		mark = deletedMark
	}
	if err := m.store.KVSet(lastRevisionGroup, key, mark, revisionKept); err != nil {
		m.log.Warn("could not record a revision", zap.Error(err))
	}
	return true
}

// originalOf is a stored message, found among the chat's latest.
func (m *Manager) originalOf(ch Channel, chat, id string) (store.StoredChannelMessage, bool) {
	rows, err := m.store.ListChannelMessages(chat, revisionLookback)
	if err != nil {
		return store.StoredChannelMessage{}, false
	}
	for _, r := range rows {
		if r.ID == ch.ID()+"/"+id || r.ID == id {
			return r, true
		}
	}
	return store.StoredChannelMessage{}, false
}

// applyEdit gives the stored original its edited text, so later turns read
// what it says now. An edit runs no turn of its own: it never answers,
// approves or starts anything a second time.
func (m *Manager) applyEdit(ch Channel, msg Message) error {
	return m.store.BlankChannelMessage(msg.ChannelID, []string{ch.ID() + "/" + msg.Revision.Of, msg.Revision.Of}, msg.Content)
}

// mayRevise reports whether by may change author's message in chat: the
// author may, and so may an admin of the room when the channel can say who
// that is.
func (m *Manager) mayRevise(ch Channel, chat, author, by string) bool {
	if by != "" && strings.EqualFold(author, by) {
		return true
	}
	r, ok := ch.(Roster)
	if !ok || by == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	members, known, err := r.Members(ctx, chat)
	if err != nil || !known {
		return false
	}
	for _, a := range members.Admins {
		if strings.EqualFold(a, by) {
			return true
		}
	}
	return false
}

// tellReviser hands a revision on, if anyone takes them.
func (m *Manager) tellReviser(ch Channel, msg Message, kind RevisionKind, text string, at time.Time, author string, sent time.Time) {
	m.mu.RLock()
	r := m.reviser
	m.mu.RUnlock()
	if r == nil {
		return
	}
	id := msg.Revision.Of
	if raw, _ := msg.Metadata["revision_of_id"].(string); raw != "" {
		id = raw
	}
	rev := Revised{Service: ch.Type(), Account: ch.ID(), Chat: msg.ChannelID, MessageID: id, Kind: kind,
		By: msg.SenderID, At: at, Author: author, Sent: sent}
	if kind == RevisionEdited {
		rev.Text = text
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := r.Revise(ctx, rev); err != nil {
		m.log.Warn("the reviser refused a revision", zap.String("channel_id", ch.ID()),
			zap.String("message_id", id), zap.Error(err))
	}
}
