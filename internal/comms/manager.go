package comms

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/MelloB1989/karmax/internal/withheld"
	"io"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/fsscope"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// EventCommsMessage is the bus event kind for incoming communication messages.
const EventCommsMessage bus.EventKind = "comms.message"

// EventApprovalDecision is the bus event kind for an interactive approve/
// reject decision made on a channel's own UI (Slack's Approve/Reject buttons
// and anything else that reports one the same way).
const EventApprovalDecision bus.EventKind = "comms.approval_decision"

// Decision is one approve/reject choice a person made on a channel's
// interactive UI, reported back with who decided — the point of asking a
// role rather than a person is that the first answer wins, so the decider's
// identity travels with the decision, not just the outcome.
type Decision struct {
	ProposalID  string
	Approved    bool
	DeciderID   string // channel-native user id, e.g. a Slack user id
	DeciderName string
	ChannelID   string // the KARMAX channel id that reported it
	At          time.Time
}

// DecisionSource is implemented by channels that can report interactive
// decisions. Optional — most channels have no interactive UI — so it's
// checked with a type assertion rather than added to the Channel interface.
type DecisionSource interface {
	Decisions() <-chan Decision
}

// channelEntry pairs a Channel with its owning agent ID.
type channelEntry struct {
	channel Channel
	agentID string
	dnd     bool
}

type ChannelOptions struct {
	DND bool
}

// Manager owns all registered communication channels and routes messages
// between them, the event bus, and persistent storage.
type Manager struct {
	channels            map[string]*channelEntry
	lastIncomingTarget  map[string]string            // agentID -> last Discord channel ID
	lastIncomingTargets map[string]map[string]string // agentID -> KARMAX channel ID -> target
	operatorTargets     map[string]bool              // normalized targets that are the operator (never "proactive")
	operatorChats       map[string][]string          // KARMAX channel ID -> the operator's chats there, preferred first
	alertChats          map[string]string            // KARMAX channel ID -> the chat the operator named for alerts there
	alertChatShared     func(channelID, chat string) // told once when that chat turns out to be a group; may be nil
	operatorAccounts    func(target string) bool     // knows the operator's other ids; may be nil
	proactiveNotify     func(target, content string) // fired when a message is sent to a NON-operator target
	intercept           func(channelID string, msg Message) bool
	// durableAck republishes a redelivered message that was stored but may
	// not have been published (KARMAX_COMMS_DURABLE_ACK=1).
	durableAck bool
	// idsSince is when stored message ids began to name their account.
	reviser Reviser // told of edits and deletions (revise.go)
	run     run     // this process's run, for the send ledger (runs.go)

	scrubMu sync.Mutex
	scrubs  []laterScrub // deleted messages whose words are looked for again (revise.go)

	checksMu sync.Mutex
	checks   map[string]keptCheck // how to ask about sends of unknown outcome (once.go)

	unwrittenMu sync.Mutex
	unwritten   []unwrittenRevision // edits and deletions the store would not take (revise.go)

	unsettledMu sync.Mutex
	unsettled   map[string]unsettled // sends whose outcome the ledger would not take (once.go)
	spool       string               // the file they are kept in as well (spool.go)
	marksPruned atomic.Int64         // when old id marks were last removed (revise.go)
	idsOnce     sync.Once
	idsSince    time.Time
	bus         *bus.Log
	store       *store.Store
	log         *zap.Logger
	guard       *sendGuard
	mu          sync.RWMutex
}

// NewManager creates a Manager wired to the given bus, store, and logger.
func NewManager(b *bus.Log, s *store.Store, log *zap.Logger) *Manager {
	m := &Manager{
		channels:            make(map[string]*channelEntry),
		lastIncomingTarget:  make(map[string]string),
		lastIncomingTargets: make(map[string]map[string]string),
		operatorTargets:     make(map[string]bool),
		operatorChats:       make(map[string][]string),
		guard:               newSendGuard(),
		bus:                 b,
		store:               s,
		log:                 log,
		durableAck:          DurableAck(),
	}
	// The process makes one manager; it is the guard every send path uses.
	defaultManager.Store(m)
	return m
}

// SetProactiveNotifier registers a callback fired after a message is sent to a
// target that is NOT the operator (a proactive, act-and-inform notification).
func (m *Manager) SetProactiveNotifier(fn func(target, content string)) {
	m.mu.Lock()
	m.proactiveNotify = fn
	m.mu.Unlock()
}

// SetInterceptor registers a hook that sees each inbound message before it is
// published; returning true consumes it (an answer to an operator ask), so no
// agent turn runs on it. The message is still stored.
func (m *Manager) SetInterceptor(fn func(channelID string, msg Message) bool) {
	m.mu.Lock()
	m.intercept = fn
	m.mu.Unlock()
}

// RegisterOperatorTarget marks a target (phone/JID/chat) as the operator's own,
// so messages to it are treated as replies, not proactive outbound.
func (m *Manager) RegisterOperatorTarget(target string) {
	t := normalizeTarget(target)
	if t == "" {
		return
	}
	m.mu.Lock()
	m.operatorTargets[t] = true
	m.mu.Unlock()
}

// SetOperatorChats says which of a channel's chats are the operator's own, the
// preferred one first. Alerts go only there; with none, the channel gets none.
func (m *Manager) SetOperatorChats(channelID string, chats []string) {
	var known []string
	for _, c := range chats {
		if c = strings.TrimSpace(c); c != "" {
			known = append(known, c)
		}
	}
	m.mu.Lock()
	m.operatorChats[channelID] = known
	m.mu.Unlock()
}

// alertTargetFor is where an alert on this channel goes, or "" for nowhere: the
// chat they named for it, else the first of their chats known to be private, for
// others read a group.
func (m *Manager) alertTargetFor(channelID string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	e := m.channels[channelID]
	if e == nil {
		return ""
	}
	if chat := m.alertChats[channelID]; chat != "" {
		return chat
	}
	for _, c := range m.operatorChats[channelID] {
		if PrivateChat(e.channel.Type(), c) {
			return c
		}
	}
	return ""
}

// sharedAlertChats is the store group of named alert chats seen to be groups.
const sharedAlertChats = "comms.alertchat.shared"

func sharedAlertKey(channelID, chat string) string { return channelID + " " + chat }

