package runtime

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/whatsapp"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sources/gchat"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Edits and deletions → memory.
//
// A chat channel that learns a message was changed or taken back tells the
// comms Reviser (internal/comms/revise.go); Google Chat, which tells nobody,
// is re-read for them (gchat.Rechecker). The memoryReviser below hands each
// one to the chat-memory loop that reads that chat: a deletion makes memory
// forget what came only from that message (Syncer.Gone), and edits are held
// for a while and read again a chat at a time (Syncer.Again), so a burst of
// edits costs a few model calls, not one each. The same switch gives the
// loops a roster, so who was in a room decides who may be told what was said
// in it. All of it runs only with KARMAX_COMMS_REVISIONS=1 and
// KARMAX_MEMORY_FACTS=1 or told; otherwise nothing here is wired: with
// =mark memory does not know which message a note came from.

// memoryRevisions reports whether edits and deletions reach memory.
func memoryRevisions() bool {
	return comms.Revisions() && memory.FactsFromEnv().Learns()
}

// rereader is the part of a chat-memory syncer that revisions reach.
type rereader interface {
	Again(ctx context.Context, chat chatmemory.Chat, ms ...chatmemory.Message) error
	Gone(ctx context.Context, chat chatmemory.Chat, id string) error
}

// reviseRoute says which syncer reads a service's chats.
type reviseRoute struct {
	Syncer rereader
	// Account is the chat's account in memory for a revision's account;
	// false when that syncer does not read the account.
	Account func(account string) (string, bool)
	// Group says whether a chat may have more than two people in it; nil is
	// always, which leaves who may read it to the roster.
	Group func(chat string) bool
}

// revisionRoutes say, per comms service, how its chats are named in the
// chat-memory loop that reads them. WhatsApp revisions come from the one
// account KARMAX speaks through, which the wa-memory loop reads with no
// account; Google Chat's are named by the account, as in gchat-memory.
var revisionRoutes = map[string]reviseRoute{
	"whatsapp": {Account: func(string) (string, bool) { return "", true }, Group: whatsapp.IsGroupJID},
	"gchat":    {},
}

// Defaults for the memoryReviser.
const (
	reviseHoldFor  = time.Minute // edits are held this long before they are read again
	revisePerFlush = 3           // chats read again per flush
	revisePerHour  = 30          // chats read again per hour
	reviseHeld     = 500         // edited messages held before the fullest chat is read at once
	// reviseCeiling is how many edited messages are held at most, while
	// chats cannot be read; past it the oldest edits of the fullest chat go.
	reviseCeiling = 4 * reviseHeld
	// reviseBackoffMax is the longest a chat whose re-read failed waits.
	reviseBackoffMax = time.Hour
)

// memoryReviser is the comms.Reviser that keeps memory in step with edits
// and deletions.
type memoryReviser struct {
	HoldFor  time.Duration
	PerFlush int
	PerHour  int
	Held     int
	Now      func() time.Time
	// After runs f after d; nil is time.AfterFunc.
	After func(d time.Duration, f func())
	Log   *zap.Logger
	// Store keeps held edits until memory has read them again, so neither a
	// failed re-read nor a restart loses one; nil keeps them only here.
	Store heldStore

	mu       sync.Mutex
	routes   map[string]reviseRoute                        // by comms service
	rosters  map[string]func(chatmemory.Chat) comms.Roster // by comms service
	held     []*heldChat                                   // oldest first
	count    int                                           // messages in held
	calls    []time.Time                                   // Again calls in the last hour
	timer    bool                                          // a flush is scheduled
	reading  map[string]bool                               // being read again now, by heldEditKey
	gone     map[string]bool                               // deleted while being read again, by heldEditKey
	urgent   bool                                          // past Held: the next flush is now, for the fullest chat
	timerNow bool                                          // the flush arranged is at once
	failing  map[string]failing                            // chats whose re-read failed, by chatKey
}

// failing is a chat whose re-read failed: it waits on its own, and its
// tries are not taken from the budget healthy chats share.
type failing struct {
	fails     int
	notBefore time.Time
}

func chatKey(service string, chat chatmemory.Chat) string {
	return service + "\x00" + chat.Account + "\x00" + chat.ID
}

