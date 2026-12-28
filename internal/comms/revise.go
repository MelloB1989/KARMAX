package comms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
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
	Apps   []string // those of People that are no persons, where the service says so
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

// What became of a message is one row, its fate (store.MessageFate), read and
// written by compare-and-set in the one transaction that also stores the
// message, changes its stored text and queues what memory is to be told. So
// whatever the order edits, deletions and the message arrive in, a crash, a
// redelivery, the retry loop or a second process, the end is the same: a
// deletion once recorded wins, a deleted message's words are never stored
// again, an early edit is applied when its message comes, and memory is told
// from the queue (revision_outbox) of what was decided.

// heldRevision is an edit or deletion not decided yet: its message has not
// arrived, or who may make it could not be found out.
type heldRevision struct {
	Kind RevisionKind
	Told bool `json:",omitempty"` // memory was told, though the message never came
	Text string
	By   string
	At   time.Time
	Raw  string `json:",omitempty"` // the provider's id of the original
}

// heldRevisions are a message's undecided revisions, one for each person:
// a stranger's never stands in for the author's.
type heldRevisions map[string]heldRevision

// heldAuthors bounds how many people's revisions one message holds.
const heldAuthors = 16

// revisionKept is how long a revision is held or retried before it is
// given up.
const revisionKept = 7 * 24 * time.Hour

func heldOf(raw string) heldRevisions {
	h := heldRevisions{}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &h)
	}
	return h
}

func (h heldRevisions) String() string {
	if len(h) == 0 {
		return ""
	}
	b, _ := json.Marshal(map[string]heldRevision(h))
	return string(b)
}

func (h heldRevisions) deletion() bool {
	for _, x := range h {
		if x.Kind == RevisionDeleted {
			return true
		}
	}
	return false
}

// add keeps x unless the same person's held one decides over it; it reports
// whether anything changed.
func (h heldRevisions) add(x heldRevision) bool {
	if prev, ok := h[x.By]; ok {
		if !x.replaces(prev) {
			return false
		}
	} else if len(h) >= heldAuthors {
		return false
	}
	h[x.By] = x
	return true
}

// replaces reports whether h decides over other: a deletion over an edit,
// and of two of a kind the later.
func (h heldRevision) replaces(other heldRevision) bool {
	if h.Kind != other.Kind {
		return h.Kind == RevisionDeleted
	}
	return h.At.After(other.At)
}

func (h heldRevisions) people() []string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// fateKey is a message's key: its service, the account it came in on, its
// chat and its id. The chat is part of it: one id in two chats is two
// messages.
func fateKey(ch Channel, chat, id string) store.MessageKey {
	return store.MessageKey{Service: ch.Type(), Account: ch.ID(), Chat: chat, ID: id}
}

// ChatScopedIDs is a channel whose provider numbers messages per chat, so one
// id can name a message in each of two chats of one account (a Slack
// timestamp, say).
type ChatScopedIDs interface{ ChatScopedIDs() bool }

func chatScoped(ch Channel) bool {
	c, ok := ch.(ChatScopedIDs)
	return ok && c.ChatScopedIDs()
}

// ownID is a message's id on its account: the provider's, with the chat in
// front where the provider's alone can name two messages.
func ownID(ch Channel, chat, id string) string {
	if chatScoped(ch) {
		return chat + "/" + id
	}
	return id
}

// rowIDs are the ids a message may be stored under: the one with its chat,
// used where two chats have the same id; the account and the provider's id;
// and, the oldest, the provider's id alone. They are looked for within the chat.
func rowIDs(ch Channel, chat, id string) []string {
	ids := []string{ch.ID() + "/" + ownID(ch, chat, id)}
	if chatScoped(ch) {
		ids = append(ids, ch.ID()+"/"+id)
	}
	return append(ids, id)
}

// eventIDs are the ids a message's event may have, by the same forms.
func eventIDs(ch Channel, chat, id string) []string {
	ids := []string{InboundEventID(ch.ID(), ownID(ch, chat, id))}
	if chatScoped(ch) {
		ids = append(ids, InboundEventID(ch.ID(), id))
	}
	return ids
}

// fateTries bounds how often a decision is made again after a race.
const fateTries = 8