// SetAlertChat names the chat a channel's alerts go to. The id need not show
// that the chat is private: naming it is the operator's word for that. It is
// not used, and shared is true, when the platform has shown it to be a group.
func (m *Manager) SetAlertChat(channelID, chat string) (shared bool) {
	chat = strings.TrimSpace(chat)
	if chat != "" && m.store != nil {
		_, seen, err := m.store.KVGet(sharedAlertChats, sharedAlertKey(channelID, chat))
		if err != nil {
			m.log.Warn("could not read whether the alert chat is a group", zap.String("channel_id", channelID), zap.Error(err))
		}
		shared = seen
	}
	if shared {
		chat = ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.alertChats == nil {
		m.alertChats = map[string]string{}
	}
	m.alertChats[channelID] = chat
	return shared
}

// OnSharedAlertChat installs what is told when a named alert chat turns out to
// be a group and stops getting alerts.
func (m *Manager) OnSharedAlertChat(fn func(channelID, chat string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.alertChatShared = fn
}

// noteSharedAlertChat stops alerts to a named chat once the platform says it
// is a group. A post nothing vouches for says nothing about a chat.
func (m *Manager) noteSharedAlertChat(channelID string, msg Message) {
	if to := audienceOf(msg); msg.SenderUnverified || to != AudienceGroup && to != AudiencePublic {
		return
	}
	m.mu.Lock()
	chat, tell := m.alertChats[channelID], m.alertChatShared
	space, _, _ := strings.Cut(chat, "/threads/")
	if chat == "" || strings.TrimSpace(msg.ChannelID) != space {
		m.mu.Unlock()
		return
	}
	m.alertChats[channelID] = ""
	m.mu.Unlock()
	m.log.Warn("the chat named for alerts is a group, so it gets no more alerts; name a private one in target_chat",
		zap.String("channel_id", channelID))
	if m.store != nil {
		if err := m.store.KVSet(sharedAlertChats, sharedAlertKey(channelID, chat), "group", 0); err != nil {
			m.log.Error("could not record that the alert chat is a group", zap.String("channel_id", channelID), zap.Error(err))
		}
	}
	if tell != nil {
		tell(channelID, chat)
	}
}

// sendAlert is the only way an alert leaves, and refuses any chat that is not
// one the operator configured. An empty target is refused too.
func (m *Manager) sendAlert(channelID, target, content string) error {
	m.mu.RLock()
	allowed := slices.Contains(m.operatorChats[channelID], target) || target != "" && m.alertChats[channelID] == target
	m.mu.RUnlock()
	if !allowed {
		m.log.Error("refusing an alert to a chat that is not the operator's", zap.String("channel_id", channelID))
		return fmt.Errorf("refusing an alert on channel %s: the target is not an operator chat", channelID)
	}
	if fallback, _ := m.fallsBack(channelID, target); fallback {
		// The default chat may have other readers.
		m.log.Error("refusing an alert that would go to the channel's default chat, not to the operator's; configure its url",
			zap.String("channel_id", channelID))
		return fmt.Errorf("refusing an alert on channel %s: the operator's chat has no address there", channelID)
	}
	return m.send(context.Background(), ProducerSystem, channelID, target, content, false)
}

func (m *Manager) fallsBack(channelID, target string) (fallback, reply bool) {
	entry, ok := m.getEntry(channelID)
	if !ok {
		return false, false
	}
	if f, can := entry.channel.(Fallbacker); can {
		return f.FallsBack(target)
	}
	return false, false
}

// SentToDefault reports that a message to target went to the channel's default
// chat, because target is not configured and the message is no reply to it.
func (m *Manager) SentToDefault(channelID, target string) bool {
	fallback, reply := m.fallsBack(channelID, target)
	return fallback && !reply
}

// SetOperatorAccounts installs what knows the operator's other ids, such as
// the one WhatsApp now addresses them by.
func (m *Manager) SetOperatorAccounts(fn func(target string) bool) {
	m.mu.Lock()
	m.operatorAccounts = fn
	m.mu.Unlock()
}

// isOperatorTarget reports whether a send target is the operator (so it should
// NOT trigger a proactive "sent" notification). Empty target = a reply/default
// (operator-facing). Whoever wrote last is not the operator for that, and with
// no operator chat configured nobody is.
func (m *Manager) isOperatorTarget(channelID, target string) bool {
	if strings.TrimSpace(target) == "" {
		return true
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	kind := ""
	if e := m.channels[channelID]; e != nil {
		kind = e.channel.Type()
	}
	t := ChatKey(kind, target)
	for _, c := range m.operatorChats[channelID] {
		if ChatKey(kind, c) == t {
			return true
		}
	}
	if chat := m.alertChats[channelID]; chat != "" && ChatKey(kind, chat) == t {
		return true
	}
	// These are phone numbers and WhatsApp ids: on another channel the same
	// text is somebody else's.
	if !isPhoneKind(kind) {
		return false
	}
	return m.operatorTargets[t] || m.operatorAccounts != nil && m.operatorAccounts(target)
}

// normalizeTarget reduces a target to comparable digits/id, stripping any
// "@domain" and ":device" suffix.
func normalizeTarget(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	if i := strings.IndexAny(s, "@:"); i >= 0 {
		s = s[:i]
	}
	return s
}

// Register adds a channel to the manager, associating it with the given agent.
func (m *Manager) Register(ch Channel, agentID string) error {
	return m.RegisterWithOptions(ch, agentID, ChannelOptions{})
}

// UseChannelNameResolver installs the package name resolver (SetNameResolver),
// so an answer addressed by a contact's name is matched to the chat it goes to:
// the channel of the answer's account resolves the name the same way a send
// does. A name whose account has no channel, or a channel that cannot resolve
// names, leaves no match.
func (m *Manager) UseChannelNameResolver() {
	SetNameResolver(func(ctx context.Context, service, account, target string) (string, bool) {
		m.mu.RLock()
		entry, ok := m.channels[account]
		m.mu.RUnlock()
		if !ok || entry.channel.Type() != service {
			return "", false
		}
		if r, ok := entry.channel.(ChatResolver); ok {
			return r.ResolveChat(ctx, target)
		}
		return "", false
	})
}

// RegisterWithOptions adds a channel with runtime behavior flags.
func (m *Manager) RegisterWithOptions(ch Channel, agentID string, opts ChannelOptions) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.channels[ch.ID()]; exists {
		return fmt.Errorf("channel %s already registered", ch.ID())
	}

	m.channels[ch.ID()] = &channelEntry{
		channel: ch,
		agentID: agentID,
		dnd:     opts.DND,
	}
	// A channel that sees the account's own sends reports them, so a send
	// made around comms is recorded too (echo.go).
	if es, ok := ch.(EchoSender); ok {
		typ := ch.Type()
		es.SetEchoSink(func(e Echo) {
			if e.ChannelType == "" {
				e.ChannelType = typ
			}
			m.recordEcho(e)
		})
	}

	m.log.Info("channel registered",
		zap.String("channel_id", ch.ID()),
		zap.String("channel_type", ch.Type()),
		zap.String("agent_id", agentID),
		zap.Bool("dnd", opts.DND),
	)
	return nil
}

// StartAll starts every registered channel and spawns a goroutine per channel
// to read incoming messages, persist them, and publish bus events.
func (m *Manager) StartAll(ctx context.Context) error {
	entries := m.snapshotEntries()

	var failures []string
	for id, entry := range entries {
		if err := entry.channel.Start(ctx); err != nil {
			m.log.Error("failed to start channel",
				zap.String("channel_id", id),
				zap.Error(err),
			)
			_ = m.store.UpdateChannelStatus(id, "failed")
			failures = append(failures, fmt.Sprintf("%s: %v", id, err))
			continue
		}

		_ = m.store.UpdateChannelStatus(id, "connected")
		m.log.Info("channel started", zap.String("channel_id", id))

		go m.readLoop(ctx, entry)
		if ds, ok := entry.channel.(DecisionSource); ok {
			go m.decisionLoop(ctx, ds)
		}
	}

	if m.store != nil {
		go m.revisionLoop(ctx)
		if SendOnce() {
			m.runID() // the run's entry and the ledger's sweep start with the daemon
		}
	}

	if len(failures) > 0 {
		err := fmt.Errorf("failed to start comms channels: %s", strings.Join(failures, "; "))
		for id, entry := range entries {
			for _, failure := range failures {
				if strings.HasPrefix(failure, id+":") {
					m.publishCritical(entry.agentID, id, "communication channel failed to start", map[string]any{
						"error": failure,
					})
					_ = m.AlertAlternative(entry.agentID, id, "Critical KARMAX channel failure: "+failure)
				}
			}
		}
		return err
	}

	return nil
}

// readLoop drains incoming messages from a channel, persists each one, and
// publishes a bus event.
func (m *Manager) readLoop(ctx context.Context, entry *channelEntry) {
	ch := entry.channel
	agentID := entry.agentID

	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch.IncomingMessages():
			if !ok {
				m.log.Info("incoming message channel closed",
					zap.String("channel_id", ch.ID()),
				)
				return
			}

			if msg.ID == "" {
				msg.ID = uuid.New().String()
			}
			done := func(err error) {
				if msg.Done != nil {
					msg.Done(err)
				}
			}
			// An edit or deletion is decided against its message's fate and
			// written with it in one transaction (revise.go). One the store
			// would not take is kept and taken again, and not acknowledged,
			// so a provider that delivers again does.
			revision := msg.Revision.Kind == RevisionEdited || msg.Revision.Kind == RevisionDeleted
			if Revisions() && m.store != nil && revision && msg.Revision.Of != "" {
				stands, err := m.takeRevision(ch, msg)
				if err != nil {
					m.log.Error("could not write an edit or deletion; it is taken again",
						zap.String("channel_id", ch.ID()), zap.String("revision_of", msg.Revision.Of), zap.Error(err))
					m.keepUnwritten(ch, msg)
					done(err)
					continue
				}
				if !stands {
					// An edit, or a deletion held, refused or seen before:
					// nothing more is stored or published.
					done(nil)
					continue
				}
			}
			pending := InboundEventID(ch.ID(), ownID(ch, msg.ChannelID, msg.ID))
			wasPending := false
			// Only a channel that waits for Done can have the provider
			// deliver again; one that answered already (Done unset) is
			// handled as before the switch, so a failed mark loses nothing.
			waits := msg.Done != nil
			if m.durableAck && waits {
				// Marked pending before it is stored and cleared once it is
				// published, so a message stored but never published is told
				// apart from one published before the switch was on.
				var err error
				if _, wasPending, err = m.store.KVGet(pendingGroup, pending); err == nil && !wasPending {
					err = m.store.KVSet(pendingGroup, pending, "1", pendingTTL)
				}
				if err != nil {
					m.log.Error("could not mark an inbound message pending; the provider must deliver it again",
						zap.String("channel_id", ch.ID()), zap.String("message_id", msg.ID), zap.Error(err))
					done(err)
					continue
				}
			}

			// An edit says what it replaces; a deletion is kept as a record.
			msg.Content = revisedContent(msg)

			// Persist to store.
			metaJSON, _ := json.Marshal(msg.Metadata)
			err := m.storedBefore(ch, msg)
			if err == nil {
				err = m.saveInbound(ch, &msg, store.StoredChannelMessage{
					// Two accounts in one chat see one message under the
					// provider's one id; each keeps its own copy. So does each
					// of two chats a provider gives one id (ChatScopedIDs).
					ID:          storedID(ch, msg.ID),
					ChannelID:   msg.ChannelID,
					ChannelType: msg.ChannelType,
					SenderID:    msg.SenderID,
					SenderName:  msg.SenderName,
					Direction:   string(msg.Direction),
					Content:     msg.Content,
					ReplyToID:   msg.ReplyToID,
					Metadata:    string(metaJSON),
					CreatedAt:   msg.Timestamp,
				})
			}
			if err != nil {
				// A message id we have already stored is a REDELIVERY, not a
				// failure. Slack resends when an ack is slow, and an agent turn
				// takes longer than Slack waits — so this is the ordinary case
				// on any message that makes the agent think.
				//
				// Returning here is the point. Carrying on would publish the
				// event a second time and run the whole turn again: another
				// model call billed, and — for a message like "spin up a
				// sandbox and raise a PR" — the work done twice. The reply
				// de-duplicator downstream catches the second ANSWER, which is
				// what hid this: the operator sees one reply and never learns
				// the side effects happened twice.
				if isDuplicateMessage(err) {
					// Marked pending under its older id, before the update.
					if older := InboundEventID(ch.ID(), msg.ID); older != pending && errors.Is(err, errStoredBefore) {
						if _, left, _ := m.store.KVGet(pendingGroup, older); left {
							_ = m.store.KVSet(pendingGroup, pending, "1", pendingTTL)
							_ = m.store.KVDelete(pendingGroup, older)
							wasPending = true
						}
					}
					// What its fate made of it, should it be published now.
					if err := m.asStored(ch, &msg); err != nil {
						m.log.Error("could not read a redelivered message's fate; the provider must deliver it again",
							zap.String("channel_id", ch.ID()), zap.String("message_id", msg.ID), zap.Error(err))
						done(err)
						continue
					}
					m.log.Info("ignoring a redelivered message",
						zap.String("channel_id", ch.ID()),
						zap.String("message_id", msg.ID),
					)
					// With durable acknowledgement on, a message stored but
					// never published (the publish failed, or the process
					// died between the two) is published now. Its event id
					// is the message's own, so the bus keeps the first one
					// when it was published after all: no second turn.
					if !m.durableAck || !waits {
						// A mark left from when the switch was on still
						// means stored but never published.
						if _, left, _ := m.store.KVGet(pendingGroup, pending); !left {
							done(nil)
							continue
						}
						wasPending = true
					}
					if !wasPending {
						// Published before: only the mark just made goes.
						_ = m.store.KVDelete(pendingGroup, pending)
						done(nil)
						continue
					}
					m.mu.Lock()
					intercept := m.intercept
					m.mu.Unlock()
					if intercept != nil && msg.Revision.Kind != RevisionDeleted && intercept(ch.ID(), msg) {
						done(m.store.KVDelete(pendingGroup, pending))
						continue
					}
					done(m.published(agentID, ch, msg, pending))
					continue
				}
				m.log.Error("failed to persist channel message",
					zap.String("channel_id", ch.ID()),
					zap.String("message_id", msg.ID),
					zap.Error(err),
				)
				if m.durableAck && waits {
					done(err) // not stored: the provider delivers it again
					continue
				}
			}

			// Record the last incoming Discord channel ID for this agent.
			m.mu.Lock()
			m.lastIncomingTarget[agentID] = msg.ChannelID
			if m.lastIncomingTargets[agentID] == nil {
				m.lastIncomingTargets[agentID] = make(map[string]string)
			}
			m.lastIncomingTargets[agentID][ch.ID()] = msg.ChannelID
			intercept := m.intercept
			m.mu.Unlock()
			if intercept != nil && msg.Revision.Kind != RevisionDeleted && intercept(ch.ID(), msg) {
				if m.durableAck && waits {
					_ = m.store.KVDelete(pendingGroup, pending)
				}
				done(nil)
				continue
			}

			if !m.durableAck || !waits {
				_ = m.publishInbound(agentID, ch, msg)
				done(nil)
				continue
			}
			done(m.published(agentID, ch, msg, pending))
		}
	}
}

