package comms

import (
	"context"
	"encoding/json"
	"sort"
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
	// applyingGroup keeps the edit being applied to a message until the
	// Reviser was told of it; retryGroup revisions that could not be decided
	// or applied, until they are.
	applyingGroup = "comms.revisions.applying"
	retryGroup    = "comms.revisions.retry"
	revisionKept  = 7 * 24 * time.Hour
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
// arrived is held until it does. An error is no answer: the revision is
// neither refused nor held, and the caller keeps it owed.
func (m *Manager) admitRevision(ch Channel, msg Message) (bool, error) {
	if !Revisions() || m.store == nil || (msg.Revision.Kind != RevisionEdited && msg.Revision.Kind != RevisionDeleted) {
		return true, nil
	}
	log := m.log.With(zap.String("channel_id", ch.ID()), zap.String("revision_of", msg.Revision.Of),
		zap.String("kind", string(msg.Revision.Kind)), zap.String("by", msg.SenderID))
	if msg.SenderUnverified {
		log.Warn("dropped an edit or deletion nothing vouches for")
		return false, nil
	}
	key := ch.ID() + "/" + msg.Revision.Of
	orig, found, err := m.originalOf(ch, msg.ChannelID, msg.Revision.Of)
	if err != nil {
		return false, err
	}
	if !found {
		if err := m.hold(key, msg); err != nil {
			return false, err
		}
		log.Info("holding an edit or deletion until its message arrives")
		return false, nil
	}
	if !m.mayRevise(ch, msg.Revision.Kind, msg.ChannelID, orig.SenderID, msg.SenderID) {
		log.Warn("dropped an edit by somebody other than its author, or a deletion by somebody who neither wrote the message nor runs the room",
			zap.String("author", orig.SenderID))
		return false, nil
	}
	if !m.later(key, msg.Revision.Kind, msg.Timestamp) {
		// Delivered again, perhaps because memory could not take it: what
		// is owed for the message is handed on now.
		m.retryOwed(key)
		log.Info("dropped an edit or deletion older than one applied already, or after a deletion")
		return false, nil
	}
	if msg.Revision.Kind == RevisionEdited && strings.TrimSpace(msg.Content) == strings.TrimSpace(orig.Content) &&
		!m.applying(key, msg.Timestamp) {
		log.Info("dropped an edit that leaves the words as they are (a link preview, say)")
		return false, nil
	}
	return true, nil
}

// takeEdit applies an admitted edit and tells the Reviser. The edit is
// written down as being applied first, so one delivered again after a crash
// between the two is applied and told, not taken for an edit that changes
// nothing.
func (m *Manager) takeEdit(ch Channel, msg Message) error {
	key := ch.ID() + "/" + msg.Revision.Of
	if err := m.store.KVSet(applyingGroup, key, msg.Timestamp.UTC().Format(time.RFC3339Nano), revisionKept); err != nil {
		return err
	}
	if err := m.applyEdit(ch, msg); err != nil {
		return err
	}
	return m.revised(ch, msg)
}

// applying reports whether the edit made at at was being applied to the
// message when its run stopped.
func (m *Manager) applying(key string, at time.Time) bool {
	v, found, err := m.store.KVGet(applyingGroup, key)
	return err == nil && found && v == at.UTC().Format(time.RFC3339Nano)
}

// revised tells the Reviser of an edit or deletion once it is applied, and
// only then records it as done: one the Reviser was not told of (or that
// could not be kept owed) is taken again when it is delivered again.
func (m *Manager) revised(ch Channel, msg Message) error {
	if !Revisions() || m.store == nil {
		return nil
	}
	key := ch.ID() + "/" + msg.Revision.Of
	orig, _, err := m.originalOf(ch, msg.ChannelID, msg.Revision.Of)
	if err != nil {
		return err
	}
	if err := m.tellReviser(ch, msg, msg.Revision.Kind, msg.Content, msg.Timestamp, orig.SenderID, orig.CreatedAt); err != nil {
		return err
	}
	m.mark(key, msg.Revision.Kind, msg.Timestamp)
	_ = m.store.KVDelete(applyingGroup, key)
	return nil
}

// applyHeld applies a revision that came before msg, its original: an edit
// gives msg its current text; a deletion turns msg into its own deletion, so
// it is stored blank and runs no turn. Early revisions are held by who made
// them and decided now: those by anybody the message's author would not let
// change it are dropped; of the rest a deletion wins, else the latest edit.
func (m *Manager) applyHeld(ch Channel, msg *Message) error {
	if !Revisions() || m.store == nil || msg.Revision.Kind == RevisionEdited || msg.Revision.Kind == RevisionDeleted {
		return nil
	}
	key := ch.ID() + "/" + msg.ID
	raw, found, err := m.store.KVGet(heldGroup, key)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	held := heldOf(raw)
	var pick *heldRevision
	for _, by := range sortedKeys(held.By) {
		h := held.By[by]
		if !m.mayRevise(ch, h.Kind, msg.ChannelID, msg.SenderID, h.By) {
			m.log.Warn("dropped an early edit by somebody other than its author, or deletion by somebody who neither wrote the message nor runs the room",
				zap.String("channel_id", ch.ID()), zap.String("message_id", msg.ID), zap.String("by", h.By))
			continue
		}
		if pick == nil || h.replaces(*pick) {
			pick = &h
		}
	}
	if pick == nil || !m.later(key, pick.Kind, pick.At) {
		_ = m.store.KVDelete(heldGroup, key)
		return nil
	}
	h := *pick
	orig := *msg
	orig.SenderID = h.By
	if h.Raw != "" {
		orig.Metadata = map[string]any{"revision_of_id": h.Raw}
	}
	orig.Revision.Of = msg.ID
	if err := m.tellReviser(ch, orig, h.Kind, h.Text, h.At, msg.SenderID, msg.Timestamp); err != nil {
		return err
	}
	m.mark(key, h.Kind, h.At)
	_ = m.store.KVDelete(heldGroup, key)
	switch h.Kind {
	case RevisionEdited:
		msg.Content = h.Text
	case RevisionDeleted:
		msg.Revision = Revision{Kind: RevisionDeleted, Of: msg.ID}
	}
	return nil
}

// heldRevisions are the early revisions of one message, by who made them.
type heldRevisions struct {
	By map[string]heldRevision
}

// heldAuthors bounds how many people's early revisions one message holds.
const heldAuthors = 16

// heldOf reads a message's held revisions, in either form they were kept.
func heldOf(raw string) heldRevisions {
	var held heldRevisions
	if json.Unmarshal([]byte(raw), &held) == nil && len(held.By) > 0 {
		return held
	}
	held.By = map[string]heldRevision{}
	var one heldRevision
	if json.Unmarshal([]byte(raw), &one) == nil && one.Kind != "" {
		held.By[one.By] = one
	}
	return held
}

// replaces reports whether h decides over other: a deletion over an edit,
// and of two of a kind the later.
func (h heldRevision) replaces(other heldRevision) bool {
	if h.Kind != other.Kind {
		return h.Kind == RevisionDeleted
	}
	return h.At.After(other.At)
}

func sortedKeys(m map[string]heldRevision) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// hold keeps an early revision, apart for each person who made one; of a
// person's several, a deletion, else the latest edit.
func (m *Manager) hold(key string, msg Message) error {
	h := heldRevision{Kind: msg.Revision.Kind, Text: msg.Content, By: msg.SenderID, At: msg.Timestamp}
	if raw, _ := msg.Metadata["revision_of_id"].(string); raw != "" {
		h.Raw = raw
	}
	held := heldRevisions{By: map[string]heldRevision{}}
	old, found, err := m.store.KVGet(heldGroup, key)
	if err != nil {
		return err
	}
	if found {
		held = heldOf(old)
	}
	if prev, ok := held.By[h.By]; ok && !h.replaces(prev) {
		return nil
	} else if !ok && len(held.By) >= heldAuthors {
		m.log.Warn("dropped an early edit or deletion: too many people revised a message that has not arrived",
			zap.String("message", key))
		return nil
	}
	held.By[h.By] = h
	b, _ := json.Marshal(held)
	return m.store.KVSet(heldGroup, key, string(b), revisionKept)
}

// later reports whether a revision made at at is later than every one
// applied to the message before; nothing follows a deletion, and a deletion
// made in the same instant as an edit follows it.
func (m *Manager) later(key string, kind RevisionKind, at time.Time) bool {
	last, found, _ := m.store.KVGet(lastRevisionGroup, key)
	if !found {
		return true
	}
	if last == deletedMark {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, last)
	return err != nil || at.After(t) || (kind == RevisionDeleted && at.Equal(t))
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
func (m *Manager) originalOf(ch Channel, chat, id string) (store.StoredChannelMessage, bool, error) {
	r, found, err := m.store.ChannelMessageByID(chat, []string{ch.ID() + "/" + id, id})
	if err != nil {
		m.log.Warn("could not look up the message an edit or deletion names", zap.Error(err))
	}
	return r, found, err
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
func (m *Manager) tellReviser(ch Channel, msg Message, kind RevisionKind, text string, at time.Time, author string, sent time.Time) error {
	m.mu.RLock()
	r := m.reviser
	m.mu.RUnlock()
	if r == nil {
		return nil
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
	return m.handOn(ch.ID()+"/"+msg.Revision.Of, rev)
}

// owedGroup keeps revisions the Reviser could not take, by message, until it
// does: the latest for each message.
const owedGroup = "comms.revisions.owed"

// handOn tells the Reviser of a revision; one it cannot take is owed. The
// error is that it could be neither told nor kept owed.
func (m *Manager) handOn(key string, rev Revised) error {
	m.mu.RLock()
	r := m.reviser
	m.mu.RUnlock()
	if r == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := r.Revise(ctx, rev); err != nil {
		m.log.Warn("the reviser could not take a revision; it is owed", zap.String("channel_id", rev.Account),
			zap.String("message_id", rev.MessageID), zap.Error(err))
		b, _ := json.Marshal(rev)
		if err := m.store.KVSet(owedGroup, key, string(b), revisionKept); err != nil {
			m.log.Error("could not keep a revision the reviser owes", zap.Error(err))
			return err
		}
		return nil
	}
	// Whatever was owed for the message is older than this.
	_ = m.store.KVDelete(owedGroup, key)
	return nil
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
				m.retryRevisions()
				m.retryOwed()
			}
		}
	}
}

// owedRevision is a revision kept to be taken again: its account and the
// message that carried it.
type owedRevision struct {
	Channel string
	Msg     Message
}

// owe keeps a revision that could not be decided or applied, to be taken
// again by the owed loop; the error is that it could not be kept either.
func (m *Manager) owe(ch Channel, msg Message, why error) error {
	m.log.Warn("could not decide or apply an edit or deletion; it is kept and taken again",
		zap.String("channel_id", ch.ID()), zap.String("revision_of", msg.Revision.Of), zap.Error(why))
	msg.Done = nil
	b, err := json.Marshal(owedRevision{Channel: ch.ID(), Msg: msg})
	if err == nil {
		err = m.store.KVSet(retryGroup, ch.ID()+"/"+msg.ID, string(b), revisionKept)
	}
	if err != nil {
		m.log.Error("could not keep an edit or deletion to take again; the provider must deliver it again", zap.Error(err))
	}
	return err
}

// takeRevision decides and applies an edit or deletion; the error is that
// it could not.
func (m *Manager) takeRevision(ch Channel, msg Message) error {
	ok, err := m.admitRevision(ch, msg)
	if err != nil || !ok {
		return err
	}
	if msg.Revision.Kind == RevisionEdited {
		return m.takeEdit(ch, msg)
	}
	return m.blank(ch, msg)
}

// retryRevisions takes again every revision kept by owe; one taken, or
// refused, is let go.
func (m *Manager) retryRevisions() {
	rows, err := m.store.KVList(retryGroup)
	if err != nil {
		m.log.Warn("could not list edits and deletions to take again", zap.Error(err))
		return
	}
	for _, row := range rows {
		var o owedRevision
		if json.Unmarshal([]byte(row.Value), &o) != nil {
			_ = m.store.KVDelete(retryGroup, row.Key)
			continue
		}
		m.mu.RLock()
		entry := m.channels[o.Channel]
		m.mu.RUnlock()
		if entry == nil {
			continue
		}
		if err := m.takeRevision(entry.channel, o.Msg); err != nil {
			m.log.Warn("an edit or deletion still cannot be taken", zap.String("channel_id", o.Channel), zap.Error(err))
			continue
		}
		_ = m.store.KVDelete(retryGroup, row.Key)
	}
}