// takeRevision decides an edit or deletion against its message's fate and
// writes what comes of it. The error is that nothing could be written: the
// caller keeps the revision and tries again.
//
// stands is that a deletion was applied to a message that is there now, so
// the deletion itself is kept as a record of it; one held, refused or seen
// before is not.
func (m *Manager) takeRevision(ch Channel, msg Message) (stands bool, err error) {
	if msg.SenderUnverified {
		m.log.Warn("dropped an edit or deletion nothing vouches for", zap.String("channel_id", ch.ID()),
			zap.String("revision_of", msg.Revision.Of), zap.String("by", msg.SenderID))
		return false, nil
	}
	h := heldRevision{Kind: msg.Revision.Kind, Text: msg.Content, By: msg.SenderID, At: msg.Timestamp}
	if raw, _ := msg.Metadata["revision_of_id"].(string); raw != "" {
		h.Raw = raw
	}
	if h.Kind == RevisionDeleted {
		h.Text = "" // some providers send the deleted words along
	}
	stands, err = m.decide(ch, msg.ChannelID, msg.Revision.Of, &h)
	if err != nil && h.Kind == RevisionDeleted {
		// Hidden at once, from the fate alone; the deletion is decided,
		// and the words blanked, when the store answers again.
		if herr := m.hideFirst(ch, msg.ChannelID, msg.Revision.Of, h); herr == nil {
			m.log.Warn("could not apply a deletion yet; the message is hidden and the deletion decided later",
				zap.String("channel_id", ch.ID()), zap.String("revision_of", msg.Revision.Of), zap.Error(err))
			return false, nil
		}
	}
	return stands && h.Kind == RevisionDeleted, err
}

// hideFirst records a deletion that could not be decided in the message's
// fate alone, without reading or changing the stored message: readers show
// the message deleted from now on, and the retry loop decides it.
func (m *Manager) hideFirst(ch Channel, chat, id string, h heldRevision) error {
	key := fateKey(ch, chat, id)
	for try := 0; try < fateTries; try++ {
		rd, err := m.store.ReadFate(key, nil)
		if err != nil {
			return err
		}
		// Its row's id, should the store still read: an older form differs.
		if row, err := m.store.ReadFate(key, rowIDs(ch, chat, id)); err == nil && row.Found {
			rd.Fate.RowID = row.Orig.ID
		}
		f := rd.Fate
		if f.Deleted {
			return nil
		}
		held := heldOf(f.Held)
		held.add(h)
		if f.RowID == "" {
			f.RowID = storedID(ch, id)
		}
		if f.FirstAt == 0 {
			f.FirstAt = time.Now().UnixNano()
		}
		f.Held, f.Hide, f.NextAt = held.String(), true, time.Now().UnixNano()
		err = m.store.WriteFate(rd, nil, store.FateWrite{Fate: &f})
		if !errors.Is(err, store.ErrFateRace) {
			return err
		}
	}
	return store.ErrFateRace
}

// decide reads a message's fate, decides its held revisions and h (when
// given), and writes the outcome; on a race it reads and decides again.
//
// applied is that it was applied now to a message that is there.
func (m *Manager) decide(ch Channel, chat, id string, h *heldRevision) (applied bool, err error) {
	key, ids := fateKey(ch, chat, id), rowIDs(ch, chat, id)
	for try := 0; try < fateTries; try++ {
		rd, err := m.store.ReadFate(key, ids)
		if err != nil {
			return false, err
		}
		out := m.plan(ch, rd, h, nil)
		if !out.write {
			// Delivered again, perhaps because memory could not take it:
			// what it is owed for the message is handed on now.
			m.tellMemory(&key)
			return false, nil
		}
		err = m.store.WriteFate(rd, ids, out.w)
		if errors.Is(err, store.ErrFateRace) {
			continue
		}
		if err != nil {
			return false, err
		}
		m.scrubLater(out.w.Scrub)
		m.tellMemory(&key)
		return rd.Found && (out.deleted || out.edited != nil), nil
	}
	return false, store.ErrFateRace
}