// revisedContent is the text an inbound message is stored and published
// with: an edit says which message it replaces, and a deletion is a record
// that one was deleted. Anything else is its own text.
func revisedContent(msg Message) string {
	switch msg.Revision.Kind {
	case RevisionEdited:
		return fmt.Sprintf("(edited: this replaces message %s) %s", msg.Revision.Of, msg.Content)
	case RevisionDeleted:
		return fmt.Sprintf("(message %s was deleted)", msg.Revision.Of)
	}
	return msg.Content
}

// forget takes a deleted message's text out of the stored history, on the
// account that received it, under either row id it may be stored with. With
// KARMAX_COMMS_REVISIONS=1 its fate did that already (revise.go).
func (m *Manager) forget(ch Channel, msg Message) error {
	if m.store == nil || msg.Revision.Of == "" || Revisions() {
		return nil
	}
	err := m.store.BlankChannelMessage(msg.ChannelID, rowIDs(ch, msg.ChannelID, msg.Revision.Of), deletedText)
	if err != nil {
		m.log.Error("could not take a deleted message out of the history",
			zap.String("channel_id", ch.ID()), zap.String("message_id", msg.Revision.Of), zap.Error(err))
	}
	return err
}

// bareIDsKept is how long after ids began to name their account a message
// stored under the provider's id alone, before the update, is still looked
// for: a redelivery across the update is then known.
const bareIDsKept = 14 * 24 * time.Hour