// heldStore is where held edits are kept (the store's KV memory).
type heldStore interface {
	KVSet(group, key, value string, ttl time.Duration) error
	KVDelete(group, key string) error
	KVList(group string) ([]store.KVEntry, error)
	KVGet(group, key string) (string, bool, error)
	KVClaim(group, key, value string, ttl time.Duration) (won bool, lapsed string, err error)
	KVDeleteIf(group, key, claim string) (bool, error)
}

// heldEditsGroup keeps each held edit, by service, account, chat and
// message, for at most heldEditsKept.
const (
	heldEditsGroup = "memory.revisions.held"
	heldEditsKept  = 7 * 24 * time.Hour
	// readingGroup names, by chat, the process that reads its edits again: one
	// at a time, or a slow one would tell memory an older edit last. A process
	// that stopped lets go after readingFor, which is longer than any flush.
	readingGroup = "memory.revisions.reading"
	readingFor   = 6 * time.Minute
)

// heldEdit is one held edit as kept in the store.
type heldEdit struct {
	Service string
	Chat    chatmemory.Chat
	Msg     chatmemory.Message
	Edited  time.Time
	Claim   string // new with every edit: one read is let go only while no other took its place
}

func heldEditKey(service string, chat chatmemory.Chat, id string) string {
	return service + "\x00" + chat.Account + "\x00" + chat.ID + "\x00" + id
}

// keep writes a held edit down; m.mu is held.
func (m *memoryReviser) keep(service string, chat chatmemory.Chat, msg chatmemory.Message, edited time.Time) error {
	if m.Store == nil {
		return nil
	}
	b, _ := json.Marshal(heldEdit{Service: service, Chat: chat, Msg: msg, Edited: edited, Claim: uuid.New().String()})
	return m.Store.KVSet(heldEditsGroup, heldEditKey(service, chat, msg.ID), string(b), heldEditsKept)
}

// kept is the edit the store holds for a message. Another process on this
// database may have taken a later edit, or the message's deletion: then it is
// not the one held here, or there is none.
func (m *memoryReviser) kept(service string, chat chatmemory.Chat, id string) (e heldEdit, found bool, err error) {
	raw, found, err := m.Store.KVGet(heldEditsGroup, heldEditKey(service, chat, id))
	if err != nil || !found {
		return e, false, err
	}
	return e, true, json.Unmarshal([]byte(raw), &e)
}

// asKept brings the edits taken for reading to what the store holds, and
// reports whether they may be read now: another process may be reading the
// chat, or the store may not answer. done lets the chat go.
func (m *memoryReviser) asKept(h *heldChat) (ok bool, done func()) {
	if m.Store == nil {
		return true, func() {}
	}
	key, me := chatKey(h.service, h.chat), uuid.New().String()
	if won, _, err := m.Store.KVClaim(readingGroup, key, `{"Claim":"`+me+`"}`, readingFor); err != nil || !won {
		return false, func() {}
	}
	done = func() { _, _ = m.Store.KVDeleteIf(readingGroup, key, me) }
	h.claims = map[string]string{}
	for id := range h.msgs {
		switch e, found, err := m.kept(h.service, h.chat, id); {
		case err != nil:
			done()
			return false, func() {}
		case !found:
			delete(h.msgs, id)
			delete(h.edited, id)
			m.mu.Lock()
			delete(m.reading, heldEditKey(h.service, h.chat, id))
			m.mu.Unlock()
		default:
			h.claims[id] = e.Claim
			if e.Edited.After(h.edited[id]) {
				h.msgs[id], h.edited[id] = e.Msg, e.Edited
			}
		}
	}
	return true, done
}

// unkeep lets a held edit go from the store; m.mu is held.
func (m *memoryReviser) unkeep(service string, chat chatmemory.Chat, id string) {
	if m.Store == nil {
		return
	}
	if err := m.Store.KVDelete(heldEditsGroup, heldEditKey(service, chat, id)); err != nil {
		m.Log.Warn("could not let a held edit go; it is read again after a restart", zap.Error(err))
	}
}