// saveInbound stores an arriving message with its fate: an edit or deletion
// that came first is decided now, and msg carries the outcome (its text
// edited, or itself as its own deletion). A message stored already fails as
// SaveChannelMessage does.
//
// It is stored under the id an older KARMAX gives it (storedID), so that one
// run after a downgrade knows a redelivery, and finds the message to delete.
// Only where another chat's message has that id does it get the chat in its.
func (m *Manager) saveInbound(ch Channel, msg *Message, row store.StoredChannelMessage) error {
	row.ID = storedID(ch, msg.ID)
	err := m.saveInboundAs(ch, msg, row)
	if chatScoped(ch) && err != nil && isDuplicateMessage(err) {
		ids := rowIDs(ch, msg.ChannelID, msg.ID)
		if _, found, ferr := m.store.ChannelMessageByID(msg.ChannelID, ids); ferr == nil && !found {
			row.ID = ids[0]
			err = m.saveInboundAs(ch, msg, row)
		}
	}
	// Only a channel that waits for Done can have the provider deliver again.
	if err == nil && row.ID != msg.ID && msg.Done != nil {
		if last, now := m.marksPruned.Load(), time.Now(); now.Unix()-last > 3600 && m.marksPruned.CompareAndSwap(last, now.Unix()) {
			if perr := m.store.PruneMessageMarks(now.Add(-markKept)); perr != nil {
				m.log.Warn("could not remove old id marks", zap.Error(perr))
			}
		}
		if merr := m.store.MarkMessageID(msg.ID); merr != nil {
			m.log.Warn("could not mark a message's bare id; after a downgrade a redelivery of it is answered again",
				zap.String("channel_id", ch.ID()), zap.String("message_id", msg.ID), zap.Error(merr))
		}
	}
	return err
}

// markKept is how long a bare id stays marked: longer than any provider
// delivers a message again.
const markKept = 7 * 24 * time.Hour

// storedID is the id a message is stored under: its account and the
// provider's id, as before chats were part of it.
func storedID(ch Channel, id string) string { return ch.ID() + "/" + id }

func (m *Manager) saveInboundAs(ch Channel, msg *Message, row store.StoredChannelMessage) error {
	if !Revisions() {
		return m.store.SaveChannelMessage(row)
	}
	key, ids := fateKey(ch, msg.ChannelID, msg.ID), []string{row.ID}
	if chatScoped(ch) {
		ids = rowIDs(ch, msg.ChannelID, msg.ID)
	}
	for try := 0; try < fateTries; try++ {
		rd, err := m.store.ReadFate(key, ids)
		if err != nil {
			return err
		}
		if rd.Found {
			return fmt.Errorf("save channel message: %w", errDuplicateRow)
		}
		out := m.plan(ch, rd, nil, &arrival{msg: *msg, row: row})
		err = m.store.WriteFate(rd, ids, out.w)
		if errors.Is(err, store.ErrFateRace) {
			continue
		}
		if err != nil {
			return err
		}
		switch {
		case out.deleted:
			msg.Revision = Revision{Kind: RevisionDeleted, Of: msg.ID}
			msg.Content = deletedText
		case out.edited != nil:
			msg.Content = *out.edited
		}
		m.tellMemory(&key)
		return nil
	}
	return store.ErrFateRace
}

// errDuplicateRow is a message stored already.
var errDuplicateRow = errors.New("duplicate message id")

// deletedText is what a deleted message reads as.
const deletedText = "(deleted)"

// asStored gives a message delivered again what its fate made of it, so a
// redelivery never publishes a deleted message's words, nor ones replaced.
func (m *Manager) asStored(ch Channel, msg *Message) error {
	if !Revisions() || m.store == nil || msg.Revision.Kind != "" {
		return nil
	}
	rd, err := m.store.ReadFate(fateKey(ch, msg.ChannelID, msg.ID), rowIDs(ch, msg.ChannelID, msg.ID))
	if err != nil {
		return err
	}
	switch {
	case rd.Fate.Deleted || rd.Fate.Hide:
		msg.Revision = Revision{Kind: RevisionDeleted, Of: msg.ID}
		msg.Content = deletedText
	case rd.Found && rd.Fate.EditAt != 0:
		msg.Content = rd.Orig.Content
	}
	return nil
}

// Standing is a message's event as the message reads now: one that waited may
// have been edited or deleted since it was published. A deleted one is its own
// deletion, without its words.
func Standing(st *store.Store, evt bus.Event) (bus.Event, error) {
	if !Revisions() || st == nil || evt.Kind != EventCommsMessage {
		return evt, nil
	}
	str := func(k string) string { v, _ := evt.Payload[k].(string); return v }
	account, chat, id := str("karmax_channel_id"), str("channel_id"), str("message_id")
	if account == "" || id == "" {
		return evt, nil
	}
	rd, err := st.ReadFate(store.MessageKey{Service: str("channel_type"), Account: account, Chat: chat, ID: id},
		[]string{account + "/" + chat + "/" + id, account + "/" + id, id})
	if err != nil {
		return evt, err
	}
	p := maps.Clone(evt.Payload)
	switch {
	case rd.Fate.Deleted || rd.Fate.Hide:
		p["content"], p[PayloadRevision], p[PayloadRevisionOf] = deletedText, string(RevisionDeleted), id
	case rd.Found && rd.Fate.EditAt != 0:
		p["content"] = rd.Orig.Content
	default:
		return evt, nil
	}
	evt.Payload = p
	return evt, nil
}

