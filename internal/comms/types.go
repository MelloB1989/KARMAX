package comms

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/switches"
)

// MessageDirection indicates whether a message was received or sent.
type MessageDirection string

const (
	Inbound  MessageDirection = "inbound"
	Outbound MessageDirection = "outbound"
)

// Message represents a single communication message across any channel.
type Message struct {
	ID          string
	ChannelID   string
	ChannelType string
	SenderID    string
	SenderName  string
	Content     string
	Direction   MessageDirection
	ReplyToID   string
	// ThreadID is set by channels with threads: the thread the message is in,
	// by its own id or its first message's. A quote is not one.
	ThreadID    string
	Attachments []Attachment
	Metadata    map[string]any
	Timestamp   time.Time
	// Audience is who can read the chat, as the adapter knows it from the
	// provider. Left empty, the old is_group key decides, and without that it
	// is unknown.
	Audience Audience
	// AddressedToUs is true when the message speaks to KARMAX: a direct
	// chat, a mention of KARMAX, or a reply to KARMAX.
	AddressedToUs bool
	// SenderUnverified is true when nothing vouches for who sent it: it came
	// in on a channel that checks no token. Such a sender is never the
	// operator, nor any known person.
	SenderUnverified bool
	// SenderVerified is true when the channel checked a secret or a signature
	// that only the provider has. The adapter sets it, never the message.
	SenderVerified bool
	// Forwarded is whether its sender passed on somebody else's message; nil
	// when the channel does not say.
	Forwarded *bool
	// Revision says whether this is an edit or a deletion of an earlier
	// message; zero for a new message.
	Revision Revision
	// Done, when set, is called once the manager has handled the message:
	// nil when it is stored and published (or was already), an error when the
	// provider must deliver it again. An adapter that acknowledges its
	// provider only after Done(nil) loses nothing to a crash or a failure.
	Done func(error) `json:"-"`
}

// Revisions reports whether an adapter that can tell passes on edits and
// deletions as revisions of the original (KARMAX_COMMS_REVISIONS=1). Off,
// they are dropped as before.
func Revisions() bool {
	return switches.On("KARMAX_COMMS_REVISIONS")
}

// DurableAck reports whether inbound messages are acknowledged only once
// stored and published (KARMAX_COMMS_DURABLE_ACK=1). Off by default.
func DurableAck() bool {
	return switches.On("KARMAX_COMMS_DURABLE_ACK")
}

// RequireToken reports whether a channel that can't check who posts to it (no
// token, no signing secret) refuses posts (KARMAX_COMMS_REQUIRE_TOKEN=1). Off,
// it accepts them and marks their sender unverified.
func RequireToken() bool { return switches.On("KARMAX_COMMS_REQUIRE_TOKEN") }

// Attachment holds file data associated with a message.
type Attachment struct {
	Filename string
	URL      string
	MimeType string
	Data     []byte
}

// Embed represents a rich embed message (e.g., Discord embeds).
type Embed struct {
	Title       string
	Description string
	Color       int
	Fields      []EmbedField
	Footer      string
}

// EmbedField is a single field within an Embed.
type EmbedField struct {
	Name   string
	Value  string
	Inline bool
}

// Channel is the interface every communication backend must implement.
type Channel interface {
	ID() string
	Type() string
	Start(ctx context.Context) error
	Stop() error
	Send(ctx context.Context, target string, content string) error
	SendEmbed(ctx context.Context, target string, embed Embed) error
	SendFile(ctx context.Context, target string, filename string, data []byte) error
	IncomingMessages() <-chan Message
}

// UnresolvedTargetError says the recipient could not be found — a bad address,
// not a broken channel.
//
// The distinction decides whether the operator is woken. A send that fails
// because the transport is down is a system fault worth a critical alert on
// another channel; a send that fails because the caller named something that is
// not a person is a caller mistake, and paging the operator about it turns one
// bad tool call into an alert on their phone.
type UnresolvedTargetError struct {
	Target string
	Reason string
}

func (e *UnresolvedTargetError) Error() string {
	if e.Reason == "" {
		return "no such recipient: " + e.Target
	}
	return "no such recipient " + e.Target + ": " + e.Reason
}

// TargetCandidate is one conversation a name might have meant.
type TargetCandidate struct {
	JID     string `json:"jid"`
	Name    string `json:"name"`
	Phone   string `json:"phone,omitempty"`
	IsGroup bool   `json:"is_group"`
}

// AmbiguousTargetError says a name matched several conversations.
//
// Distinct from UnresolvedTargetError because the fix is different: nothing
// matched means find another address, several matched means pick one. Sending
// to a guess is the one option not on the table — a message to the wrong "Dev"
// cannot be taken back — so the candidates travel with the error and whoever
// asked gets to choose.
type AmbiguousTargetError struct {
	Target     string
	Candidates []TargetCandidate
}

func (e *AmbiguousTargetError) Error() string {
	names := make([]string, 0, len(e.Candidates))
	for i, c := range e.Candidates {
		if i == 5 {
			break
		}
		label := c.Name
		if label == "" {
			label = c.JID
		}
		names = append(names, label+" <"+c.JID+">")
	}
	return "\"" + e.Target + "\" matches several conversations: " + strings.Join(names, ", ")
}

// isAddressingMistake reports whether a send failed because of who it was
// addressed to rather than because the channel is broken.
//
// One list, so a new addressing error cannot be added without the send path
// learning about it — the first version checked only "matched nothing" and let
// "matched several" page the operator, which is the same failure wearing a
// different type.
func isAddressingMistake(err error) bool {
	var unresolved *UnresolvedTargetError
	var ambiguous *AmbiguousTargetError
	var stopped *StoppedError
	// A paced send stopped during its pause (shutdown, a caller that gave up)
	// is not a broken channel either: nothing was attempted.
	return errors.As(err, &unresolved) || errors.As(err, &ambiguous) || errors.As(err, &stopped)
}