// errStoredBefore marks a message stored before ids named their account.
var errStoredBefore = errors.New("duplicate: stored before ids named their account")

// storedBefore is errStoredBefore when msg was stored under the provider's id
// alone in the last bareIDsKept, while that can still be the case.
//
// Where ids name their chat too, a message stored under either older form is
// looked for in its own chat, always: the same id in another chat is another
// message.
func (m *Manager) storedBefore(ch Channel, msg Message) error {
	if chatScoped(ch) {
		if _, found, err := m.store.ChannelMessageByID(msg.ChannelID, rowIDs(ch, msg.ChannelID, msg.ID)[1:]); err != nil {
			m.log.Warn("could not look for a message under its older ids", zap.Error(err))
		} else if found {
			return errStoredBefore
		}
		return nil
	}
	since := m.perAccountSince()
	if time.Since(since) > bareIDsKept || msg.ID == "" {
		return nil
	}
	found, err := m.store.ChannelMessageExists(msg.ID, since.Add(-bareIDsKept))
	if err != nil {
		m.log.Warn("could not look for a message under its bare id", zap.Error(err))
		return nil
	}
	if found {
		return errStoredBefore
	}
	return nil
}

// perAccountIDsGroup and perAccountIDsKey hold when stored message ids began
// to name their account.
const (
	perAccountIDsGroup = "comms.ids"
	perAccountIDsKey   = "per_account_since"
)

// perAccountSince is when stored message ids began to name their account,
// written the first time it is asked.
func (m *Manager) perAccountSince() time.Time {
	m.idsOnce.Do(func() {
		now := time.Now().UTC()
		m.idsSince = now
		if v, ok, err := m.store.KVGet(perAccountIDsGroup, perAccountIDsKey); err == nil && ok {
			if t, perr := time.Parse(time.RFC3339Nano, v); perr == nil {
				m.idsSince = t
				return
			}
		}
		_ = m.store.KVSet(perAccountIDsGroup, perAccountIDsKey, now.Format(time.RFC3339Nano), 0)
	})
	return m.idsSince
}

// pendingGroup holds inbound messages stored but not yet published, under
// their event id; pendingTTL is longer than any provider keeps redelivering.
const (
	pendingGroup = "comms.inbound.pending"
	pendingTTL   = 7 * 24 * time.Hour
)