// arrival is a message being stored.
type arrival struct {
	msg Message
	row store.StoredChannelMessage
}

// outcome is what plan made of a fate.
type outcome struct {
	w       store.FateWrite
	write   bool
	deleted bool    // the message is deleted
	edited  *string // the message's words now, when an edit was applied
}

// verdict is whether a person may make a revision.
type verdict int

const (
	refused verdict = iota
	allowed
	undecided // the room's admins could not be found out
)

// judge says whether by may make this revision of author's message in chat:
// only the author edits; the author or an admin of the room, when the channel
// can say who that is, deletes. A deletion only takes words away; an edit
// would put them in the author's mouth. A roster that cannot be read is no
// answer.
func (m *Manager) judge(ch Channel, kind RevisionKind, chat, author, by string) verdict {
	if by != "" && strings.EqualFold(author, by) {
		return allowed
	}
	r, ok := ch.(Roster)
	if kind != RevisionDeleted || !ok || by == "" {
		return refused
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	members, known, err := r.Members(ctx, chat)
	if err != nil {
		m.log.Warn("could not read who runs a room; the deletion is decided later", zap.String("channel_id", ch.ID()), zap.Error(err))
		return undecided
	}
	if !known {
		return refused
	}
	for _, a := range members.Admins {
		if strings.EqualFold(a, by) {
			return allowed
		}
	}
	return refused
}

// plan decides a fate: the revisions held for the message, h when given, and
// the message itself when it is arriving.
func (m *Manager) plan(ch Channel, rd store.FateRead, h *heldRevision, in *arrival) outcome {
	f := rd.Fate
	was := f
	key := f.Key
	log := m.log.With(zap.String("channel_id", ch.ID()), zap.String("chat", key.Chat), zap.String("message_id", key.ID))
	switch {
	case rd.Found:
		f.RowID = rd.Orig.ID
	case in != nil:
		f.RowID = in.row.ID
	case f.RowID == "":
		f.RowID = storedID(ch, key.ID)
	}
	var out outcome
	if in != nil {
		row := in.row
		out.w.Insert, out.write = &row, true
	}
	if f.Deleted {
		// Nothing follows a deletion, and its words are never stored again.
		if in != nil {
			out.w.Insert.Content, out.deleted = deletedText, true
		}
		return out
	}
	held := heldOf(f.Held)
	if h != nil && !held.add(*h) {
		log.Info("dropped an edit or deletion older than one held from the same person")
	}
	author, sent := "", time.Time{}
	switch {
	case in != nil:
		author, sent = in.msg.SenderID, in.msg.Timestamp
	case rd.Found:
		author, sent = rd.Orig.SenderID, rd.Orig.CreatedAt
	}
	now := time.Now()
	tell := func(x heldRevision) {
		rev := Revised{Service: ch.Type(), Account: ch.ID(), Chat: key.Chat, MessageID: key.ID, Kind: x.Kind,
			By: x.By, At: x.At, Author: author, Sent: sent}
		if x.Raw != "" {
			rev.MessageID = x.Raw
		}
		if x.Kind == RevisionEdited {
			rev.Text = x.Text
		}
		m.mu.RLock()
		r := m.reviser
		m.mu.RUnlock()
		if r == nil {
			return
		}
		b, _ := json.Marshal(rev)
		out.w.Outbox = append(out.w.Outbox, store.RevisionOutboxRow{ID: newID(),
			Seq: store.OutboxSeq(now.UnixNano(), x.Kind == RevisionDeleted), Body: string(b), CreatedAt: now.UnixNano()})
	}
	if author == "" {
		// Its message has not arrived: held until it does. Memory may know
		// the words another way (it reads chats itself), so a deletion
		// whose message does not come soon is told to it all the same.
		if f.FirstAt != 0 && now.Sub(time.Unix(0, f.FirstAt)) > unstoredAfter {
			for _, by := range held.people() {
				if x := held[by]; x.Kind == RevisionDeleted && !x.Told {
					tell(x)
					x.Told = true
					held[by] = x
					out.w.Scrub = &store.Scrub{Chat: key.Chat, EventIDs: eventIDs(ch, key.Chat, key.ID), Deleted: time.Now()}
				}
			}
		}
		if len(held) > 0 && f.FirstAt == 0 {
			f.FirstAt = now.UnixNano()
		}
		f.Held, f.Hide = held.String(), held.deletion()
		if f.Held != "" {
			f.NextAt = now.Add(time.Hour).UnixNano()
		}
		if f.FirstAt != 0 && now.Sub(time.Unix(0, f.FirstAt)) > revisionKept {
			log.Info("gave up edits or deletions whose message never arrived")
			out.w.Drop, out.write = rd.Exists, rd.Exists
			return out
		}
		if f != was {
			out.w.Fate, out.write = &f, true
		}
		return out
	}
	var del, edit *heldRevision
	rest := heldRevisions{}
	for _, by := range held.people() {
		x := held[by]
		switch m.judge(ch, x.Kind, key.Chat, author, x.By) {
		case refused:
			log.Warn("dropped an edit by somebody other than its author, or a deletion by somebody who neither wrote the message nor runs the room",
				zap.String("by", x.By), zap.String("author", author))
			continue
		case undecided:
			rest[by] = x
			continue
		}
		if x.Kind == RevisionDeleted {
			if del == nil || x.At.Before(del.At) {
				del = &x
			}
		} else if edit == nil || x.At.After(edit.At) {
			edit = &x
		}
	}
	text := ""
	switch {
	case in != nil:
		text = in.row.Content
	case rd.Found:
		text = rd.Orig.Content
	}
	switch {
	case del != nil:
		out.w.Scrub = &store.Scrub{Chat: key.Chat, EventIDs: eventIDs(ch, key.Chat, key.ID), Words: []string{text}, Deleted: time.Now()}
		if rd.Found {
			out.w.Scrub.Since = rd.Orig.CreatedAt
		}
		f.Deleted, f.Hide, f.Held, f.FirstAt, f.NextAt, f.Tries = true, false, "", 0, 0, 0
		out.deleted, out.w.Clear = true, true
		if in != nil {
			out.w.Insert.Content = deletedText
		} else {
			c := deletedText
			out.w.Content = &c
		}
		tell(*del)
		out.w.Fate, out.write = &f, true
		return out
	case edit != nil && edit.At.UnixNano() > f.EditAt:
		f.EditAt = edit.At.UnixNano()
		if strings.TrimSpace(edit.Text) != strings.TrimSpace(text) {
			t := edit.Text
			out.edited = &t
			if in != nil {
				out.w.Insert.Content = t
			} else {
				out.w.Content = &t
			}
			tell(*edit)
		} else {
			log.Info("an edit leaves the words as they are (a link preview, say)")
		}
	case edit != nil:
		log.Info("dropped an edit older than one applied already")
	}
	f.Held, f.Hide = rest.String(), rest.deletion()
	switch {
	case len(rest) == 0:
		f.FirstAt, f.NextAt, f.Tries = 0, 0, 0
	case f.FirstAt != 0 && now.Sub(time.Unix(0, f.FirstAt)) > revisionKept:
		m.giveUp(ch, key, rest)
		// A deletion given up keeps its message hidden: the words do not
		// come back for want of an answer.
		f.Held, f.FirstAt, f.NextAt, f.Tries = "", 0, 0, 0
	default:
		if f.FirstAt == 0 {
			f.FirstAt = now.UnixNano()
		}
		f.Tries++
		f.NextAt = now.Add(retryAfter(f.Tries)).UnixNano()
	}
	if !f.Deleted && !f.Hide && f.EditAt == 0 && f.Held == "" {
		out.w.Drop = rd.Exists
		out.write = out.write || rd.Exists || out.w.Content != nil || len(out.w.Outbox) > 0
		return out
	}
	if f != was || !rd.Exists {
		out.w.Fate, out.write = &f, true
	}
	if out.w.Content != nil || len(out.w.Outbox) > 0 {
		out.write = true
		if out.w.Fate == nil {
			out.w.Fate = &f
		}
	}
	return out
}

// retryAfter is how long after its tries an undecided revision is decided
// again: from a minute, doubling, to an hour.
func retryAfter(tries int) time.Duration {
	d := time.Minute
	for i := 1; i < tries && d < time.Hour; i++ {
		d *= 2
	}
	return min(d, time.Hour)
}

// giveUp tells the operator, once, of revisions that could not be decided
// within revisionKept.
func (m *Manager) giveUp(ch Channel, key store.MessageKey, rest heldRevisions) {
	what := "an edit"
	if rest.deletion() {
		what = "a deletion (the message stays hidden)"
	}
	text := fmt.Sprintf("Could not check for %s whether %s of a message in %s on %s was made by someone allowed to; it was given up.",
		humanAge(revisionKept), what, key.Chat, ch.ID())
	if err := m.RequestEscalation("", ch.ID(), text); err != nil {
		m.log.Warn("could not tell the operator of a revision given up", zap.Error(err))
	}
}

// unstoredAfter is how long a deletion waits for its message before memory is
// told of it without.
const unstoredAfter = time.Hour

// outboxRound bounds what one round tells memory, and outboxFails how many
// failures one account may have in it before its turn is over.
const (
	outboxRound = 1000
	outboxFails = 5
)

// tellMemory hands memory what it is owed: of one message, everything, at
// once; or (nil) what is due, deletions before all else and then the accounts
// by turns, so that none waits for another's. What memory cannot take now is
// tried again later, and given up (the operator told once) after
// revisionKept.
func (m *Manager) tellMemory(only *store.MessageKey) {
	m.mu.RLock()
	r := m.reviser
	m.mu.RUnlock()
	if r == nil || m.store == nil {
		return
	}
	if only != nil {
		rows, err := m.store.OutboxOf(*only)
		if err != nil {
			m.log.Warn("could not read what memory is owed", zap.Error(err))
			return
		}
		for _, o := range rows {
			// Told at once when it failed before; one taken by a run that
			// is telling it now (tries 0, due later) is left to it.
			if o.NextAt > time.Now().UnixNano() && o.Tries == 0 {
				return
			}
			if !m.tellOne(r, o) {
				return
			}
		}
		return
	}
	left := outboxRound
	for _, deletions := range []bool{true, false} {
		now := time.Now().UnixNano()
		accounts, err := m.store.DueOutboxAccounts(now)
		if err != nil {
			m.log.Warn("could not read what memory is owed", zap.Error(err))
			return
		}
		fails := map[string]int{}
		for len(accounts) > 0 && left > 0 {
			var again []string
			for _, a := range accounts {
				rows, err := m.store.DueRevisionOutbox(a, time.Now().UnixNano(), deletions, 1)
				if err != nil {
					m.log.Warn("could not read what memory is owed", zap.Error(err))
					return
				}
				if len(rows) == 0 || left == 0 {
					continue
				}
				left--
				if !m.tellOne(r, rows[0]) {
					fails[a]++
				}
				if fails[a] < outboxFails {
					again = append(again, a)
				}
			}
			accounts = again
		}
	}
	m.tellGivenUp()
}

// tellOne tells memory one revision, and reports whether it took it. The row
// is read as it is taken, and again once memory took it: a deletion made
// meanwhile, by any run, has changed what it says, and is told last.
func (m *Manager) tellOne(r Reviser, o store.RevisionOutboxRow) bool {
	now := time.Now()
	// Taken for a while: a second run does not tell it too meanwhile.
	body, won, err := m.store.ClaimRevisionOutbox(o.ID, o.NextAt, now.Add(tellLease).UnixNano())
	if err != nil || !won {
		return false
	}
	var rev Revised
	for {
		rev = Revised{}
		if json.Unmarshal([]byte(body), &rev) != nil {
			break // nobody can read it: it goes
		}
		if err = reviseWithin(r, rev); err != nil {
			break
		}
		settled, next, serr := m.store.SettleRevisionOutbox(o.ID, body, time.Now().Add(tellLease).UnixNano())
		switch {
		case serr != nil:
			m.log.Warn("memory took a revision but it could not be marked; it is told again", zap.Error(serr))
			return true
		case settled:
			return true
		case next == "":
			// Held longer than its lease: another run told it, and perhaps
			// what came after it.
			err = m.tellStanding(r, o.Key, rev)
			if err != nil {
				m.log.Warn("memory may hold an older edit than the last", zap.String("message_id", rev.MessageID), zap.Error(err))
			}
			return err == nil
		}
		body = next
	}
	if err == nil {
		_, _, _ = m.store.SettleRevisionOutbox(o.ID, body, 0)
		return true
	}
	tries := o.Tries + 1
	givenUp := now.Sub(time.Unix(0, o.CreatedAt)) > revisionKept
	if !givenUp {
		m.log.Warn("memory could not take a revision; it is tried again", zap.String("message_id", rev.MessageID), zap.Error(err))
	}
	_ = m.store.RetryRevisionOutbox(o.ID, tries, now.Add(retryAfter(tries)).UnixNano(), givenUp)
	return false
}

// reviseWithin hands memory one revision, and waits a minute at most.
func reviseWithin(r Reviser, rev Revised) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return r.Revise(ctx, rev)
}

