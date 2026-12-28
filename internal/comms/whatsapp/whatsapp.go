package whatsapp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

const (
	sendTimeout     = 30 * time.Second
	statusTimeout   = 10 * time.Second
	wacliCmdTimeout = 15 * time.Second
)

// bridgeRetryDelays are the waits between tries of a send the bridge refused
// before anything reached WhatsApp. wacli drops its connection several times
// a day and is back within seconds; this rides that out inside sendTimeout.
var bridgeRetryDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}

// bridgeNotReady reports whether wacli refused a send without handing it to
// WhatsApp, so trying again cannot deliver it twice: its WhatsApp client is
// between connections (wacli checks this before building the message), or the
// daemon is not listening at all. A timeout is deliberately not here — the
// message may have gone, and a person cannot un-receive a duplicate.
func bridgeNotReady(output string) bool {
	return strings.Contains(output, "client is not connected") ||
		strings.Contains(output, "connection refused")
}

// wacliWebhookEnvelope is the JSON body wacli POSTs to our webhook endpoint.
// See wacli service.go buildMessageWebhookPayload / dispatchWebhook.
//
// Raw keeps the payload exactly as it arrived. The typed Payload only knows the
// message shape, and a call event's fields — call_id, peer_jid — are not in it:
// decoding through the struct silently discarded them, so an incoming call
// parsed to an empty peer and was dropped without a trace while the phone rang
// out. Anything that is not message-shaped decodes from Raw instead.
type wacliWebhookEnvelope struct {
	Event   string              `json:"event"`
	Payload wacliWebhookPayload `json:"payload"`
	Raw     json.RawMessage     `json:"-"`
}