// published publishes an inbound message and clears its pending mark. An
// error means the provider must deliver it again.
func (m *Manager) published(agentID string, ch Channel, msg Message, pending string) error {
	if err := m.publishInbound(agentID, ch, msg); err != nil {
		return err
	}
	if err := m.store.KVDelete(pendingGroup, pending); err != nil {
		m.log.Warn("published an inbound message but could not clear its pending mark",
			zap.String("message_id", msg.ID), zap.Error(err))
	}
	return nil
}

// InboundEventID is the bus id of an inbound message's event: the same message
// on the same channel always has the same one, so publishing it again is a
// no-op on the bus.
func InboundEventID(channelID, messageID string) string {
	return "comms:" + channelID + ":" + messageID
}

// publishInbound publishes an inbound message's event.
func (m *Manager) publishInbound(agentID string, ch Channel, msg Message) error {
	if msg.Revision.Kind == RevisionDeleted {
		// A deletion runs no turn: the message it names is taken out of
		// the history later turns read, and nothing is published.
		return m.forget(ch, msg)
	}
	m.noteSharedAlertChat(ch.ID(), msg)
	// Surface metadata fields the proactive proxy uses for routing: group
	// vs 1:1, chat display name, and whether the bot is being directly
	// addressed (@-mentioned or replied-to) — the latter computed
	// generically by wacli from its own identity.
	isGroup, _ := msg.Metadata["is_group"].(bool)
	chatName, _ := msg.Metadata["chat_name"].(string)
	mentionsMe, _ := msg.Metadata["mentions_me"].(bool)
	quotedIsFromMe, _ := msg.Metadata["quoted_is_from_me"].(bool)
	mentionCount, _ := msg.Metadata["mention_count"].(int)
	wacliMessageID, _ := msg.Metadata["wacli_message_id"].(string)

	// Who sent it, as the channel established it from the sender's
	// account. Absent from a channel that does not know; a reader then
	// has nothing to go on but the name, and must not treat it as more.
	senderJID, _ := msg.Metadata["sender_jid"].(string)
	senderRole, _ := msg.Metadata["sender_role"].(string)
	senderIsOperator, _ := msg.Metadata["sender_is_operator"].(bool)
	senderLabel, _ := msg.Metadata["sender_label"].(string)

	// Publish to event bus.
	evt := envelopePayload(bus.NewEvent(EventCommsMessage, agentID, map[string]any{
		"sender_jid":         senderJID,
		"sender_role":        senderRole,
		"sender_is_operator": senderIsOperator,
		"sender_label":       senderLabel,
		"message_id":         msg.ID,
		"channel_id":         msg.ChannelID,
		"karmax_channel_id":  ch.ID(),
		"channel_type":       msg.ChannelType,
		"sender_id":          msg.SenderID,
		"sender_name":        msg.SenderName,
		"content":            msg.Content,
		"direction":          string(msg.Direction),
		"reply_to_id":        msg.ReplyToID,
		"timestamp":          msg.Timestamp,
		"is_group":           isGroup,
		"chat_name":          chatName,
		"mentions_me":        mentionsMe,
		"quoted_is_from_me":  quotedIsFromMe,
		"mention_count":      mentionCount,
		// The originating WhatsApp message id, so a loop can reply
		// quoting the exact message that triggered it.
		"wacli_message_id": wacliMessageID,
	}).By(bus.CauseMessage), Envelope(ch, msg))
	evt.ID = InboundEventID(ch.ID(), ownID(ch, msg.ChannelID, msg.ID))
	if msg.Forwarded != nil {
		evt.Payload[PayloadForwarded] = *msg.Forwarded
	}
	if err := m.bus.Publish(evt); err != nil {
		m.log.Error("an inbound message was stored but not published",
			zap.String("channel_id", ch.ID()), zap.String("message_id", msg.ID), zap.Error(err))
		return err
	}
	return nil
}

// producerOf is who in KARMAX a thread post is from: a loop unless ctx says.
func producerOf(ctx context.Context) string {
	if p, _ := ctx.Value(producerKey{}).(string); p != "" {
		return p
	}
	return ProducerLoop
}

// recordThreadPost records a post a threaded channel took, as every other
// send is recorded.
func (m *Manager) recordThreadPost(entry *channelEntry, producer, channelID, target, threadID, content string) {
	if m.store == nil {
		return
	}
	meta, _ := json.Marshal(map[string]any{"karmax_channel_id": channelID, "thread": threadID})
	if err := m.store.SaveChannelMessage(store.StoredChannelMessage{
		ID: uuid.New().String(), ChannelID: target, ChannelType: entry.channel.Type(),
		SenderID: producer, Direction: string(Outbound), Content: content, Metadata: string(meta),
	}); err != nil {
		m.log.Error("failed to persist a thread post", zap.String("channel_id", channelID), zap.Error(err))
	}
}

// decisionLoop drains interactive decisions from a channel (Slack's Approve/
// Reject buttons and anything reporting the same way) and publishes each one
// to the bus — the rest of KARMAX learns about a decision the same way it
// learns about anything else that happened on a channel.
func (m *Manager) decisionLoop(ctx context.Context, ds DecisionSource) {
	for {
		select {
		case <-ctx.Done():
			return
		case d, ok := <-ds.Decisions():
			if !ok {
				return
			}
			m.bus.Publish(bus.NewEvent(EventApprovalDecision, "", map[string]any{
				"proposal_id":  d.ProposalID,
				"approved":     d.Approved,
				"decider_id":   d.DeciderID,
				"decider_name": d.DeciderName,
				"channel_id":   d.ChannelID,
				"at":           d.At,
			}).By(bus.CauseRecord))
		}
	}
}

// StopAll stops every registered channel.
func (m *Manager) StopAll() {
	m.mu.RLock()
	defer m.mu.RUnlock()

	for id, entry := range m.channels {
		if err := entry.channel.Stop(); err != nil {
			m.log.Error("failed to stop channel",
				zap.String("channel_id", id),
				zap.Error(err),
			)
		}
	}
}

// Send dispatches a text message through the specified channel. When the target
// is someone OTHER than the operator, it fires the proactive notifier so the
// operator sees every outbound message KARMAX sends on their behalf.
func (m *Manager) Send(channelID, target, content string) error {
	return m.SendFrom("", channelID, target, content)
}