// restore holds again the edits a service's syncer had not read when the
// process stopped; Attach calls it.
func (m *memoryReviser) restore(service string, s rereader) {
	if m.Store == nil {
		return
	}
	rows, err := m.Store.KVList(heldEditsGroup)
	if err != nil {
		m.Log.Warn("could not read the held edits back", zap.Error(err))
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, row := range rows {
		var e heldEdit
		if json.Unmarshal([]byte(row.Value), &e) != nil || e.Service != service || e.Msg.ID == "" {
			continue
		}
		m.put(service, e.Chat, s, e.Msg, e.Edited)
		n++
	}
	if n > 0 {
		m.Log.Info("edits held before a restart are read again", zap.String("service", service), zap.Int("messages", n))
		m.bound()
		m.schedule()
	}
}

type heldChat struct {
	service string
	chat    chatmemory.Chat
	syncer  rereader
	msgs    map[string]chatmemory.Message // by message id; the newest edit wins
	edited  map[string]time.Time
	claims  map[string]string // what the store held of each when it was read (heldEdit.Claim)
}

func newMemoryReviser(log *zap.Logger) *memoryReviser {
	if log == nil {
		log = zap.NewNop()
	}
	return &memoryReviser{HoldFor: reviseHoldFor, PerFlush: revisePerFlush, PerHour: revisePerHour,
		Held: reviseHeld, Log: log, routes: map[string]reviseRoute{}, rosters: map[string]func(chatmemory.Chat) comms.Roster{}}
}

// Attach makes s the syncer that takes a service's revisions. A service
// with no route takes none.
func (m *memoryReviser) Attach(service string, s rereader) {
	r, ok := revisionRoutes[service]
	if m == nil || s == nil || !ok {
		return
	}
	r.Syncer = s
	m.mu.Lock()
	m.routes[service] = r
	m.mu.Unlock()
	m.restore(service, s)
}

// SetRoster says who is in a service's chats.
func (m *memoryReviser) SetRoster(service string, roster func(chatmemory.Chat) comms.Roster) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rosters[service] = roster
}

// rosterFor is who is in one of a service's chats, as the roster set now
// says; nil when none is.
func (m *memoryReviser) rosterFor(service string) func(chatmemory.Chat) comms.Roster {
	return func(chat chatmemory.Chat) comms.Roster {
		m.mu.Lock()
		f := m.rosters[service]
		m.mu.Unlock()
		if f == nil {
			return nil
		}
		return f(chat)
	}
}

func (m *memoryReviser) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// Revise takes one edit or deletion (comms.Reviser).
func (m *memoryReviser) Revise(ctx context.Context, r comms.Revised) error {
	if m == nil || !memoryRevisions() || r.MessageID == "" {
		return nil
	}
	m.mu.Lock()
	route, ok := m.routes[r.Service]
	m.mu.Unlock()
	if !ok {
		return nil
	}
	account := r.Account
	if route.Account != nil {
		if account, ok = route.Account(r.Account); !ok {
			return nil
		}
	}
	chat := chatmemory.Chat{ID: r.Chat, Account: account, IsGroup: route.Group == nil || route.Group(r.Chat)}
	switch r.Kind {
	case comms.RevisionDeleted:
		m.drop(r.Service, chat, r.MessageID)
		return route.Syncer.Gone(ctx, chat, r.MessageID) // no model call
	case comms.RevisionEdited:
		return m.hold(r.Service, chat, route.Syncer, r)
	}
	return nil
}

func (m *memoryReviser) find(service string, chat chatmemory.Chat) *heldChat {
	for _, h := range m.held {
		if h.service == service && h.chat.ID == chat.ID && h.chat.Account == chat.Account {
			return h
		}
	}
	return nil
}

// drop forgets an edit held for a message since deleted.
func (m *memoryReviser) drop(service string, chat chatmemory.Chat, id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h := m.find(service, chat); h != nil {
		if _, ok := h.msgs[id]; ok {
			delete(h.msgs, id)
			delete(h.edited, id)
			m.count--
		}
	}
	if k := heldEditKey(service, chat, id); m.reading[k] {
		if m.gone == nil {
			m.gone = map[string]bool{}
		}
		m.gone[k] = true
	}
	m.unkeep(service, chat, id)
}

func (m *memoryReviser) hold(service string, chat chatmemory.Chat, s rereader, r comms.Revised) error {
	author, sent := r.Author, r.Sent
	if author == "" {
		author = r.By
	}
	if sent.IsZero() {
		sent = r.At
	}
	msg := chatmemory.Message{ID: r.MessageID, Chat: r.Chat, Sender: author, Content: r.Text, At: sent}
	m.mu.Lock()
	defer m.mu.Unlock()
	if h := m.find(service, chat); h != nil {
		if was, ok := h.edited[r.MessageID]; ok && r.At.Before(was) {
			return nil // an older edit after a newer one
		}
	}
	if m.Store != nil {
		e, found, err := m.kept(service, chat, r.MessageID)
		if err != nil {
			return err
		}
		if found && r.At.Before(e.Edited) {
			return nil // another process holds a newer one
		}
	}
	// Written down first: an edit not kept is refused, and the comms
	// manager keeps it owed.
	if err := m.keep(service, chat, msg, r.At); err != nil {
		return err
	}
	m.put(service, chat, s, msg, r.At)
	m.bound()
	m.schedule()
	return nil
}