// Audience is who can read a conversation.
type Audience string

const (
	// AudienceDM is a chat between one person and KARMAX's account.
	AudienceDM Audience = "dm"
	// AudienceGroup is a chat with chosen members.
	AudienceGroup Audience = "group"
	// AudiencePublic is a chat anyone in the workspace can join.
	AudiencePublic Audience = "public"
	// AudienceUnknown is a chat the provider did not describe. It is never
	// treated as a DM.
	AudienceUnknown Audience = "unknown"
)

// ParseAudience reads an audience; anything it does not know is unknown.
func ParseAudience(s string) Audience {
	switch a := Audience(strings.ToLower(strings.TrimSpace(s))); a {
	case AudienceDM, AudienceGroup, AudiencePublic:
		return a
	}
	return AudienceUnknown
}

// Sender is who wrote an inbound message.
type Sender struct {
	ID     string // the provider's id for the person or bot
	Handle string // what the provider shows for them
	IsBot  bool
	IsUs   bool // written by the account KARMAX speaks as
	// Unverified: nothing vouches for ID; it names nobody known.
	Unverified bool
	// Verified: the channel checked a secret or a signature.
	Verified bool
}

// RevisionKind says whether a message is new, an edit or a deletion.
type RevisionKind string

const (
	RevisionNew     RevisionKind = "new"
	RevisionEdited  RevisionKind = "edited"
	RevisionDeleted RevisionKind = "deleted"
)

// Revision is a message's place in its own history: an edit or a deletion
// names the original's id in Of.
type Revision struct {
	Kind RevisionKind
	Of   string
}

// InboundMessage is one inbound item in the shape every channel and source
// shares: which conversation, on which account, from whom, who else can read
// it, and whether it speaks to KARMAX.
type InboundMessage struct {
	ID, Channel, Account string
	Conversation         bus.Conversation
	Thread               string
	InThread             bool // Thread is a thread of the channel's own, not a quoted message
	From                 Sender
	Audience             Audience
	AddressedToUs        bool
	Text                 string
	Attachments          []Attachment
	Revision             Revision
	At                   time.Time
}

// OutboundMessage is one send, in the shape every channel shares.
type OutboundMessage struct {
	Account, Target, Thread, Text string
	Attachments                   []Attachment
}

// Receipt is what a provider confirmed about a send.
type Receipt struct {
	ID           string
	Conversation bus.Conversation
	At           time.Time
}

// ErrRateLimited is a send the provider refused for now; After is how long it
// asked to wait.
type ErrRateLimited struct {
	After time.Duration
}

func (e ErrRateLimited) Error() string {
	return "rate limited: retry after " + e.After.String()
}

var (
	// ErrRejected is a send the provider refused for good.
	ErrRejected = errors.New("send rejected by the provider")
	// ErrUnknownOutcome is a send that may or may not have gone through. It
	// must not be repeated blindly.
	ErrUnknownOutcome = errors.New("send outcome unknown")
)

// Capability is one thing the conformance suite checks a channel does.
type Capability string

const (
	CapRedelivery      Capability = "redelivery"       // the same item twice, and after a restart: one event
	CapAccounts        Capability = "accounts"         // two accounts in one chat stay distinct
	CapDurableAck      Capability = "durable_ack"      // not acknowledged until stored and published
	CapFullInbox       Capability = "full_inbox"       // a full inbox refuses and drops nothing
	CapAudience        Capability = "audience"         // DM, group, mention and thread reply reported
	CapUnknownAudience Capability = "unknown_audience" // an unknown audience is reported as unknown
	CapAttachments     Capability = "attachments"      // an attachment without text gives an entry
	CapRevisions       Capability = "revisions"        // an edit and a delete name the original
	CapOrdering        Capability = "ordering"         // order holds within a conversation
	CapNoSelfTurn      Capability = "no_self_turn"     // KARMAX's own send starts no turn
	CapTypedSend       Capability = "typed_send"       // a send returns an id or a typed error
	CapSendRecorded    Capability = "send_recorded"    // every send is recorded once, files included
	CapThreadReply     Capability = "thread_reply"     // a reply goes to the thread it came from
)

// AllCapabilities lists every capability, in the order the suite checks them.
func AllCapabilities() []Capability {
	return []Capability{CapRedelivery, CapAccounts, CapDurableAck, CapFullInbox, CapAudience, CapUnknownAudience,
		CapAttachments, CapRevisions, CapOrdering, CapNoSelfTurn, CapTypedSend, CapSendRecorded, CapThreadReply}
}

// Support says whether a channel has a capability, and if not, why.
type Support struct {
	Yes    bool
	Reason string
}

// Supported is a capability the channel has.
func Supported() Support { return Support{Yes: true} }

// Unsupported is a declared gap, with its reason.
func Unsupported(reason string) Support { return Support{Reason: reason} }

// CapabilityReporter is a channel that declares what it supports.
type CapabilityReporter interface {
	Capabilities() map[Capability]Support
}

// Warner is a channel with standing problems in how it is set up, each a
// sentence for `karmax status`.
type Warner interface {
	Warnings() []string
}

// Fallbacker is implemented by a channel that posts to a default chat when a
// target is not one it knows.
type Fallbacker interface {
	// FallsBack reports whether a post to target goes to the default chat
	// instead, and whether target is a chat that wrote here, so that the post
	// is a reply to it.
	FallsBack(target string) (fallback, reply bool)
}