// tellStanding tells memory what a message says now, when that is later than
// told.
func (m *Manager) tellStanding(r Reviser, key store.MessageKey, told Revised) error {
	if told.Kind == RevisionDeleted {
		return nil
	}
	rd, err := m.store.ReadFate(key, nil)
	if err == nil && rd.Fate.RowID != "" {
		rd, err = m.store.ReadFate(key, []string{rd.Fate.RowID})
	}
	switch {
	case err != nil:
		return err
	case rd.Fate.Deleted:
		told.Kind, told.Text, told.By, told.At = RevisionDeleted, "", told.Author, time.Now()
	case rd.Found && rd.Fate.EditAt > told.At.UnixNano():
		told.Text, told.At = rd.Orig.Content, time.Unix(0, rd.Fate.EditAt)
	default:
		return nil
	}
	return reviseWithin(r, told)
}

// tellGivenUp tells the operator, in one notice per account, of what memory
// never took; a notice that fails is tried again on the next round.
func (m *Manager) tellGivenUp() {
	rows, err := m.store.GivenUpOutbox(outboxRound)
	if err != nil {
		m.log.Warn("could not read what memory never took", zap.Error(err))
		return
	}
	for len(rows) > 0 {
		n := 1
		for n < len(rows) && rows[n].Key.Account == rows[0].Key.Account {
			n++
		}
		mine := rows[:n]
		rows = rows[n:]
		text := givenUpText(mine[0])
		if n > 1 {
			text = fmt.Sprintf("Memory could not take %d edits or deletions of messages on %s for %s; they were given up, and memory may still hold the old words.",
				n, mine[0].Key.Account, humanAge(revisionKept))
		}
		if m.RequestEscalation("", mine[0].Key.Account, text) != nil {
			continue
		}
		for _, o := range mine {
			_, _, _ = m.store.SettleRevisionOutbox(o.ID, o.Body, 0)
		}
	}
}