// put holds an edit unless a newer one of the message is held; m.mu is held.
func (m *memoryReviser) put(service string, chat chatmemory.Chat, s rereader, msg chatmemory.Message, edited time.Time) {
	h := m.find(service, chat)
	if h == nil {
		h = &heldChat{service: service, chat: chat, syncer: s,
			msgs: map[string]chatmemory.Message{}, edited: map[string]time.Time{}}
		m.held = append(m.held, h)
	}
	if was, ok := h.edited[msg.ID]; ok {
		if edited.Before(was) {
			return
		}
	} else {
		m.count++
	}
	h.msgs[msg.ID], h.edited[msg.ID] = msg, edited
}

// bound keeps the held edits within reach: past Held the fullest chat is
// read first, at once, rather than any being dropped; past the ceiling
// (chats that cannot be read) the oldest edits of the fullest chat go.
// m.mu is held.
func (m *memoryReviser) bound() {
	if m.Held <= 0 || m.count <= m.Held || len(m.held) == 0 {
		return
	}
	full := 0
	for i, h := range m.held {
		if len(h.msgs) > len(m.held[full].msgs) {
			full = i
		}
	}
	h := m.held[full]
	m.held = append(append([]*heldChat{h}, m.held[:full]...), m.held[full+1:]...)
	if ceiling := m.Held * (reviseCeiling / reviseHeld); m.count > ceiling {
		ids := make([]string, 0, len(h.msgs))
		for id := range h.msgs {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return h.edited[ids[i]].Before(h.edited[ids[j]]) })
		n := 0
		for _, id := range ids {
			if m.count <= ceiling {
				break
			}
			delete(h.msgs, id)
			delete(h.edited, id)
			m.unkeep(h.service, h.chat, id)
			m.count--
			n++
		}
		m.Log.Warn("too many edits held while chats cannot be read; a chat's oldest are not read again",
			zap.String("service", h.service), zap.Int("messages", n))
	}
	m.urgent = true
}

// schedule arranges one flush, if none is, and one at once past the held
// bound even when one is arranged for later; m.mu is held.
func (m *memoryReviser) schedule() {
	if len(m.held) == 0 || (m.timer && (!m.urgent || m.timerNow)) {
		return
	}
	m.timer = true
	wait := m.HoldFor
	if m.urgent {
		wait, m.timerNow = 0, true
	}
	after := m.After
	if after == nil {
		after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	after(wait, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		m.Flush(ctx)
	})
}