// Producers an outbound can be tagged with. An untagged send (the agent's own
// comms.send tool, a harness shell call, a delegated session) is the only kind
// that can be a turn's answer; these two never are.
const (
	// ProducerLoop marks a post made by a loop (the org office, a recipe).
	ProducerLoop = "loop"
	// ProducerSystem marks an alert, escalation or notice from the daemon.
	ProducerSystem = "system"
	// ProducerStatus marks a fixed notice about one turn — the slow-turn ack,
	// the failed-turn notice. Its words are the same every time by design and
	// each is about a different message, so it is never a repeat of the last.
	ProducerStatus = "status"
	// ProducerNotice marks a fixed-frame report about one event; only the same text repeats it.
	ProducerNotice = "notice"
)

// IsAnswerProducer reports whether an outbound recorded with this producer
// could be an agent's reply to the operator, as opposed to a loop or system post.
func IsAnswerProducer(producer string) bool {
	return producer != ProducerLoop && producer != ProducerSystem && producer != ProducerStatus && producer != ProducerNotice
}

// SendFrom is Send with the producer recorded on the stored outbound, so the
// agent can tell its own answer from a loop post landing in the same chat.
func (m *Manager) SendFrom(producer, channelID, target, content string) error {
	return m.sendFrom(context.Background(), producer, channelID, target, content)
}

// SendAgain is Send under ctx, which carries a repeat asked for (WithRepeat)
// and the turn that asks.
func (m *Manager) SendAgain(ctx context.Context, channelID, target, content string) error {
	return m.sendFrom(context.WithoutCancel(ctx), "", channelID, target, content)
}

type conversationalKey struct{}

// SendConversation is SendFrom for text that is a conversation with a person —
// a result or a message written to them — whoever produced it. A loop's post is
// not paced as a producer, but a loop's message to a person is paced as a
// message: producers say who sent it, this says what kind of message it is.
func (m *Manager) SendConversation(producer, channelID, target, content string) error {
	return m.sendFrom(context.WithValue(context.Background(), conversationalKey{}, true), producer, channelID, target, content)
}

func (m *Manager) sendFrom(ctx context.Context, producer, channelID, target, content string) error {
	err := m.send(ctx, producer, channelID, target, content, true)
	if err != nil {
		return err
	}
	m.mu.RLock()
	notify := m.proactiveNotify
	m.mu.RUnlock()
	if notify != nil && !m.isOperatorTarget(channelID, target) {
		notify(target, content)
	}
	return nil
}

// SendFile sends a file through a channel and records it as an outbound
// message ("[file] name"), so a delivery that was cut off can tell whether it
// went out.
func (m *Manager) SendFile(producer, channelID, target, path string) error {
	return m.SendFileContext(context.Background(), producer, channelID, target, path)
}

// SendFileContext is SendFile with the turn's context, which says what the
// file answers.
func (m *Manager) SendFileContext(ctx context.Context, producer, channelID, target, path string) error {
	entry, ok := m.getEntry(channelID)
	if !ok {
		return fmt.Errorf("channel %s not found", channelID)
	}
	f, err := fsscope.OpenToSend(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	name := filepath.Base(path)
	sum := sha256.Sum256(data)
	o := Outgoing{Service: entry.channel.Type(), Account: channelID, Target: target, Producer: producer,
		// The file's own bytes decide whether it is the same file.
		Text: FileMessage(path), Key: "sha256:" + hex.EncodeToString(sum[:])}
	if c, ok := entry.channel.(SentChecker); ok {
		o.Check = func(ctx context.Context, since time.Time) (bool, error) {
			return c.SentSince(ctx, target, FileMessage(path), since)
		}
	}
	p, err := m.Begin(ctx, o)
	if err != nil {
		return err
	}
	err = Door(p.Wire(ctx), Exit{Way: WayFile, Service: o.Service, Account: channelID, Target: target, Text: o.Text, Producer: producer}, func(ctx context.Context) error { // door.go
		return entry.channel.SendFile(context.WithoutCancel(ctx), target, name, data)
	})
	p.Done(err)
	if err != nil {
		return err
	}
	metaJSON, _ := json.Marshal(map[string]any{"karmax_channel_id": channelID, "file": path})
	if err := m.store.SaveChannelMessage(store.StoredChannelMessage{
		ID: uuid.New().String(), ChannelID: target, ChannelType: entry.channel.Type(),
		SenderID: producer, Direction: string(Outbound), Content: FileMessage(path),
		Metadata: string(metaJSON),
	}); err != nil {
		m.log.Error("failed to persist an outbound file", zap.String("channel_id", channelID), zap.Error(err))
	}
	return nil
}

// FileMessage is how a sent file is recorded among a chat's messages.
func FileMessage(path string) string { return FileMessagePrefix + filepath.Base(path) }

// FileMessagePrefix starts every FileMessage.
const FileMessagePrefix = "[file] "

// Threader is a channel that understands threads. Slack does; WhatsApp does
// not, and a channel that cannot thread simply posts.
type Threader interface {
	PostThread(ctx context.Context, channel, threadTS, text string) (string, error)
}

// PostThread posts into a thread and returns the message's own id, which is
// what lets the FIRST message on a case become the thread every later one joins.
//
// A channel that does not thread falls back to an ordinary send and returns an
// empty id — the caller then simply has no thread to bind, rather than failing.
func (m *Manager) PostThread(ctx context.Context, channelID, target, thread, content string) (string, error) {
	threadID, _, err := m.PostThreadID(ctx, channelID, target, thread, content)
	return threadID, err
}

// PostThreadID is PostThread that also returns the platform's id for the sent
// message where a channel that does not thread reports one (WhatsApp), so a
// later quoted reply can be matched to exactly this message.
func (m *Manager) PostThreadID(ctx context.Context, channelID, target, thread, content string) (threadID, messageID string, err error) {
	m.mu.RLock()
	entry, ok := m.channels[channelID]
	m.mu.RUnlock()
	if !ok {
		return "", "", fmt.Errorf("no channel %q", channelID)
	}
	if t, canThread := entry.channel.(Threader); canThread {
		if out, named := withheld.Out(content); named {
			m.log.Warn("a thread post named the code of an approval; it goes with the code masked, and the code is void", zap.String("channel_id", channelID))
			content = out
		}
		p, gerr := m.Begin(ctx, Outgoing{Service: entry.channel.Type(), Account: channelID, Target: target,
			Thread: thread, Text: content, Producer: producerOf(ctx)})
		if gerr != nil {
			return "", "", gerr
		}
		err = Door(p.Wire(ctx), Exit{Way: WayThread, Service: entry.channel.Type(), Account: channelID, Target: target, Thread: thread, Text: content, Producer: producerOf(ctx)}, func(ctx context.Context) (err error) { // door.go
			threadID, err = t.PostThread(ctx, target, thread, content)
			return err
		})
		p.Done(err)
		if err == nil && SendOnce() {
			m.recordThreadPost(entry, producerOf(ctx), channelID, target, threadID, content)
		}
		return threadID, "", err
	}
	producer := producerOf(ctx)
	sent := new(string)
	err = m.sendFrom(context.WithValue(context.WithoutCancel(ctx), sentIDKey{}, sent), producer, channelID, target, content)
	return "", *sent, err
}

type producerKey struct{}

// sentIDKey carries a *string that send fills with the sent message's id.
type sentIDKey struct{}

// idSender is a channel whose send reports what it sent; WhatsApp's answer is
// wacli's JSON record of the message.
type idSender interface {
	SendReplying(ctx context.Context, target, content, replyTo string) ([]byte, error)
}

// sentMessageID reads the message id from a send's JSON answer; "" when it
// names none.
func sentMessageID(answer []byte) string {
	var a struct {
		ID      string `json:"id"`
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if json.Unmarshal(answer, &a) != nil {
		return ""
	}
	if id := strings.TrimSpace(a.Message.ID); id != "" {
		return id
	}
	return strings.TrimSpace(a.ID)
}

// WithProducer names the producer a PostThread records when the channel does
// not thread and the post falls back to a plain send (ProducerLoop otherwise).
func WithProducer(ctx context.Context, producer string) context.Context {
	return context.WithValue(ctx, producerKey{}, producer)
}

// ChannelWarnings is every registered channel's standing set-up problem,
// each naming its channel, sorted.
func (m *Manager) ChannelWarnings() []string {
	var out []string
	for id, e := range m.snapshotEntries() {
		if w, ok := e.channel.(Warner); ok {
			for _, s := range w.Warnings() {
				out = append(out, id+": "+s)
			}
		}
	}
	sort.Strings(out)
	return out
}

// HasChannel reports whether id names a registered channel, so callers can
// tell a transport name from a recipient.
func (m *Manager) HasChannel(id string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.channels[id]
	return ok
}

// DefaultChannelID picks the channel to use when a caller doesn't specify one:
// the sole channel if only one is registered, otherwise the first WhatsApp
// channel, otherwise any.
func (m *Manager) DefaultChannelID() (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.channels) == 0 {
		return "", false
	}
	var any string
	for id, entry := range m.channels {
		if entry.channel.Type() == "whatsapp" {
			return id, true
		}
		any = id
	}
	return any, true
}

// RosterOf is who is in a chat, from the first registered channel of this
// type that can say; nil when none can.
func (m *Manager) RosterOf(channelType string) Roster {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, entry := range m.channels {
		if r, ok := entry.channel.(Roster); ok && entry.channel.Type() == channelType {
			return r
		}
	}
	return nil
}

// FindChannelIDByType returns the ID of the first registered channel of the
// given type (e.g. "whatsapp"), so callers never hardcode channel IDs.
func (m *Manager) FindChannelIDByType(channelType string) (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for id, entry := range m.channels {
		if entry.channel.Type() == channelType {
			return id, true
		}
	}
	return "", false
}

// List returns all registered channels.
func (m *Manager) List() []Channel {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]Channel, 0, len(m.channels))
	for _, entry := range m.channels {
		out = append(out, entry.channel)
	}
	return out
}