// tellLease is how long a run that took a revision to tell memory holds it.
const tellLease = 2 * time.Minute

func givenUpText(o store.RevisionOutboxRow) string {
	return fmt.Sprintf("Memory could not take an edit or deletion of a message in %s for %s; it was given up, and memory may still hold the old words.",
		o.Key.Chat, humanAge(revisionKept))
}

// scrubFor is how long after a deletion its words are looked for again: a
// turn that had read them may still write them down.
const scrubFor = 30 * time.Minute

type laterScrub struct {
	x     store.Scrub
	until time.Time
}

// scrubLater has a deleted message's words looked for again each round. The
// words are kept here only, never written down: a restart ends it.
func (m *Manager) scrubLater(x *store.Scrub) {
	if x == nil {
		return
	}
	m.scrubMu.Lock()
	defer m.scrubMu.Unlock()
	m.scrubs = append(m.scrubs, laterScrub{x: *x, until: time.Now().Add(scrubFor)})
}

func (m *Manager) scrubAgain() {
	m.scrubMu.Lock()
	todo := m.scrubs
	m.scrubs = nil
	m.scrubMu.Unlock()
	var keep []laterScrub
	for _, s := range todo {
		if err := m.store.ScrubWords(s.x); err != nil {
			m.log.Warn("could not look for a deleted message's words again", zap.Error(err))
		} else if time.Now().After(s.until) {
			continue
		}
		keep = append(keep, s)
	}
	m.scrubMu.Lock()
	m.scrubs = append(keep, m.scrubs...)
	m.scrubMu.Unlock()
}