// Flush reads again up to PerFlush of the held chats, oldest first (the
// fullest first when too many are held), within the hourly budget; the rest
// wait for the next flush. A chat whose re-read failed waits on its own,
// longer after each failure, and its tries do not use the shared budget.
func (m *memoryReviser) Flush(ctx context.Context) {
	m.mu.Lock()
	m.timer, m.timerNow = false, false
	urgent := m.urgent
	m.urgent = false
	now := m.now()
	recent := m.calls[:0]
	for _, at := range m.calls {
		if now.Sub(at) < time.Hour {
			recent = append(recent, at)
		}
	}
	m.calls = recent
	var take []*heldChat
	var wait []*heldChat
	for len(m.held) > 0 && (len(take) < m.PerFlush || (urgent && len(take) == 0)) {
		h := m.held[0]
		m.held = m.held[1:]
		if len(h.msgs) == 0 {
			continue
		}
		f, failed := m.failing[chatKey(h.service, h.chat)]
		if failed && now.Before(f.notBefore) {
			wait = append(wait, h)
			continue
		}
		if !failed && m.PerHour > 0 && len(m.calls) >= m.PerHour {
			wait = append(wait, h)
			continue
		}
		m.count -= len(h.msgs)
		take = append(take, h)
		if !failed {
			m.calls = append(m.calls, now)
		}
		for id := range h.msgs {
			if m.reading == nil {
				m.reading = map[string]bool{}
			}
			m.reading[heldEditKey(h.service, h.chat, id)] = true
		}
	}
	m.held = append(wait, m.held...)
	if len(m.held) > 0 {
		m.schedule()
	}
	m.mu.Unlock()
	for _, h := range take {
		ok, done := m.asKept(h)
		if !ok {
			m.holdAgain(h)
			continue
		}
		ms := make([]chatmemory.Message, 0, len(h.msgs))
		for _, msg := range h.msgs {
			ms = append(ms, msg)
		}
		if len(ms) == 0 {
			done()
			continue
		}
		sort.Slice(ms, func(i, j int) bool { return ms[i].At.Before(ms[j].At) })
		err := h.syncer.Again(ctx, h.chat, ms...)
		m.mu.Lock()
		ck := chatKey(h.service, h.chat)
		if err != nil {
			// Held again, behind any newer edit of the same messages, and
			// read when this chat's own wait is over.
			// Its try goes back to the budget healthy chats share.
			if _, was := m.failing[ck]; !was && len(m.calls) > 0 {
				m.calls = m.calls[:len(m.calls)-1]
			}
			f := m.failing[ck]
			f.fails++
			backoff := m.HoldFor << min(f.fails, 12)
			if backoff <= 0 || backoff > reviseBackoffMax {
				backoff = reviseBackoffMax
			}
			f.notBefore = m.now().Add(backoff)
			if m.failing == nil {
				m.failing = map[string]failing{}
			}
			m.failing[ck] = f
			m.Log.Warn("an edited chat could not be read again; its edits are held and read again later",
				zap.String("service", h.service), zap.Duration("wait", backoff), zap.Error(err))
			for _, msg := range ms {
				if !m.gone[heldEditKey(h.service, h.chat, msg.ID)] {
					m.put(h.service, h.chat, h.syncer, msg, h.edited[msg.ID])
				}
			}
			m.bound()
		} else {
			delete(m.failing, ck)
			for _, msg := range ms {
				// Let go only when no newer edit of it was held meanwhile.
				if now := m.find(h.service, h.chat); now != nil {
					if _, again := now.edited[msg.ID]; again {
						continue
					}
				}
				if c := h.claims[msg.ID]; c == "" {
					m.unkeep(h.service, h.chat, msg.ID)
				} else if _, err := m.Store.KVDeleteIf(heldEditsGroup, heldEditKey(h.service, h.chat, msg.ID), c); err != nil {
					m.Log.Warn("could not let a held edit go; it is read again after a restart", zap.Error(err))
				}
			}
		}
		for _, msg := range ms {
			k := heldEditKey(h.service, h.chat, msg.ID)
			delete(m.reading, k)
			delete(m.gone, k)
		}
		m.schedule()
		m.mu.Unlock()
		done()
	}
}

// holdAgain holds a chat's edits that could not be read now for the next
// flush, behind any newer edit of the same messages. The try is not counted.
func (m *memoryReviser) holdAgain(h *heldChat) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, failed := m.failing[chatKey(h.service, h.chat)]; !failed && len(m.calls) > 0 {
		m.calls = m.calls[:len(m.calls)-1]
	}
	for id, msg := range h.msgs {
		k := heldEditKey(h.service, h.chat, id)
		if !m.gone[k] {
			m.put(h.service, h.chat, h.syncer, msg, h.edited[id])
		}
		delete(m.reading, k)
		delete(m.gone, k)
	}
	m.bound()
	m.schedule()
}

// rosterSource is a chat-memory Source that knows who is in a chat
// (chatmemory.Roster), from a comms roster. A chat with no roster, or one
// the roster cannot describe, is unknown: never everybody.
type rosterSource struct {
	chatmemory.Source
	For func(chat chatmemory.Chat) comms.Roster
	// Persons leaves out members that are apps, and keeps one of the operator's
	// own users where the source knows them.
	Persons bool
}