// GetChannelsForAgent returns all channels registered to the given agent ID.
func (m *Manager) GetChannelsForAgent(agentID string) []Channel {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var out []Channel
	for _, entry := range m.channels {
		if entry.agentID == agentID {
			out = append(out, entry.channel)
		}
	}
	return out
}

func (m *Manager) ChannelDND(channelID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	entry, ok := m.channels[channelID]
	return ok && entry.dnd
}

func (m *Manager) RequestEscalation(agentID, primaryChannelID, content string) error {
	content = karmahelper.CleanContent(content)
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("refusing to send empty escalation request")
	}

	if target := m.alertTargetFor(primaryChannelID); target != "" {
		if err := m.sendAlert(primaryChannelID, target, content); err == nil {
			return nil
		}
	}

	return m.AlertAlternative(agentID, primaryChannelID, content)
}

func (m *Manager) AlertAlternative(agentID, primaryChannelID, content string) error {
	content = karmahelper.CleanContent(content)
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("refusing to send empty alternative alert")
	}

	entries := m.snapshotEntries()
	var lastErr error
	for id, entry := range entries {
		if agentID != "" && entry.agentID != agentID {
			continue
		}
		if id == primaryChannelID || entry.dnd {
			continue
		}
		target := m.alertTargetFor(id)
		if target == "" {
			continue
		}
		if err := m.sendAlert(id, target, content); err != nil {
			lastErr = err
			continue
		}
		return nil
	}

	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("no alternative channel available for agent %s", agentID)
}

func (m *Manager) send(ctx context.Context, producer, channelID, target, content string, alertOnFailure bool) error {
	content = karmahelper.CleanContent(content)
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("refusing to send empty message")
	}
	// Only the message that asks for an approval may carry its code.
	if out, named := withheld.Out(content); named {
		m.log.Warn("a message named the code of an approval; it goes with the code masked, and the code is void",
			zap.String("channel_id", channelID), zap.String("producer", producer))
		content = out
	}

	entry, ok := m.getEntry(channelID)
	if !ok {
		return fmt.Errorf("channel %s not found", channelID)
	}
	if entry.dnd {
		err := fmt.Errorf("channel %s is in DND mode", channelID)
		if alertOnFailure {
			m.publishCritical(entry.agentID, channelID, "communication channel is in DND mode", map[string]any{
				"target": target,
			})
			_ = m.AlertAlternative(entry.agentID, channelID, "KARMAX needs attention, but the primary channel is in DND mode.")
		}
		return err
	}

	// Say a thing once. This is the only place every outbound message passes
	// through, so it is the only place that can see a repeat regardless of
	// which loop, tool or recipe produced it. A turn-status notice is the
	// exception: the same words about a different message each time.
	if SendOnce() {
		return m.sendOnce(ctx, entry, producer, channelID, target, content, alertOnFailure)
	}
	if why, dup := m.recentlySaid(target, content, producer == ProducerNotice); dup && producer != ProducerStatus && !RepeatOf(ctx) {
		m.log.Info("refusing a duplicate message",
			zap.String("target", target),
			zap.String("reason", why),
			zap.Int("content_length", len(content)),
		)
		return fmt.Errorf("%w: %s", ErrDuplicateSend, why)
	}
	guardKey := target + "\x00" + normalizeMessage(content)
	if !m.guard.reserve(guardKey, time.Now()) {
		m.log.Info("refusing a duplicate message already in flight",
			zap.String("target", target),
			zap.Int("content_length", len(content)),
		)
		return fmt.Errorf("%w: an identical message is being sent right now", ErrDuplicateSend)
	}
	defer m.guard.release(guardKey)
	return m.deliver(ctx, entry, producer, channelID, target, content, alertOnFailure)
}

