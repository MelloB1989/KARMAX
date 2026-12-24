package runtime

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/whatsapp"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sources/gchat"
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
// KARMAX_MEMORY_FACTS on; with either off nothing here is wired.

// memoryRevisions reports whether edits and deletions reach memory.
func memoryRevisions() bool {
	return comms.Revisions() && memory.FactsFromEnv() != memory.FactsOff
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
	reviseHeld     = 500         // edited messages held at most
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

	mu      sync.Mutex
	routes  map[string]reviseRoute                        // by comms service
	rosters map[string]func(chatmemory.Chat) comms.Roster // by comms service
	held    []*heldChat                                   // oldest first
	count   int                                           // messages in held
	calls   []time.Time                                   // Again calls in the last hour
	timer   bool                                          // a flush is scheduled
}

type heldChat struct {
	service string
	chat    chatmemory.Chat
	syncer  rereader
	msgs    map[string]chatmemory.Message // by message id; the newest edit wins
	edited  map[string]time.Time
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
	defer m.mu.Unlock()
	m.routes[service] = r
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
		m.hold(r.Service, chat, route.Syncer, r)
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
}

func (m *memoryReviser) hold(service string, chat chatmemory.Chat, s rereader, r comms.Revised) {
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
	h := m.find(service, chat)
	if h == nil {
		h = &heldChat{service: service, chat: chat, syncer: s,
			msgs: map[string]chatmemory.Message{}, edited: map[string]time.Time{}}
		m.held = append(m.held, h)
	}
	if was, ok := h.edited[r.MessageID]; ok {
		if r.At.Before(was) {
			return // an older edit after a newer one
		}
	} else {
		m.count++
	}
	h.msgs[r.MessageID], h.edited[r.MessageID] = msg, r.At
	for m.Held > 0 && m.count > m.Held && len(m.held) > 0 {
		// Too many held: the oldest chat's edits are not read again. Memory
		// keeps what they said before, which is what it had without them.
		old := m.held[0]
		m.held, m.count = m.held[1:], m.count-len(old.msgs)
		m.Log.Warn("too many edits held; a chat's are not read again",
			zap.String("service", old.service), zap.Int("messages", len(old.msgs)))
	}
	m.schedule()
}

// schedule arranges one flush, if none is; m.mu is held.
func (m *memoryReviser) schedule() {
	if m.timer || len(m.held) == 0 {
		return
	}
	m.timer = true
	after := m.After
	if after == nil {
		after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	after(m.HoldFor, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		m.Flush(ctx)
	})
}

// Flush reads again up to PerFlush of the held chats, oldest first, within
// the hourly budget; the rest wait for the next flush.
func (m *memoryReviser) Flush(ctx context.Context) {
	m.mu.Lock()
	m.timer = false
	now := m.now()
	recent := m.calls[:0]
	for _, at := range m.calls {
		if now.Sub(at) < time.Hour {
			recent = append(recent, at)
		}
	}
	m.calls = recent
	var take []*heldChat
	for len(m.held) > 0 && len(take) < m.PerFlush && (m.PerHour <= 0 || len(m.calls) < m.PerHour) {
		h := m.held[0]
		m.held, m.count = m.held[1:], m.count-len(h.msgs)
		if len(h.msgs) == 0 {
			continue
		}
		take = append(take, h)
		m.calls = append(m.calls, now)
	}
	if len(m.held) > 0 {
		m.schedule()
	}
	m.mu.Unlock()
	for _, h := range take {
		ms := make([]chatmemory.Message, 0, len(h.msgs))
		for _, msg := range h.msgs {
			ms = append(ms, msg)
		}
		sort.Slice(ms, func(i, j int) bool { return ms[i].At.Before(ms[j].At) })
		if err := h.syncer.Again(ctx, h.chat, ms...); err != nil {
			m.Log.Warn("an edited chat could not be read again", zap.String("service", h.service), zap.Error(err))
		}
	}
}

// rosterSource is a chat-memory Source that knows who is in a chat
// (chatmemory.Roster), from a comms roster. A chat with no roster, or one
// the roster cannot describe, is unknown: never everybody.
type rosterSource struct {
	chatmemory.Source
	For func(chat chatmemory.Chat) comms.Roster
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
	return memory.Room{Members: append([]string(nil), m.People...)}, true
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
func startRevisions(mgr *comms.Manager, log *zap.Logger) *memoryReviser {
	if mgr == nil || !memoryRevisions() {
		return nil
	}
	m := newMemoryReviser(log)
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
	rosters := &accountRosters{New: func(account string) comms.Roster {
		if r := g.client.ChatRoster(account); r != nil {
			return r
		}
		return nil
	}}
	m.SetRoster("gchat", rosters.For)
	if g.chat != nil {
		g.chat.Recheck(&gchat.Rechecker{API: &limitedRevisions{API: g.client, PerHour: recheckPerHour}, Seen: g.seen, Reviser: m})
	}
}