// retryRevisionsEvery is how often undecided revisions are decided again,
// and memory told what it is owed.
var retryRevisionsEvery = time.Minute

// revisionLoop decides held revisions again and tells memory what it is
// owed, until ctx ends.
func (m *Manager) revisionLoop(ctx context.Context) {
	t := time.NewTicker(retryRevisionsEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if Revisions() {
				m.retryRevisions()
			}
		}
	}
}

// retryRevisions takes again what could not be written, decides again what
// is due, and tells memory what it is owed.
func (m *Manager) retryRevisions() {
	if m.store == nil {
		return
	}
	m.retryUnwritten()
	m.decideDue()
	m.scrubAgain()
	m.tellMemory(nil)
}

// fatesRound bounds what one round decides again, fateSlow the time one
// decision may take before its account's turn is over: a roster that does not
// answer holds up its own account only.
const (
	fatesRound = 200
	fateSlow   = 5 * time.Second
	parkNotice = "comms.parked"
)

// decideDue decides again what is due, one of each account in turn. What
// belongs to an account that is gone is put off, and parked after
// revisionKept: the operator is told once, and it is taken up again when the
// account is back.
func (m *Manager) decideDue() {
	now := time.Now()
	accounts, err := m.store.DueFateAccounts(now.UnixNano())
	if err != nil {
		m.log.Warn("could not read the revisions to decide again", zap.Error(err))
		return
	}
	m.unpark(now)
	due := map[string][]store.MessageFate{}
	var turns []string
	for _, a := range accounts {
		if _, there := m.getEntry(a); !there {
			m.park(a, now)
			continue
		}
		fs, err := m.store.DueFates(a, now.UnixNano(), fatesRound)
		if err != nil {
			m.log.Warn("could not read the revisions to decide again", zap.Error(err))
			continue
		}
		due[a], turns = fs, append(turns, a)
	}
	for left := fatesRound; len(turns) > 0 && left > 0; {
		var again []string
		for _, a := range turns {
			entry, there := m.getEntry(a)
			if !there || len(due[a]) == 0 || left == 0 {
				continue
			}
			f := due[a][0]
			due[a] = due[a][1:]
			left--
			at := time.Now()
			_, err := m.decide(entry.channel, f.Key.Chat, f.Key.ID, nil)
			if err != nil {
				m.log.Warn("could not decide a held edit or deletion again", zap.Error(err))
			}
			if err == nil && time.Since(at) < fateSlow {
				again = append(again, a)
			}
		}
		turns = again
	}
}