// sendOnce is send through the one guard: written down before the channel is
// called, and settled by what the channel answered.
func (m *Manager) sendOnce(ctx context.Context, entry *channelEntry, producer, channelID, target, content string, alertOnFailure bool) error {
	p, err := m.Begin(ctx, Outgoing{Service: entry.channel.Type(), Account: channelID, Target: target,
		Text: content, Producer: producer})
	if err != nil {
		m.log.Info("refusing a message the guard holds", zap.String("target", target), zap.Error(err))
		return err
	}
	err = m.deliver(p.Wire(ctx), entry, producer, channelID, target, content, alertOnFailure)
	p.Done(err)
	return err
}

// deliver hands a message to its channel, and records and announces it once
// the channel took it.
func (m *Manager) deliver(ctx context.Context, entry *channelEntry, producer, channelID, target, content string, alertOnFailure bool) error {
	// Only a conversational reply is paced. A notice, an alert, a status or a
	// loop's post is not a person typing, and is delivered at once.
	if !IsAnswerProducer(producer) && ctx.Value(conversationalKey{}) == nil {
		ctx = WithoutPacing(ctx)
	}
	// A channel that paces checks again after its pause (Pacer.Deliver);
	// this is the check for one that does not.
	if err := AtWire(ctx); err != nil {
		return err
	}
	err := Door(ctx, Exit{Way: WayMessage, Service: entry.channel.Type(), Account: channelID, Target: target, Text: content, Producer: producer}, func(ctx context.Context) (err error) { // door.go
		if sent, _ := ctx.Value(sentIDKey{}).(*string); sent != nil {
			if ids, ok := entry.channel.(idSender); ok {
				var answer []byte
				answer, err = ids.SendReplying(ctx, target, content, "")
				*sent = sentMessageID(answer)
				return err
			}
		}
		return entry.channel.Send(ctx, target, content)
	})
	if err != nil {
		// A bad address is the caller's mistake and is returned to them to fix.
		// Alerting on it woke the operator over a tool argument, and — because
		// the alert is itself a message — invited the same failure on the way
		// out. Both shapes count: a name that matched nothing and a name that
		// matched several are equally answerable by whoever wrote it.
		if alertOnFailure && !isAddressingMistake(err) {
			m.publishCritical(entry.agentID, channelID, "communication channel send failed", map[string]any{
				"target": target,
				"error":  err.Error(),
			})
			_ = m.AlertAlternative(entry.agentID, channelID, "Critical KARMAX send failure on "+channelID+": "+err.Error())
		}
		return err
	}

	msgID := uuid.New().String()
	metaJSON, _ := json.Marshal(map[string]any{
		"karmax_channel_id": channelID,
	})
	if err := m.store.SaveChannelMessage(store.StoredChannelMessage{
		ID:          msgID,
		ChannelID:   target,
		ChannelType: entry.channel.Type(),
		SenderID:    producer,
		Direction:   string(Outbound),
		Content:     content,
		Metadata:    string(metaJSON),
	}); err != nil {
		m.log.Error("failed to persist outbound channel message",
			zap.String("channel_id", channelID),
			zap.String("message_id", msgID),
			zap.Error(err),
		)
	}

	m.bus.Publish(bus.NewEvent(bus.EventCommsSent, entry.agentID, map[string]any{
		"message_id":        msgID,
		"channel_id":        target,
		"karmax_channel_id": channelID,
		"channel_type":      entry.channel.Type(),
		"direction":         string(Outbound),
		"content":           withheld.Mask(content),
	}).By(bus.CauseRecord))

	return nil
}

func (m *Manager) getEntry(channelID string) (*channelEntry, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	entry, ok := m.channels[channelID]
	return entry, ok
}

func (m *Manager) snapshotEntries() map[string]*channelEntry {
	m.mu.RLock()
	defer m.mu.RUnlock()

	entries := make(map[string]*channelEntry, len(m.channels))
	for id, entry := range m.channels {
		entries[id] = entry
	}
	return entries
}

func (m *Manager) publishCritical(agentID, channelID, message string, fields map[string]any) {
	payload := map[string]any{
		"severity":                    "critical",
		"message":                     message,
		"agent_id":                    agentID,
		"karmax_channel_id":           channelID,
		"alternative_alert_attempted": true,
	}
	for k, v := range fields {
		payload[k] = v
	}
	m.bus.Publish(bus.NewEvent(bus.EventSystemCritical, agentID, payload).By(bus.CauseRecord))
}

// recentlySaid reports whether this message has just gone to this target.
//
// The store is the source of truth rather than an in-process cache, so a
// restart does not wipe the memory of what was said — the daemon restarting
// between two halves of a duplicate pair is exactly when it is least able to
// notice.
func (m *Manager) recentlySaid(target, content string, notice bool) (string, bool) {
	if m.store == nil {
		return "", false
	}
	rows, err := m.store.ListChannelMessages(target, 15)
	if err != nil {
		// Never block a send because the history could not be read: silence is
		// worse than a repeat.
		m.log.Warn("could not check for a duplicate send", zap.Error(err))
		return "", false
	}
	recent := make([]pastMessage, 0, len(rows))
	for _, r := range rows {
		if r.Direction != string(Outbound) {
			continue
		}
		recent = append(recent, pastMessage{Content: r.Content, At: r.CreatedAt})
	}
	return isRepeat(content, recent, time.Now(), notice)
}

// isDuplicateMessage reports whether err is the store refusing a message id it
// already holds.
//
// Matched on the message rather than a driver error type because the store
// speaks SQLite, Postgres and MySQL, and each words this differently — and
// importing three driver packages to name one condition is a worse trade than
// matching the two words they all use.
func isDuplicateMessage(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") || strings.Contains(msg, "duplicate")
}