func (r rosterSource) Readers(ctx context.Context, chat chatmemory.Chat) (memory.Room, bool) {
	if r.For == nil {
		return memory.Room{}, false
	}
	ro := r.For(chat)
	if ro == nil {
		return memory.Room{}, false
	}
	if c, ok := ro.(*comms.CachedRoster); ok && c == nil {
		return memory.Room{}, false
	}
	m, known, err := ro.Members(ctx, chat.ID)
	if err != nil || !known || len(m.People) == 0 {
		return memory.Room{}, false
	}
	people := append([]string(nil), m.People...)
	if r.Persons {
		people = slices.DeleteFunc(people, func(p string) bool { return slices.Contains(m.Apps, p) })
		if src, ok := r.Source.(interface {
			Own(ctx context.Context) ([]string, bool)
		}); ok {
			own, known := src.Own(ctx)
			if !known {
				return memory.Room{}, false
			}
			seen := false
			people = slices.DeleteFunc(people, func(p string) bool {
				if !slices.Contains(own, p) {
					return false
				}
				again := seen
				seen = true
				return again
			})
		}
	}
	return memory.Room{Members: people}, true
}

// withRoster gives src the roster of a service's chats when edits and
// deletions reach memory; otherwise src is returned as it is.
func (m *memoryReviser) withRoster(service string, src chatmemory.Source) chatmemory.Source {
	if m == nil || src == nil || !memoryRevisions() {
		return src
	}
	return rosterSource{Source: src, For: m.rosterFor(service)}
}

// accountRosters keeps one cached roster per account.
type accountRosters struct {
	New func(account string) comms.Roster

	mu   sync.Mutex
	byID map[string]comms.Roster
}

func (a *accountRosters) For(chat chatmemory.Chat) comms.Roster {
	if a == nil || a.New == nil || chat.Account == "" {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.byID == nil {
		a.byID = map[string]comms.Roster{}
	}
	r, ok := a.byID[chat.Account]
	if !ok {
		r = a.New(chat.Account)
		a.byID[chat.Account] = r
	}
	return r
}

// Google Chat re-reads: one API call per space per tick, bounded per account
// per hour.
const recheckPerHour = 60

// limitedRevisions bounds a RevisionAPI's calls per account per hour; past
// the bound a space is unknown, so nothing is learnt from it, and other
// accounts are unaffected.
type limitedRevisions struct {
	API     gchat.RevisionAPI
	PerHour int
	Now     func() time.Time

	mu    sync.Mutex
	calls map[string][]time.Time
}

func (l *limitedRevisions) ChatRevisions(ctx context.Context, account, space string, since time.Time, max int) ([]gchat.Revision, bool, error) {
	now := time.Now
	if l.Now != nil {
		now = l.Now
	}
	t := now()
	l.mu.Lock()
	if l.calls == nil {
		l.calls = map[string][]time.Time{}
	}
	recent := l.calls[account][:0]
	for _, at := range l.calls[account] {
		if t.Sub(at) < time.Hour {
			recent = append(recent, at)
		}
	}
	if l.PerHour > 0 && len(recent) >= l.PerHour {
		l.calls[account] = recent
		l.mu.Unlock()
		return nil, false, nil
	}
	l.calls[account] = append(recent, t)
	l.mu.Unlock()
	return l.API.ChatRevisions(ctx, account, space, since, max)
}

// startRevisions wires edits and deletions into memory, when both switches
// are on: the comms manager's Reviser, and the roster of the WhatsApp chats
// KARMAX speaks in. Off, it returns nil and nothing is wired.
func startRevisions(mgr *comms.Manager, st heldStore, log *zap.Logger) *memoryReviser {
	if mgr == nil || !memoryRevisions() {
		return nil
	}
	m := newMemoryReviser(log)
	m.Store = st
	mgr.SetReviser(m)
	m.SetRoster("whatsapp", func(chatmemory.Chat) comms.Roster { return mgr.RosterOf("whatsapp") })
	m.Log.Info("edits and deletions reach memory, and rooms have rosters")
	return m
}

// google wires Google Chat in: its rosters, by account, and a re-read of
// each space the Chat source reads, within recheckPerHour calls per account.
func (m *memoryReviser) google(g *googleSources) {
	if m == nil || g == nil || g.client == nil {
		return
	}
	m.SetRoster("gchat", g.rosters())
	if g.chat != nil {
		g.chat.Recheck(&gchat.Rechecker{API: &limitedRevisions{API: g.client, PerHour: recheckPerHour}, Seen: g.seen, Reviser: m})
	}
}

// rosters are who is in each account's Google Chat spaces; nil without a login.
func (g *googleSources) rosters() func(chatmemory.Chat) comms.Roster {
	if g == nil || g.client == nil {
		return nil
	}
	return (&accountRosters{New: func(account string) comms.Roster {
		if r := g.client.ChatRoster(account); r != nil {
			return r
		}
		return nil
	}}).For
}