// park puts off the revisions of an account that is gone.
func (m *Manager) park(account string, now time.Time) {
	parked, err := m.store.DeferFates(account, now.UnixNano(), now.Add(time.Hour).UnixNano(), now.Add(-revisionKept).UnixNano())
	if err != nil || parked == 0 {
		return
	}
	won, _, err := m.store.KVClaim(parkNotice, account, now.UTC().Format(time.RFC3339), 0)
	if err != nil || !won {
		return
	}
	text := fmt.Sprintf("%d edits or deletions of messages on %s cannot be decided, because that account is not connected any more. "+
		"They are set aside (deleted messages stay hidden) until it is back.", parked, account)
	if err := m.RequestEscalation("", account, text); err != nil {
		m.log.Warn("could not tell the operator of revisions set aside", zap.Error(err))
		_ = m.store.KVDelete(parkNotice, account)
	}
}

// unpark takes up again what was set aside for accounts that are back.
func (m *Manager) unpark(now time.Time) {
	rows, err := m.store.KVList(parkNotice)
	if err != nil {
		return
	}
	for _, row := range rows {
		if _, there := m.getEntry(row.Key); !there {
			continue
		}
		if m.store.UnparkFates(row.Key, now.UnixNano()) == nil {
			_ = m.store.KVDelete(parkNotice, row.Key)
		}
	}
}

// unwrittenMax bounds the revisions kept here while the store takes none.
const unwrittenMax = 1000

// keepUnwritten keeps a revision the store would not take, to take again.
func (m *Manager) keepUnwritten(ch Channel, msg Message) {
	m.unwrittenMu.Lock()
	defer m.unwrittenMu.Unlock()
	if len(m.unwritten) >= unwrittenMax {
		m.log.Error("too many edits and deletions could not be written; one is dropped", zap.String("channel_id", ch.ID()))
		return
	}
	msg.Done = nil
	m.unwritten = append(m.unwritten, unwrittenRevision{ch: ch, msg: msg})
}

type unwrittenRevision struct {
	ch  Channel
	msg Message
}

func (m *Manager) retryUnwritten() {
	m.unwrittenMu.Lock()
	todo := m.unwritten
	m.unwritten = nil
	m.unwrittenMu.Unlock()
	for _, u := range todo {
		if _, err := m.takeRevision(u.ch, u.msg); err != nil {
			m.keepUnwritten(u.ch, u.msg)
		}
	}
}