// UnmarshalJSON keeps both views of the payload.
func (e *wacliWebhookEnvelope) UnmarshalJSON(data []byte) error {
	var shadow struct {
		Event   string          `json:"event"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(data, &shadow); err != nil {
		return err
	}
	e.Event = shadow.Event
	e.Raw = shadow.Payload
	if len(shadow.Payload) > 0 {
		// Message-shaped fields, where present; a call payload simply leaves
		// them zero.
		_ = json.Unmarshal(shadow.Payload, &e.Payload)
	}
	return nil
}

type wacliWebhookPayload struct {
	Chat    wacliChat    `json:"chat"`
	Message wacliMessage `json:"message"`
	// Source distinguishes the operator's real WhatsApp activity
	// ("whatsapp_event") from messages KARMAX itself sent through the wacli API
	// ("wacli_api"). This is how we avoid answering our own replies.
	Source string `json:"source"`
	// SenderContact is wacli's contact record for the message's sender. It
	// names the person; Chat.Name names the chat, and in a group that is the
	// group, not anybody in it.
	SenderContact *wacliContact `json:"sender_contact"`
}

// wacliContact mirrors the parts of wacli's ContactRecord that name someone.
type wacliContact struct {
	FullName     string `json:"full_name"`
	PushName     string `json:"push_name"`
	BusinessName string `json:"business_name"`
	FirstName    string `json:"first_name"`
}

// label is the name a contact goes by: the one saved for them first, then the
// one they gave themselves. Only a label — it never decides who they are.
func (c *wacliContact) label() string {
	if c == nil {
		return ""
	}
	for _, n := range []string{c.FullName, c.PushName, c.BusinessName, c.FirstName} {
		if n = strings.TrimSpace(n); n != "" {
			return n
		}
	}
	return ""
}

type wacliChat struct {
	JID     string `json:"jid"`
	Name    string `json:"name"`
	Locked  bool   `json:"locked"`
	IsGroup bool   `json:"is_group"`
}

// wacliMessage mirrors wacli's MessageRecord JSON tags.
type wacliMessage struct {
	ID          string    `json:"id"`
	ChatJID     string    `json:"chat_jid"`
	SenderJID   string    `json:"sender_jid"`
	Content     string    `json:"content"`
	Timestamp   time.Time `json:"timestamp"`
	IsFromMe    bool      `json:"is_from_me"`
	MessageType string    `json:"message_type"`
	// MentionsMe: this message @-mentions the KARMAX/bot account. QuotedIsFromMe:
	// it's a reply to a message KARMAX sent. wacli computes both from its own
	// identity (generic — no configured numbers), letting the proxy know KARMAX
	// is being directly addressed even without an explicit @-mention.
	MentionsMe     bool `json:"mentions_me"`
	QuotedIsFromMe bool `json:"quoted_is_from_me"`
	// QuotedID is the WhatsApp id of the message this one replies to, when
	// wacli sends it.
	QuotedID string `json:"quoted_id"`
	// IsForwarded is nil from a wacli that does not send it.
	IsForwarded *bool `json:"is_forwarded"`
	// MentionCount = how many JIDs the message @-mentioned, so the proxy loop
	// can tell a direct mention from an "@all"-style blast.
	MentionCount int `json:"mention_count"`
	// FileName names a media message's file.
	FileName string `json:"file_name"`
	// EditOf and RevokeOf name the message an edit replaces or a "delete for
	// everyone" takes back, when wacli says (message_type edit or revoke).
	EditOf   string `json:"edit_of"`
	RevokeOf string `json:"revoke_of"`
}

// WhatsAppChannel implements comms.Channel for WhatsApp via the local wacli
// binary. It is EVENT-BASED and a pure CONSUMER: it exposes an HTTP endpoint
// (HandleWebhook) that the wacli webhook posts message events to, and it replies
// to whichever chat the event came from. It does NOT register or scope the wacli
// webhook itself — that lives in wacli (managed via the `wacli` agent tool or
// `wacli webhooks` CLI), so no chat JIDs are hardcoded here.
type WhatsAppChannel struct {
	id            string
	wacliPath     string
	targetChat    string // default send target (e.g. for briefings); not a filter
	webhookSecret string // optional HMAC secret; must match the wacli webhook's --secret
	inbox         chan comms.Message
	// answerStream, when set, picks up a ringing incoming call and bridges it
	// to a live conversation. Nil means calls ring through to the agent as a
	// message instead. Guarded by mu.
	answerStream func(callID string) error
	log          *zap.Logger
	// who decides whose account a message came from; names looks up a
	// sender's label when the event carries none. Both guarded by mu.
	who   *identity.Directory
	names func(jid string) string
	// echo hears the account's sends made through wacli directly. Guarded
	// by mu.
	echo func(comms.Echo)
	// pacer, when set, paces text to people other than the operator and keeps
	// each chat's messages in order; apiURL is wacli's HTTP API, for the typing
	// indicator. Both guarded by mu.
	pacer  *comms.Pacer
	apiURL string
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.RWMutex
}

// New creates a WhatsAppChannel. targetChat is only the default send target.
// webhookSecret (optional) is verified against the wacli webhook's HMAC; leave
// empty to skip verification (fine for a localhost-only endpoint).
func New(id, wacliPath, targetChat, webhookSecret string, log *zap.Logger) *WhatsAppChannel {
	if wacliPath == "" {
		wacliPath = hostpaths.Wacli()
	}
	return &WhatsAppChannel{
		id:            id,
		wacliPath:     wacliPath,
		targetChat:    targetChat,
		webhookSecret: webhookSecret,
		inbox:         make(chan comms.Message, 256),
		log:           log,
		pacer:         comms.NewPacer(comms.Pacing{}),
	}
}

// SetAnswerStream installs the hook that picks up incoming calls. The runtime
// sets it once the voice relay is listening; without it a ringing call is
// described to the agent rather than answered.
func (w *WhatsAppChannel) SetAnswerStream(fn func(callID string) error) {
	w.mu.Lock()
	w.answerStream = fn
	w.mu.Unlock()
}

// SetIdentity installs the directory that decides who a sender is. Without it
// senders are named by their labels and nobody is marked as the operator.
func (w *WhatsAppChannel) SetIdentity(d *identity.Directory) {
	w.mu.Lock()
	w.who = d
	w.mu.Unlock()
}

// SetNames installs the lookup that names a sender the event does not name —
// a replayed message carries no contact record.
func (w *WhatsAppChannel) SetNames(fn func(jid string) string) {
	w.mu.Lock()
	w.names = fn
	w.mu.Unlock()
}

// SetPacing sets the human pacing of conversational text sent to one person who
// is not the operator (see comms.Pacing). The channel starts with it off: every
// send goes out at once, though still in order per chat.
func (w *WhatsAppChannel) SetPacing(cfg comms.Pacing) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pacer = comms.NewPacer(cfg)
}

func (w *WhatsAppChannel) noteInbound(chatJID string) {
	w.mu.RLock()
	pacer := w.pacer
	w.mu.RUnlock()
	if !IsGroupJID(chatJID) {
		pacer.NoteInbound(chatKey(chatJID))
	}
}

// shouldPace says whether a send to target is a person-to-person conversation:
// one other person, known by their phone number. When in doubt it is not, so
// the operator's own messages are never slowed down by a guess:
//   - a group is not one person;
//   - a target that did not resolve to an address is not known to be anyone;
//   - a LID is how WhatsApp may address the operator's own account before it has
//     been learned, so it is not paced either;
//   - the operator's chat and the default target chat are the operator's.
func (w *WhatsAppChannel) shouldPace(target string) bool {
	target = strings.TrimSpace(target)
	if target == "" || !isAddress(target) || IsGroupJID(target) {
		return false
	}
	if i := strings.Index(target, "@"); i >= 0 && !strings.HasPrefix(target[i:], "@s.whatsapp.net") {
		return false
	}
	return !w.isOperatorChat(target)
}

// isOperatorChat reports whether target is the operator's own chat: one of
// their accounts, or the default target chat (which is the operator's).
func (w *WhatsAppChannel) isOperatorChat(target string) bool {
	w.mu.RLock()
	who, def := w.who, w.targetChat
	w.mu.RUnlock()
	if who.IsOperator(target) {
		return true
	}
	return def != "" && identity.Bare(def) == identity.Bare(target)
}

// speaker is who sent a message, decided from their account.
type speaker struct {
	jid   string
	role  identity.Role
	name  string // what to call them: the operator's configured name, or a label
	label string // the label their account carries, whatever it says
}

// speakerOf works out who sent a message in chatJID from senderJID.
//
// The sender used to be named after the CHAT. In a direct chat that is the
// other person, and nothing was noticed; in a group it is the group, so every
// member — the operator included — reached the monitor as "<group name>", and
// the model guessed who that was from the thread and from memory. It guessed a
// co-founder, twice, for messages the operator wrote.
func (w *WhatsAppChannel) speakerOf(chatJID string, isGroup bool, senderJID string, contact *wacliContact, chatName string) speaker {
	senderJID = strings.TrimSpace(senderJID)
	if senderJID == "" && !isGroup {
		senderJID = chatJID // a direct chat's only other party
	}
	w.mu.RLock()
	dir, names := w.who, w.names
	w.mu.RUnlock()
	if !isGroup && w.webhookSecret != "" {
		// Learns only when chatJID is one of the operator's own accounts, and
		// only from a signed post: anybody could write an unsigned one.
		dir.LearnAlias(chatJID, senderJID)
	}
	role := dir.RoleOf(senderJID)
	label := contact.label()
	if label == "" && names != nil && senderJID != "" && role != identity.RoleOperator {
		label = strings.TrimSpace(names(senderJID))
	}
	if label == "" && !isGroup {
		label = strings.TrimSpace(chatName) // a direct chat is named after the person in it
	}
	return speaker{jid: senderJID, role: role, name: dir.NameOf(senderJID, label), label: label}
}

// metadata is how a speaker travels with a message.
func (s speaker) metadata(m map[string]any) {
	m["sender_jid"] = s.jid
	m["sender_role"] = string(s.role)
	m["sender_is_operator"] = s.role == identity.RoleOperator
	m["sender_label"] = s.label
}

func (w *WhatsAppChannel) ID() string   { return w.id }
func (w *WhatsAppChannel) Type() string { return "whatsapp" }

// Start verifies the wacli binary and daemon, then registers the wacli webhook
// so message events are pushed to KARMAX (event-based; no polling).
func (w *WhatsAppChannel) Start(ctx context.Context) error {
	if _, err := os.Stat(w.wacliPath); os.IsNotExist(err) {
		return fmt.Errorf("wacli binary not found at %s", w.wacliPath)
	}

	statusCtx, statusCancel := context.WithTimeout(ctx, statusTimeout)
	defer statusCancel()
	if out, err := exec.CommandContext(statusCtx, w.wacliPath, "status").CombinedOutput(); err != nil {
		w.log.Warn("wacli status check failed, proceeding anyway",
			zap.String("channel_id", w.id),
			zap.String("output", string(out)),
			zap.Error(err),
		)
	} else {
		w.log.Info("wacli daemon status",
			zap.String("channel_id", w.id),
			zap.String("status", strings.TrimSpace(string(out))),
		)
	}

	w.mu.Lock()
	w.ctx, w.cancel = context.WithCancel(ctx)
	w.mu.Unlock()

	w.log.Info("whatsapp channel started (webhook consumer)",
		zap.String("channel_id", w.id),
		zap.String("target_chat", w.targetChat),
		zap.Bool("hmac", w.webhookSecret != ""),
		zap.String("wacli_path", w.wacliPath),
	)

	// In the background: catching up must not delay the channel coming up, and
	// what is redelivered arrives through the webhook like anything else.
	go w.redeliverMissed(w.ctx)
	return nil
}

// HandleWebhook is the HTTP entry point wacli POSTs message events to. It
// verifies the HMAC signature and routes qualifying events to the agent.
func (w *WhatsAppChannel) HandleWebhook(rw http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(rw, "read body", http.StatusBadRequest)
		return
	}
	if w.webhookSecret == "" && comms.RequireToken() {
		http.Error(rw, "no webhook secret is configured for this channel", http.StatusUnauthorized)
		return
	}
	if w.webhookSecret != "" && !verifyWacliSignature(body, w.webhookSecret, r.Header.Get("X-WACLI-Signature")) {
		w.log.Warn("wacli webhook signature mismatch", zap.String("channel_id", w.id))
		http.Error(rw, "invalid signature", http.StatusUnauthorized)
		return
	}

	var env wacliWebhookEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		http.Error(rw, "bad json", http.StatusBadRequest)
		return
	}

	// Log real activity (skip our own sends, which are noise).
	if env.Payload.Source != "wacli_api" {
		w.log.Info("wacli webhook received",
			zap.String("channel_id", w.id),
			zap.String("event", env.Event),
			zap.String("chat", normalizeJID(env.Payload.Chat.JID)),
		)
	}

	if comms.DurableAck() {
		w.handleDurably(rw, r, env)
		return
	}

	// Ack immediately; routing is cheap and non-blocking.
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(http.StatusOK)
	_, _ = rw.Write([]byte(`{"ok":true}`))

	w.routeEvent(env)
}

// durableAckWait is how long the webhook waits for a message to be stored and
// published before asking wacli to deliver it again. It stays under wacli's
// own 10 s request timeout, so wacli hears the answer instead of timing out.
var durableAckWait = 8 * time.Second

// handleDurably answers 200 only once the message is stored and published,
// and 503 (try again) when the inbox is full or handling failed, so a message
// is never acknowledged and then lost.
func (w *WhatsAppChannel) handleDurably(rw http.ResponseWriter, r *http.Request, env wacliWebhookEnvelope) {
	handled := make(chan error, 1)
	switch w.routeEventDone(env, func(err error) { handled <- err }) {
	case routeFull:
		http.Error(rw, "inbox full, try again", http.StatusServiceUnavailable)
		return
	case routeQueued:
		select {
		case err := <-handled:
			if err != nil {
				http.Error(rw, "not stored, try again", http.StatusServiceUnavailable)
				return
			}
		case <-time.After(durableAckWait):
			http.Error(rw, "not stored yet, try again", http.StatusServiceUnavailable)
			return
		case <-r.Context().Done():
			return
		}
	}
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(http.StatusOK)
	_, _ = rw.Write([]byte(`{"ok":true}`))
}

// routeEvent decides whether a wacli event should reach the agent and, if so,
// emits an inbound comms message whose ChannelID is the FULL origin JID — so the
// agent's reply goes back to the exact chat the message came from (which handles
// the "@lid" vs "@s.whatsapp.net" split transparently).
func (w *WhatsAppChannel) routeEvent(env wacliWebhookEnvelope) {
	w.routeEventDone(env, nil)
}

// routed is what became of a webhook event.
type routed int

const (
	routeDropped routed = iota // not for the agent: nothing to deliver again
	routeQueued                // in the inbox; done is called once it is handled
	routeFull                  // the inbox had no room
)

// routeEventDone routes an event as routeEvent does, with done set on the
// message it queues.
func (w *WhatsAppChannel) routeEventDone(env wacliWebhookEnvelope, done func(error)) routed {
	// Calls first: everything below reads a message body and gives up when there
	// is none, which a ringing call never has.
	if strings.HasPrefix(env.Event, "call.") {
		if env.Event == "call.incoming" {
			w.routeIncomingCall(env)
		}
		return routeDropped
	}

	msg := env.Payload.Message
	chatJID := strings.TrimSpace(env.Payload.Chat.JID)
	if chatJID == "" {
		chatJID = strings.TrimSpace(msg.ChatJID)
	}
	// The account's own sends are never answered (see below), but one made
	// through wacli directly — a shell's `wacli send`, a workflow's tool — is
	// recorded from its echo, so nothing can say it twice without knowing.
	if env.Event == "outgoing_message" {
		if env.Payload.Source == "wacli_api" {
			w.echoSent(chatJID, msg)
		}
		return routeDropped
	}
	body := strings.TrimSpace(msg.Content)
	// Media (image/PDF/Excel/doc/video/voice) arrives with an empty text body.
	// Instead of dropping it, attach a marker so the agent knows a file came in
	// and can call whatsapp.view_media to actually see/read it. Any caption on
	// the media is preserved alongside the marker.
	if mediaLabel := whatsappMediaLabel(msg.MessageType); mediaLabel != "" {
		marker := fmt.Sprintf("[received a %s — to see/read it, call whatsapp.view_media with chat=%q and message_id=%q]",
			mediaLabel, chatJID, msg.ID)
		if body == "" {
			body = marker
		} else {
			body = body + "\n" + marker
		}
	}
	rev, isRevision := whatsappRevision(chatJID, msg)
	if isRevision {
		if !comms.Revisions() {
			return routeDropped // as before the switch: not a new message
		}
		if rev.Kind == comms.RevisionDeleted {
			body = "(deleted)"
		}
	}
	if body == "" {
		return routeDropped // truly empty / non-actionable (reaction, protocol message)
	}

	// No chat filtering here: which chats reach us is decided entirely by the
	// wacli webhook's scope (managed in wacli). We reply to whichever chat sent
	// the event.
	switch env.Event {
	case "incoming_message":
		// A message from the OTHER party — the only thing we ever respond to.
		// It makes the conversation count as flowing for the pacing of a reply.
		w.noteInbound(chatJID)
	case "outgoing_message":
		// This is a message the OPERATOR'S OWN account sent — either KARMAX
		// itself via the API (source "wacli_api") OR the operator typing from
		// their phone/WhatsApp Web (source "whatsapp_event"). We must NEVER treat
		// either as something to answer: replying to KARMAX's own send loops, and
		// replying to the operator's own message means KARMAX "self-replies" in
		// front of the recipient. So outgoing messages are NEVER routed as
		// inbound — they're only useful as context, which is read separately.
		return routeDropped
	default:
		return routeDropped
	}

	ts := msg.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}

	// A group is a group whatever the event says: WhatsApp keeps every group
	// on its g.us server, so the address alone settles it. An event that
	// lacked the flag once put a group message to the monitor as a direct
	// chat; it answered as it would one person, in the group.
	isGroup := env.Payload.Chat.IsGroup || IsGroupJID(chatJID)

	who := w.speakerOf(chatJID, isGroup, msg.SenderJID, env.Payload.SenderContact, env.Payload.Chat.Name)

	audience := chatAudience(chatJID, isGroup)
	cm := comms.Message{
		Audience:      audience,
		AddressedToUs: audience == comms.AudienceDM || msg.MentionsMe || msg.QuotedIsFromMe,
		ID:            messageKey(chatJID, msg.ID),
		ChannelID:     chatJID, // reply goes back to the originating chat
		ChannelType:   "whatsapp",
		SenderID:      normalizeJID(who.jid),
		SenderName:    who.name,
		Content:       body,
		Direction:     comms.Inbound,
		ReplyToID:     replyTo(chatJID, msg.QuotedID),
		Forwarded:     msg.IsForwarded,
		// HandleWebhook refuses what is not signed with it.
		SenderVerified: w.webhookSecret != "",
		Metadata: map[string]any{
			"wacli_message_id":  msg.ID,
			"chat_jid":          chatJID,
			"event":             env.Event,
			"source":            env.Payload.Source,
			"is_group":          isGroup,
			"chat_name":         env.Payload.Chat.Name,
			"mentions_me":       msg.MentionsMe,
			"quoted_is_from_me": msg.QuotedIsFromMe,
			"mention_count":     msg.MentionCount,
		},
		Timestamp: ts,
		// Unsigned, the body is whatever the caller wrote.
		SenderUnverified: w.webhookSecret == "",
	}
	who.metadata(cm.Metadata)
	if isRevision {
		cm.Revision = rev
		cm.Metadata["revision_of_id"] = firstNonEmpty(msg.EditOf, msg.RevokeOf)
		// Only a signed webhook vouches for who edited or deleted.
		cm.SenderUnverified = w.webhookSecret == ""
	}

	cm.Done = done

	select {
	case w.inbox <- cm:
		w.log.Info("whatsapp event dispatched to agent",
			zap.String("channel_id", w.id),
			zap.String("event", env.Event),
			zap.String("chat", chatJID),
		)
		return routeQueued
	default:
		w.log.Warn("whatsapp inbox full, dropping event", zap.String("channel_id", w.id))
		return routeFull
	}
}

// verifyWacliSignature checks the "sha256=<hex>" X-WACLI-Signature header.
func verifyWacliSignature(body []byte, secret, signature string) bool {
	signature = strings.TrimPrefix(strings.TrimSpace(signature), "sha256=")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(signature))
}

// chatAudience is who can read a chat: a group, one person, or, for any
// other kind of chat (a channel, a broadcast list), unknown.
func chatAudience(chatJID string, isGroup bool) comms.Audience {
	if isGroup {
		return comms.AudienceGroup
	}
	j := strings.ToLower(strings.TrimSpace(chatJID))
	if strings.HasSuffix(j, "@s.whatsapp.net") || strings.HasSuffix(j, "@lid") {
		return comms.AudienceDM
	}
	return comms.AudienceUnknown
}

// replyTo is the KARMAX id of the message a reply quotes, the same id that
// message was stored under; empty when it quotes nothing.
func replyTo(chatJID, quotedID string) string {
	if strings.TrimSpace(quotedID) == "" {
		return ""
	}
	return messageKey(chatJID, strings.TrimSpace(quotedID))
}

// IsGroupJID reports whether a chat address is a group's: WhatsApp keeps every
// group on the g.us server.
func IsGroupJID(jid string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(jid)), "@g.us")
}

// messageKey is a message's id in KARMAX: the same WhatsApp message always has
// the same one. wacli retries a delivery it is not sure landed, and a missed one
// is redelivered after a restart (replay.go), so a message can arrive again;
// the store keeps one row per id, and a repeat is recognised there and not
// acted on twice, across restarts too. Under a fresh id per arrival, every
// repeat was a new message and was answered again.
func messageKey(chatJID, messageID string) string {
	if strings.TrimSpace(messageID) == "" {
		return uuid.New().String() // nothing to recognise it by
	}
	return "whatsapp:" + chatJID + "/" + messageID
}

// normalizeJID reduces a JID or phone to bare digits for matching, stripping any
// "@domain" and ":device" suffix. "15551234567@s.whatsapp.net" -> "15551234567".
func normalizeJID(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "@:"); i >= 0 {
		s = s[:i]
	}
	return s
}

// Stop cancels the channel context.
func (w *WhatsAppChannel) Stop() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancel != nil {
		w.cancel()
	}
	return nil
}

// Send sends a text message to the given target (JID or phone number).
// If target is empty, the configured targetChat is used.
func (w *WhatsAppChannel) Send(ctx context.Context, target, content string) error {
	_, err := w.sendText(ctx, target, content, "", true, transportLimit)
	return err
}

// SendReplying is Send that can quote a message (replyTo is its id in that chat)
// and returns what wacli answered — the sent message's record, its id and the
// resolved recipient — as JSON, or nil when it said nothing parseable. A quoted
// reply is still a conversation: it is paced like any other text.
//
// The text goes whole, as one message, up to wholeTextLimit: wacli has no limit
// of its own and WhatsApp takes about 65,000 characters, so cutting at the
// 4096-byte transport size that Send uses would turn one message into several.
func (w *WhatsAppChannel) SendReplying(ctx context.Context, target, content, replyTo string) ([]byte, error) {
	return w.sendText(ctx, target, content, replyTo, true, wholeTextLimit)
}

// sendText is Send; allowPacing false is for a caller whose text is not a
// conversation (an embed is a structured notice).
func (w *WhatsAppChannel) sendText(ctx context.Context, target, content, replyTo string, allowPacing bool, maxLen int) ([]byte, error) {
	if strings.TrimSpace(content) == "" {
		w.log.Debug("skipping empty whatsapp message",
			zap.String("channel_id", w.id),
			zap.String("target", target),
		)
		return nil, nil
	}

	if target == "" {
		target = w.targetChat
	}
	if target == "" {
		return nil, comms.NotSent(fmt.Errorf("no target specified and no default target_chat configured"))
	}

	// Resolved before sending, so a name matching several people comes back as a
	// choice the caller can make rather than a send that simply failed.
	resolved, err := w.resolveTarget(ctx, target)
	if err != nil {
		return nil, comms.NotSent(err)
	}
	target = resolved

	// Conversational text to anyone but the operator is paced and kept in
	// order; a send to the operator's own chat goes out at once, since they are
	// waiting on it.
	paced := allowPacing && w.shouldPace(target)
	return w.deliver(ctx, target, content, replyTo, paced, maxLen)
}

// deliver sends text to a resolved target. Every send to a chat goes through
// the chat's turn so two overlapping ones never interleave; paced says whether
// it also gets the pause and typing.
//
// Only the pause and typing of a paced send follow the channel's context, so
// shutdown stops a message that has not started and never one already handed
// to wacli; an unpaced send (the operator's own chat, a notice) is untouched.
func (w *WhatsAppChannel) deliver(ctx context.Context, target, content, replyTo string, paced bool, maxLen int) ([]byte, error) {
	w.mu.RLock()
	pacer, stopped := w.pacer, w.ctx
	w.mu.RUnlock()

	var answer []byte
	err := pacer.Deliver(ctx, comms.Delivery{
		Chat:   chatKey(target),
		Target: target,
		Text:   content,
		Paced:  paced,
		Stop:   stopped,
		Typing: w,
		Send: func(ctx context.Context, text string) error {
			sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
			defer cancel()
			var err error
			answer, err = w.sendChunks(sendCtx, target, text, replyTo, maxLen)
			return err
		},
	})
	return answer, err
}

// chatKey is what orders deliveries to a person and what remembers when they
// last wrote: their account, however it was written — "+1555…", "1555…" and
// "1555…@s.whatsapp.net:7" are one person and one lane.
func chatKey(target string) string { return identity.Bare(target) }

// Queued is how many sends to target's chat hold or wait for its turn.
func (w *WhatsAppChannel) Queued(target string) int {
	w.mu.RLock()
	pacer := w.pacer
	w.mu.RUnlock()
	return pacer.Queued(chatKey(target))
}

// Exclusive runs fn holding target's turn, resolved like a send. For what is
// not text (a file, a quoted reply) sent by something other than Send, so it
// is ordered with the text around it.
func (w *WhatsAppChannel) Exclusive(ctx context.Context, target string, fn func(context.Context) error) error {
	resolved, err := w.resolveTarget(ctx, target)
	if err != nil {
		return err
	}
	w.mu.RLock()
	pacer := w.pacer
	w.mu.RUnlock()
	return pacer.Exclusive(ctx, chatKey(resolved), fn)
}

// sendChunks sends text, split at WhatsApp's practical limit.
func (w *WhatsAppChannel) sendChunks(sendCtx context.Context, target, content, replyTo string, maxLen int) ([]byte, error) {
	var answer []byte
	chunks := splitContent(content, maxLen)
	for i, chunk := range chunks {
		args := []string{"--to", target, "--text", chunk}
		if replyTo != "" && i == 0 {
			args = append(args, "--reply-to", replyTo)
		}
		out, err := w.runSend(sendCtx, args...)
		if err != nil {
			w.log.Error("failed to send whatsapp message",
				zap.String("channel_id", w.id),
				zap.String("target", target),
				zap.String("output", string(out)),
				zap.Error(err),
			)
			// wacli's own words travel with the error. They used to go only to
			// the log, so the caller got "exit status 1" and could not tell an
			// unresolvable recipient from a disconnected bridge — one is fixed by
			// retrying with a JID, the other cannot be fixed by retrying at all.
			reason := strings.TrimSpace(string(out))
			if i > 0 {
				// Earlier parts are already with the recipient: say so, so
				// nothing sends them again.
				return nil, &PartialSendError{Sent: i, Total: len(chunks), Err: fmt.Errorf("send whatsapp message to %q: %s", target, firstNonEmpty(reason, err.Error()))}
			}
			// wacli reports an address it cannot resolve in its own words. Typed
			// here so the send path can tell "you named a non-existent recipient"
			// from "the bridge is down" and only escalate the second.
			if strings.Contains(reason, "no matches found") {
				return nil, &comms.UnresolvedTargetError{Target: target, Reason: reason}
			}
			return nil, sendFailure(sendCtx, "send whatsapp message to "+strconv.Quote(target), reason, err)
		}
		answer = wacliAnswer(out)
	}
	return answer, nil
}

// bridgeRetryAfter is how long to wait before sending again when wacli is
// still not connected to WhatsApp after its own retries.
const bridgeRetryAfter = 30 * time.Second

// sendFailure is a failed `wacli send` as a typed error. Killed by the
// deadline, or failing without a word, it may already have gone out:
// ErrUnknownOutcome, never to be sent again blindly. A bridge not connected to
// WhatsApp sent nothing: ErrRateLimited, try later. Anything wacli refused in
// its own words: ErrRejected.
func sendFailure(ctx context.Context, what, reason string, err error) error {
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("%s: %w: %w", what, comms.ErrUnknownOutcome, ctx.Err())
	case bridgeNotReady(reason):
		return fmt.Errorf("%s: %s: %w", what, reason, comms.ErrRateLimited{After: bridgeRetryAfter})
	case strings.Contains(strings.ToLower(reason), "database is locked"):
		// wacli's own store was busy, which can be after WhatsApp took the
		// message (wacli stores it after sending): whether it went is unknown.
		return fmt.Errorf("%s: %s: %w: %w", what, reason, comms.ErrUnknownOutcome, err)
	case comms.SendOnce() && reason != "" && comms.LostWords(reason):
		// The connection went, not the message refused.
		return fmt.Errorf("%s: %s: %w: %w", what, reason, comms.ErrUnknownOutcome, err)
	case reason != "":
		return fmt.Errorf("%s: %s: %w", what, reason, comms.ErrRejected)
	}
	return fmt.Errorf("%s: %w: %w", what, comms.ErrUnknownOutcome, err)
}

// wacliAnswer is the JSON object `wacli send` printed — the API's answer: ok,
// resolved_to and the sent message's record — or nil if there is none in out.
func wacliAnswer(out []byte) []byte {
	i, j := bytes.IndexByte(out, '{'), bytes.LastIndexByte(out, '}')
	if i < 0 || j < i || !json.Valid(out[i:j+1]) {
		return nil
	}
	return out[i : j+1]
}

// SendEmbed formats a comms.Embed as plain text and sends it via Send.
// WhatsApp does not support rich embeds natively.
func (w *WhatsAppChannel) SendEmbed(ctx context.Context, target string, embed comms.Embed) error {
	var sb strings.Builder

	if embed.Title != "" {
		sb.WriteString("*")
		sb.WriteString(embed.Title)
		sb.WriteString("*\n")
	}
	if embed.Description != "" {
		sb.WriteString(embed.Description)
		sb.WriteString("\n")
	}
	for _, f := range embed.Fields {
		sb.WriteString("\n*")
		sb.WriteString(f.Name)
		sb.WriteString(":* ")
		sb.WriteString(f.Value)
	}
	if embed.Footer != "" {
		sb.WriteString("\n\n_")
		sb.WriteString(embed.Footer)
		sb.WriteString("_")
	}

	_, err := w.sendText(ctx, target, sb.String(), "", false, transportLimit)
	return err
}

// SendFile writes data to a temporary file and sends it via wacli --media flag.
func (w *WhatsAppChannel) SendFile(ctx context.Context, target, filename string, data []byte) error {
	if target == "" {
		target = w.targetChat
	}
	if target == "" {
		return comms.NotSent(fmt.Errorf("no target specified and no default target_chat configured"))
	}

	ext := filepath.Ext(filename)
	tmpFile, err := os.CreateTemp("", "karmax-wa-*"+ext)
	if err != nil {
		return comms.NotSent(fmt.Errorf("create temp file for whatsapp send: %w", err))
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if _, err := tmpFile.Write(data); err != nil {
		tmpFile.Close()
		return comms.NotSent(fmt.Errorf("write temp file for whatsapp send: %w", err))
	}
	tmpFile.Close()

	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	out, err := w.runSend(sendCtx, "--to", target, "--media", tmpPath)
	if err != nil {
		err = sendFailure(sendCtx, "send whatsapp file", strings.TrimSpace(string(out)), err)
		w.log.Error("failed to send whatsapp file",
			zap.String("channel_id", w.id),
			zap.String("target", target),
			zap.String("filename", filename),
			zap.String("output", string(out)),
			zap.Error(err),
		)
		return fmt.Errorf("send whatsapp file: %w", err)
	}
	return nil
}

// IncomingMessages returns the read-only channel of inbound messages.
func (w *WhatsAppChannel) IncomingMessages() <-chan comms.Message {
	return w.inbox
}

// runSend runs one `wacli send`, trying again while the bridge refuses it
// without having sent anything (bridgeNotReady), within ctx. It returns the
// last attempt's output and error.
func (w *WhatsAppChannel) runSend(ctx context.Context, args ...string) ([]byte, error) {
	argv := append([]string{"send"}, args...)
	for attempt := 0; ; attempt++ {
		out, err := exec.CommandContext(ctx, w.wacliPath, argv...).CombinedOutput()
		if err == nil || attempt >= len(bridgeRetryDelays) || !bridgeNotReady(string(out)) {
			return out, err
		}
		w.log.Info("wacli is not connected to WhatsApp yet; sending again shortly",
			zap.String("channel_id", w.id),
			zap.Int("attempt", attempt+1),
			zap.Duration("wait", bridgeRetryDelays[attempt]),
		)
		select {
		case <-ctx.Done():
			return out, err
		case <-time.After(bridgeRetryDelays[attempt]):
		}
	}
}

const (
	// transportLimit is how long one chunk of Send's text may be, in bytes.
	transportLimit = 4096
	// wholeTextLimit is where SendReplying finally cuts: well under WhatsApp's
	// own limit of about 65,000 characters, in bytes so that Devanagari or emoji
	// text, which takes several bytes a character, still fits.
	wholeTextLimit = 60000
)

// PartialSendError says a long text went out in parts and a later one failed:
// the first Sent of Total parts were delivered, so sending the text again would
// say them twice.
type PartialSendError struct {
	Sent, Total int
	Err         error
}

func (e *PartialSendError) Error() string {
	return fmt.Sprintf("only %d of %d parts were sent (the rest were not; do not send it all again): %v", e.Sent, e.Total, e.Err)
}
func (e *PartialSendError) Unwrap() error { return e.Err }

// PartlySent tells the send guard that some of it is with the recipient.
func (e *PartialSendError) PartlySent() bool { return true }

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// splitContent breaks s into chunks of at most maxLen bytes, never inside a
// character.
func splitContent(s string, maxLen int) []string {
	if len(s) <= maxLen {
		return []string{s}
	}
	var chunks []string
	for len(s) > 0 {
		end := maxLen
		if end >= len(s) {
			chunks = append(chunks, s)
			break
		}
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		if end == 0 { // a single character wider than maxLen
			end = maxLen
		}
		chunks = append(chunks, s[:end])
		s = s[end:]
	}
	return chunks
}

// whatsappMediaLabel maps a wacli message_type to a human media label, or ""
// for non-media (text, reactions, unknown/protocol messages).
func whatsappMediaLabel(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "image":
		return "image"
	case "document":
		return "document/file (PDF, Excel, doc, etc.)"
	case "video":
		return "video"
	case "audio", "ptt":
		return "voice note/audio"
	case "sticker":
		return "sticker"
	default:
		return ""
	}
}

// wacliCallPayload is what wacli sends on a call webhook.
type wacliCallPayload struct {
	CallID   string `json:"call_id"`
	PeerJID  string `json:"peer_jid"`
	PeerName string `json:"peer_name"`
	Video    bool   `json:"video"`
}

// routeIncomingCall turns a ringing call into a turn for the agent.
//
// wacli cannot bridge an INBOUND call to the relay — only outbound calls stream
// — so the agent cannot pick this one up and talk. What it can do is ring back
// immediately with a real conversation, which is why the marker says so rather
// than leaving the agent to work out that answering is not on the table.
func (w *WhatsAppChannel) routeIncomingCall(env wacliWebhookEnvelope) {
	var call wacliCallPayload
	if len(env.Raw) > 0 {
		_ = json.Unmarshal(env.Raw, &call)
	}
	peer := strings.TrimSpace(call.PeerJID)
	if peer == "" {
		// Loudly: this exact silence is how an unanswered ring went
		// undiagnosed — the webhook arrived, parsed to nothing, and left no
		// trace of either fact.
		w.log.Warn("incoming call event carried no peer; ignoring it",
			zap.String("payload", string(env.Raw)))
		return
	}
	caller := w.speakerOf(peer, false, peer, &wacliContact{PushName: call.PeerName}, "")
	who := caller.name

	// Answer it ourselves when the relay is up. This is the whole point of the
	// voice stack: the operator rings their assistant and it picks up. Only on
	// failure does the old behaviour run — describe the ring to the agent so it
	// can ring back.
	w.mu.RLock()
	answer := w.answerStream
	w.mu.RUnlock()
	if answer != nil {
		if err := answer(call.CallID); err == nil {
			w.log.Info("answered an incoming call with a live conversation",
				zap.String("from", who), zap.String("call_id", call.CallID))
			return
		} else {
			w.log.Warn("could not answer the incoming call; telling the agent instead",
				zap.String("call_id", call.CallID), zap.Error(err))
		}
	}

	kind := "voice"
	if call.Video {
		kind = "video"
	}
	again := ""
	if comms.SendOnce() { // only then does call.start refuse a double
		again = "If nobody picks up, trying again later is a good reason for repeat: true. "
	}
	body := fmt.Sprintf(
		"[%s is calling you on WhatsApp right now (%s call). You CANNOT answer an incoming call — "+
			"the bridge only streams outgoing ones. If it is worth talking, call them straight back with "+
			"call.start(to=%q, purpose=\"they rang a moment ago and it could not be answered: open with something like 'you rang?', hear what they want, and pass it on\"). %sOtherwise send a message.]",
		who, kind, peer, again)

	cm := comms.Message{
		ID:          uuid.New().String(),
		ChannelID:   peer,
		ChannelType: "whatsapp",
		SenderID:    normalizeJID(peer),
		SenderName:  who,
		Content:     body,
		// As for a message: unsigned, anybody could have written it.
		SenderUnverified: w.webhookSecret == "",
		Direction:        comms.Inbound,
		Timestamp:        time.Now(),
		Metadata: map[string]any{
			"call_id":   call.CallID,
			"is_call":   true,
			"chat_name": who,
		},
	}
	caller.metadata(cm.Metadata)
	select {
	case w.inbox <- cm:
		w.log.Info("routed an incoming call to the agent",
			zap.String("peer", normalizeJID(peer)), zap.String("call_id", call.CallID))
	default:
		w.log.Warn("dropped an incoming call: the inbox is full", zap.String("peer", peer))
	}
}

// whatsappRevision reads an edit or a "delete for everyone" from wacli's
// message, naming the original as messageKey does.
func whatsappRevision(chatJID string, msg wacliMessage) (comms.Revision, bool) {
	switch {
	case strings.TrimSpace(msg.EditOf) != "":
		return comms.Revision{Kind: comms.RevisionEdited, Of: messageKey(chatJID, msg.EditOf)}, true
	case strings.TrimSpace(msg.RevokeOf) != "":
		return comms.Revision{Kind: comms.RevisionDeleted, Of: messageKey(chatJID, msg.RevokeOf)}, true
	}
	return comms.Revision{}, false
}
