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

// admitRevision decides whether an edit or deletion stands; the caller
// applies one that does, then calls revised. It refuses one nothing vouches
// for, an edit by anybody but the message's author, a deletion by somebody
// who neither wrote the message nor runs its room, one older than a revision
// already applied, and any after a deletion. One whose message has not
// arrived is held until it does.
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
	if !found {
		m.hold(key, msg)
		log.Info("holding an edit or deletion until its message arrives")
		return false
	}
	if !m.mayRevise(ch, msg.Revision.Kind, msg.ChannelID, orig.SenderID, msg.SenderID) {
		log.Warn("dropped an edit by somebody other than its author, or a deletion by somebody who neither wrote the message nor runs the room",
			zap.String("author", orig.SenderID))
		return false
	}
	if !m.later(key, msg.Timestamp) {
		// Delivered again, perhaps because memory could not take it: what
		// is owed for the message is handed on now.
		m.retryOwed(key)
		log.Info("dropped an edit or deletion older than one applied already, or after a deletion")
		return false
	}
	if msg.Revision.Kind == RevisionEdited && strings.TrimSpace(msg.Content) == strings.TrimSpace(orig.Content) {
		log.Info("dropped an edit that leaves the words as they are (a link preview, say)")
		return false
	}
	return true
}

// revised records an edit or deletion once it is applied, and tells the
// Reviser of it.
func (m *Manager) revised(ch Channel, msg Message) {
	if !Revisions() || m.store == nil {
		return
	}
	key := ch.ID() + "/" + msg.Revision.Of
	m.mark(key, msg.Revision.Kind, msg.Timestamp)
	orig, _ := m.originalOf(ch, msg.ChannelID, msg.Revision.Of)
	m.tellReviser(ch, msg, msg.Revision.Kind, msg.Content, msg.Timestamp, orig.SenderID, orig.CreatedAt)
}

// applyHeld applies a revision that came before msg, its original: an edit
// gives msg its current text; a deletion turns msg into its own deletion, so
// it is stored blank and runs no turn. A revision by anybody the message's
// author would not let change it is dropped.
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
	if !m.mayRevise(ch, h.Kind, msg.ChannelID, msg.SenderID, h.By) {
		m.log.Warn("dropped an early edit by somebody other than its author, or deletion by somebody who neither wrote the message nor runs the room",
			zap.String("channel_id", ch.ID()), zap.String("message_id", msg.ID), zap.String("by", h.By))
		return
	}
	if !m.later(key, h.At) {
		return
	}
	m.mark(key, h.Kind, h.At)
	orig := *msg
	orig.SenderID = h.By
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

// later reports whether a revision made at at is later than every one
// applied to the message before; nothing follows a deletion.
func (m *Manager) later(key string, at time.Time) bool {
	last, found, _ := m.store.KVGet(lastRevisionGroup, key)
	if !found {
		return true
	}
	if last == deletedMark {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, last)
	return err != nil || at.After(t)
}

// mark records a revision made at at as applied to the message.
func (m *Manager) mark(key string, kind RevisionKind, at time.Time) {
	v := at.UTC().Format(time.RFC3339Nano)
	if kind == RevisionDeleted {
		v = deletedMark
	}
	if err := m.store.KVSet(lastRevisionGroup, key, v, revisionKept); err != nil {
		m.log.Warn("could not record a revision", zap.Error(err))
	}
}

// originalOf is a stored message, looked up by its id.
func (m *Manager) originalOf(ch Channel, chat, id string) (store.StoredChannelMessage, bool) {
	r, found, err := m.store.ChannelMessageByID(chat, []string{ch.ID() + "/" + id, id})
	if err != nil {
		m.log.Warn("could not look up the message an edit or deletion names", zap.Error(err))
	}
	return r, found
}

// applyEdit gives the stored original its edited text, so later turns read
// what it says now. An edit runs no turn of its own: it never answers,
// approves or starts anything a second time.
func (m *Manager) applyEdit(ch Channel, msg Message) error {
	return m.store.BlankChannelMessage(msg.ChannelID, []string{ch.ID() + "/" + msg.Revision.Of, msg.Revision.Of}, msg.Content)
}

// mayRevise reports whether by may make this revision of author's message
// in chat: only the author edits; the author or an admin of the room, when
// the channel can say who that is, deletes. A deletion only takes words
// away; an edit would put them in the author's mouth.
func (m *Manager) mayRevise(ch Channel, kind RevisionKind, chat, author, by string) bool {
	if by != "" && strings.EqualFold(author, by) {
		return true
	}
	r, ok := ch.(Roster)
	if kind != RevisionDeleted || !ok || by == "" {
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
	m.handOn(ch.ID()+"/"+msg.Revision.Of, rev)
}

// owedGroup keeps revisions the Reviser could not take, by message, until it
// does: the latest for each message.
const owedGroup = "comms.revisions.owed"

// handOn tells the Reviser of a revision; one it cannot take is owed.
func (m *Manager) handOn(key string, rev Revised) {
	m.mu.RLock()
	r := m.reviser
	m.mu.RUnlock()
	if r == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := r.Revise(ctx, rev); err != nil {
		m.log.Warn("the reviser could not take a revision; it is owed", zap.String("channel_id", rev.Account),
			zap.String("message_id", rev.MessageID), zap.Error(err))
		b, _ := json.Marshal(rev)
		if err := m.store.KVSet(owedGroup, key, string(b), revisionKept); err != nil {
			m.log.Error("could not keep a revision the reviser owes", zap.Error(err))
		}
		return
	}
	// Whatever was owed for the message is older than this.
	_ = m.store.KVDelete(owedGroup, key)
}

// retryOwed hands on again the revisions owed for these messages, or all.
func (m *Manager) retryOwed(keys ...string) {
	if m.store == nil {
		return
	}
	if len(keys) == 0 {
		rows, err := m.store.KVList(owedGroup)
		if err != nil {
			m.log.Warn("could not list owed revisions", zap.Error(err))
			return
		}
		for _, r := range rows {
			keys = append(keys, r.Key)
		}
	}
	for _, key := range keys {
		raw, found, err := m.store.KVGet(owedGroup, key)
		if err != nil || !found {
			continue
		}
		var rev Revised
		if json.Unmarshal([]byte(raw), &rev) != nil {
			_ = m.store.KVDelete(owedGroup, key)
			continue
		}
		m.handOn(key, rev)
	}
}

// retryOwedEvery is how often owed revisions are handed on again.
const retryOwedEvery = 5 * time.Minute

// owedLoop hands owed revisions on until ctx ends.
func (m *Manager) owedLoop(ctx context.Context) {
	t := time.NewTicker(retryOwedEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if Revisions() {
				m.retryOwed()
			}
		}
	}
}
