package memory

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/google/uuid"
)

// Where a piece of work came from, carried to the tools that write and read
// memory so they can tag it without every caller threading it through.

type sourceKey struct{}

// Audiences of a memory that did not come from one chat. A memory from a chat
// has that chat's conversation key (bus.Conversation.Key) instead.
const (
	// AudienceOperator is also what an unknown source means.
	AudienceOperator = "operator"
	// AudienceBoundary is everyone in the memory's boundary. Only code that
	// knows the operator marked it so may set it.
	AudienceBoundary = "boundary"
)

// Source is where what KARMAX learned came from. It is taken from the event
// being worked on and never from a tool's arguments, because it decides who
// may be told the fact later.
type Source struct {
	// Channel names the medium, and Account the login it arrived on.
	Channel string `json:"channel,omitempty"`
	Account string `json:"account,omitempty"`
	// Conversation is the chat's key; Chat is the provider's own id for it.
	Conversation string `json:"conversation,omitempty"`
	Chat         string `json:"chat,omitempty"`
	// Wider is the key of the chat this conversation is a part of, such as a
	// thread's space: the same people read both. Empty for a whole chat.
	Wider string `json:"wider,omitempty"`
	// Person is who wrote the message.
	Person string `json:"person,omitempty"`
	// Writer is the other person of a direct chat a note was extracted from,
	// and WriterOperator says the operator alone wrote what it was read from.
	// They only help tell whom a name means (StoreSubjects.Person), decide
	// nothing about who may read the note, and are never stored.
	Writer         string `json:"-"`
	WriterOperator bool   `json:"-"`
	// Group says the chat is known to be of several people. Like Writer it only
	// helps tell whom a name means, and is never stored.
	Group bool `json:"-"`
	// InGroup is what a record keeps of it, for the list of 'memory open' alone:
	// the chat's service said that it is of several people. Without it nobody
	// knows, as with every older record. It is never set for a guess, and nobody
	// is told more by it before a person has opened the note.
	InGroup bool `json:"group,omitempty"`
	// grouped is InGroup before there is a record: the event said it.
	grouped bool
	// whole is MemoryEntry.Whole, for saidWithin.
	whole bool
	// said is saidInAll, on what SourceOfFacts gives alone.
	said []string
	// Operator says the work is the operator's own: a message in their own chat,
	// KARMAX's upkeep, or a job they set. Only code that knows may set it.
	Operator bool `json:"operator,omitempty"`
	// Audience is who may be told: AudienceOperator, AudienceBoundary or a
	// conversation key. Empty means AudienceOperator.
	Audience string `json:"audience,omitempty"`
	// Told are the people who heard it, by their ids in the directory, and
	// OpenTo a company whose staff may all read where it was said. Neither is
	// set while nobody can say who is in the chat. See readers.go.
	Told   []string `json:"told,omitempty"`
	OpenTo string   `json:"open_to,omitempty"`
	// Direct says Person is alone with KARMAX in the chat.
	Direct bool `json:"direct,omitempty"`
	// Boundary is the company, or the operator's private life.
	Boundary  string `json:"boundary,omitempty"`
	MessageID string `json:"message_id,omitempty"`
	// Item is the work item, and Refs tags for what it is about, such as
	// "pr:owner/repo#12". Both are set by whoever placed the event.
	Item string   `json:"item,omitempty"`
	Refs []string `json:"refs,omitempty"`
	// Mixed says the fact was made from several sources that are all known, which
	// is why Channel may be empty, and Apart that one of them was a direct chat.
	Mixed bool `json:"mixed,omitempty"`
	Apart bool `json:"apart,omitempty"`
	// Unsure says that where some of the fact is from is not known, whatever
	// the other fields say of the rest.
	Unsure bool `json:"unsure,omitempty"`
	// Typed says the operator typed the fact on the review page. Only Correction
	// sets it: no event, no loop and no argument of a tool can.
	Typed bool `json:"typed,omitempty"`
	// At is when the triggering message was sent, which is when what the agent
	// learns from it happened.
	At time.Time `json:"at,omitzero"`
	// Dated is when somebody last told the fact or gave it other words, where
	// that is not At: At also says which of two tellings is the newer.
	Dated time.Time `json:"dated,omitzero"`
	// Unasked says that a timer, a job or a loop does the work, whoever set it
	// and wherever. What it rewords keeps its date. No record of a fact has it.
	Unasked bool `json:"unasked,omitempty"`
	shape   chatShape
}

// Known reports a source that says anything about where a fact came from.
func (s Source) Known() bool {
	return s.Channel != "" || s.Conversation != "" || s.Audience != "" || s.Chat != "" || s.Person != ""
}

// several reports a chat known to be of several people.
func (s Source) several() bool {
	return s.Group || strings.HasSuffix(strings.ToLower(s.Chat), "@g.us")
}

// own is a recorded source as the chat s knows it. That a chat is of several
// people decides nothing in a record (InGroup), and only WhatsApp's ids tell it,
// so what a group said reads as a direct chat's. When s is a group and the record is of the same chat, it is that
// group's. Nothing else is changed: what the record says of another chat (Apart,
// Unsure) or of a person alone stays.
func (s Source) own(recorded Source) Source {
	if s.several() && s.Conversation != "" && recorded.WholeChat() == s.WholeChat() && !recorded.Direct {
		recorded.Group = true
	}
	return recorded
}

// inGroup reports a chat whose service said that it is of several people.
func (s Source) inGroup() bool {
	return s.Conversation != "" && !s.Direct && (s.Group || s.InGroup || s.grouped)
}

// Recorded is s as a record keeps it.
func (s Source) Recorded() Source {
	s.InGroup = s.inGroup()
	return s
}

// Resumed is a recorded source as that of work that goes on for the same chat: a
// group's reminder, job or waiting run is the group's again. A note's source is
// never read so.
func (s Source) Resumed() Source {
	s.Group = s.inGroup()
	return s
}

func (s Source) audience() string {
	if s.Audience == "" {
		return AudienceOperator
	}
	return s.Audience
}

// Internal is the source of what KARMAX itself wrote down, such as a loop's log
// or a nightly review: the operator's only.
func Internal(channel string) Source {
	return Source{Channel: channel, Audience: AudienceOperator, Operator: true}
}

// ChatSource is the source of a message in one chat of one account.
func ChatSource(channel, account, chat, person, messageID string, at time.Time) Source {
	s := Source{Channel: channel, Account: account, Chat: chat, Person: person, MessageID: messageID, At: at}
	id := chat
	if account != "" && chat != "" {
		id = strings.ToLower(account) + "/" + chat
	}
	return s.in(bus.Conversation{Channel: channel, ID: id})
}

func (s Source) in(c bus.Conversation) Source {
	s.Wider = bus.Conversation{Channel: c.Channel, ID: c.Wider}.Key()
	if s.Conversation = c.Key(); s.Conversation != "" {
		s.Audience = s.Conversation
	} else {
		s.Audience = AudienceOperator
	}
	return s
}

// PayloadSource is where the payload of a job or a timer says who set it.
const PayloadSource = "memory_source"

// CarrySource writes the source of the current work into the payload of a job
// or a timer it sets, so that the turn it wakes later is its maker's too: it
// may recall what they may. What the payload said itself is overwritten, since
// a model wrote it.
func CarrySource(ctx context.Context, payload map[string]any) map[string]any {
	out := maps.Clone(payload)
	if out == nil {
		out = map[string]any{}
	}
	raw, _ := json.Marshal(SourceFrom(ctx).AfterTurn(ctx).Recorded()) // it may tell the later turn what this one read
	out[PayloadSource] = string(raw)
	return out
}

// carried is the source of whoever set the job or timer that fired, or gave the
// work of a delegation that ended. A job that
// carries none was set by code or the config, which is the operator's, unless
// its id is one that the tools give: those are from before sources were carried.
func carried(evt bus.Event) (Source, bool) {
	switch evt.Kind {
	case bus.EventScheduledJob, bus.EventTimerFired:
	case bus.EventDelegationDone:
		if fromOutside(evt) {
			return Source{}, false
		}
	default:
		return Source{}, false
	}
	raw, ok := evt.Payload[PayloadSource].(string)
	if inner, is := evt.Payload["payload"].(map[string]any); !ok && is {
		raw, ok = inner[PayloadSource].(string)
	}
	var s Source
	if ok {
		if json.Unmarshal([]byte(raw), &s) != nil {
			return Source{}, false
		}
		s.At = evt.Timestamp
		return s, true
	}
	id, _ := evt.Payload["job_id"].(string)
	if evt.Kind != bus.EventScheduledJob || id == "" || uuid.Validate(id) == nil || strings.HasPrefix(id, "once:") {
		return Source{}, false
	}
	s = Internal(string(evt.Kind))
	s.At = evt.Timestamp
	return s, true
}

// SenderUnverified reports a message whose sender nothing vouches for.
func SenderUnverified(payload map[string]any) bool {
	v, _ := payload["sender_unverified"].(bool)
	return v
}

// SourceOf is where an event came from: for a job or a timer, whoever set it.
// An event in no conversation is the operator's only. Operator, Boundary, Item
// and Refs are otherwise for whoever placed the event.
func SourceOf(evt bus.Event) Source {
	unasked := evt.Kind == bus.EventTimerFired || evt.Kind == bus.EventScheduledJob
	if s, ok := carried(evt); ok {
		s.Typed = false // a payload may say anything; CarrySource wrote its chat
		s.Unasked = s.Unasked || unasked
		return s.Resumed()
	}
	str := func(k string) string { v, _ := evt.Payload[k].(string); return strings.TrimSpace(v) }
	first := func(keys ...string) string {
		for _, k := range keys {
			if v := str(k); v != "" {
				return v
			}
		}
		return ""
	}
	s := Source{Channel: string(evt.Kind), At: evt.Timestamp, Unasked: unasked}
	if v := first("channel_type", "source"); v != "" {
		s.Channel = v
	}
	s.Account = first("account", "karmax_channel_id")
	c, ok := bus.ConversationOf(evt)
	if evt.Kind == bus.EventCommsMessage {
		s.Chat, s.Person, s.MessageID = str("channel_id"), str("sender_id"), str("message_id")
		s.Direct = str("audience") == "dm" && !SenderUnverified(evt.Payload)
		s.Group = str("audience") == "group"
		if !ok && s.Chat != "" {
			// A channel that does not name its conversation yet: the chat, on
			// the account that received it, written as comms' envelope does.
			c = bus.Conversation{Channel: s.Channel, ID: s.Account + "/" + s.Chat}
		}
	} else {
		s.MessageID = first("key", "id")
	}
	if s.Person == "" {
		s.Person = c.Person
	}
	switch str("audience") {
	case "group", "public":
		s.grouped = evt.Kind == bus.EventCommsMessage || evt.Kind == bus.EventWebhookFired && str("source") != "" && !fromOutside(evt)
	}
	s.shape = shapeOf(evt)
	return s.in(c)
}

// chatShape is whether a chat is one person's or several's, as its service calls
// it. It is for counting alone and gives no rights.
type chatShape int

const (
	shapeUnknown chatShape = iota
	shapeDirect
	shapeGroup
)

func shapeOf(evt bus.Event) chatShape {
	if fromOutside(evt) {
		return shapeUnknown
	}
	data, _ := evt.Payload["data"].(map[string]any)
	kind, _ := data["space_type"].(string)
	switch kind {
	case "DIRECT_MESSAGE":
		return shapeDirect
	case "GROUP_CHAT", "SPACE":
		return shapeGroup
	}
	return shapeUnknown
}

// fromOutside reports an event whose payload somebody else wrote.
func fromOutside(evt bus.Event) bool { return bus.Posted(evt) }

// sameChat reports two sources of one chat of which at most one says through
// which account it was read, so that their keys differ.
func sameChat(a, b Source) bool {
	return a.Chat != "" && a.Chat == b.Chat && a.Channel != "" && strings.EqualFold(a.Channel, b.Channel) &&
		(a.Conversation == b.Conversation || a.Account == "" || b.Account == "")
}

// sameWhole reports two sources of one chat, or of parts of one.
func sameWhole(a, b Source) bool {
	return a.WholeChat() != "" && a.WholeChat() == b.WholeChat()
}

// sameAudience reports two sources whose facts may be told to the same people.
func sameAudience(a, b Source) bool {
	return a.audience() == b.audience() ||
		a.Audience != "" && a.Audience == a.Conversation && b.Audience != "" && b.Audience == b.Conversation && sameChat(a, b)
}

// Narrowest is the source of one fact made from several: what they agree on,
// and the narrowest of their audiences. Two chats share no audience but the
// operator.
func Narrowest(of ...Source) Source {
	if len(of) == 0 {
		return Source{Audience: AudienceOperator}
	}
	out := of[0]
	out.said = nil
	out.Audience = out.audience()
	for _, s := range of[1:] {
		x, y := out.origin(), s.origin() // before what they differ in is dropped
		dated := laterOf(out.Dated, s.Dated)
		if !dated.IsZero() {
			dated = laterOf(out.toldAt(), s.toldAt())
		}
		out.Apart = x == originDirect || y == originDirect
		out.Unsure = out.Unsure || s.Unsure || x == originUnknown || y == originUnknown
		out.Mixed = x == originKnown && y == originKnown
		a := s.audience()
		switch {
		case sameAudience(out, s) && s.Boundary == out.Boundary:
		case s.Boundary != out.Boundary:
			out.Audience = AudienceOperator
		case out.Audience == AudienceBoundary:
			out.Audience = a
		case a == AudienceBoundary:
		default:
			out.Audience = AudienceOperator
		}
		for _, f := range []struct{ a, b *string }{
			{&out.Channel, &s.Channel}, {&out.Account, &s.Account}, {&out.Conversation, &s.Conversation}, {&out.Wider, &s.Wider}, {&out.Chat, &s.Chat},
			{&out.Person, &s.Person}, {&out.Writer, &s.Writer}, {&out.Boundary, &s.Boundary}, {&out.MessageID, &s.MessageID}, {&out.Item, &s.Item},
		} {
			if *f.a != *f.b {
				*f.a = ""
			}
		}
		out.Refs = slices.DeleteFunc(slices.Clone(out.Refs), func(r string) bool { return !slices.Contains(s.Refs, r) })
		out.Operator = out.Operator && s.Operator
		out.WriterOperator = out.WriterOperator && s.WriterOperator
		out.Typed = out.Typed && s.Typed
		out.Group = out.Group && s.Group
		out.InGroup, out.grouped = out.inGroup() && s.inGroup(), false
		out.Direct = out.Direct && s.Direct
		out.At = laterOf(out.At, s.At)
		out.Dated, out.Unasked = dated, out.Unasked && s.Unasked
	}
	return out
}

// unasked reports work that nobody asks for now: see Unasked.
func (s Source) unasked() bool { return s.Unasked || s.origin() == originScheduled }

// toldAt is when somebody told a fact with this source, zero when that is not
// known or nobody did.
func (s Source) toldAt() time.Time {
	if o := s.origin(); s.Dated.IsZero() && (o == originKnown || o == originDirect) {
		return s.At
	}
	return s.Dated
}

// WithSource attaches the origin of the current work to ctx.
func WithSource(ctx context.Context, s Source) context.Context {
	if ctx.Value(onBehalfKey{}) != nil {
		ctx = context.WithValue(ctx, onBehalfKey{}, nil)
	}
	return context.WithValue(ctx, sourceKey{}, s)
}

// SourceFrom returns the origin attached to ctx, zero when there is none.
func SourceFrom(ctx context.Context) Source {
	s, _ := ctx.Value(sourceKey{}).(Source)
	return s
}

type windowKey struct{}

// Window is a time range a question is bounded to.
type Window struct{ Since, Until time.Time }

// WithWindow bounds retrievals made under ctx to a time range.
func WithWindow(ctx context.Context, w Window) context.Context {
	if w.Since.IsZero() && w.Until.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, windowKey{}, w)
}

// WindowFrom returns the range attached to ctx, zero when unbounded.
func WindowFrom(ctx context.Context) Window {
	w, _ := ctx.Value(windowKey{}).(Window)
	return w
}

// ParseWhen reads a time a caller wrote: RFC 3339, a datetime, or a bare date
// in loc. A bare Until date is the END of that day, so "until Tuesday" includes
// Tuesday.
func ParseWhen(s string, loc *time.Location, endOfDay bool) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if loc == nil {
		loc = time.UTC
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, true
		}
	}
	if t, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
		if endOfDay {
			t = t.AddDate(0, 0, 1).Add(-time.Second)
		}
		return t, true
	}
	return time.Time{}, false
}

const (
	personPrefix = "person:"
	chatPrefix   = "chat:"
)

// PersonTag and ChatTag are the tags a write carries so a later question can
// be scoped to one person or one conversation.
func PersonTag(id string) string {
	if strings.TrimSpace(id) == "" {
		return ""
	}
	return personPrefix + sanitiseMember(id)
}

func ChatTag(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if i := strings.IndexAny(id, "@:"); i >= 0 {
		id = id[:i]
	}
	if id == "" {
		return ""
	}
	return chatPrefix + sanitiseMember(id)
}

// The server's tag rules: letters, digits, spaces and - _ . : / # @, at most
// 32 tags of 64 characters, and one that breaks them refuses the whole write.
const (
	maxTags   = 32
	maxTagLen = 64
)

func cleanTag(t string) string {
	t = strings.ToLower(strings.TrimSpace(t))
	var b strings.Builder
	n := 0
	for _, r := range t {
		if n >= maxTagLen {
			break
		}
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r), strings.ContainsRune(" -_.:/#@", r):
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
		n++
	}
	// The server folds a run of spaces into one.
	return strings.Join(strings.Fields(b.String()), " ")
}

// unionTags folds incoming onto existing, both cleaned to the server's rules.
// Past the cap it is the existing tags that give way: what this write is about
// outranks what an earlier one was.
func unionTags(existing, incoming []string) []string {
	seen := map[string]bool{}
	pick := func(in []string, room int) []string {
		var out []string
		for _, t := range in {
			t = cleanTag(t)
			if t == "" || seen[t] || len(out) >= room {
				continue
			}
			seen[t] = true
			out = append(out, t)
		}
		return out
	}
	inc := pick(incoming, maxTags)
	old := pick(existing, maxTags-len(inc))
	return append(old, inc...)
}

// SystemTimezone is the operator's zone name: KARMAX_TIMEZONE, then TZ, then the
// host's. Empty when none can be read, which the server takes as UTC.
func SystemTimezone() string {
	for _, k := range []string{"KARMAX_TIMEZONE", "TZ"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			if _, err := time.LoadLocation(v); err == nil {
				return v
			}
		}
	}
	if n := time.Local.String(); n != "" && n != "Local" {
		return n
	}
	if b, err := os.ReadFile("/etc/timezone"); err == nil {
		if v := strings.TrimSpace(string(b)); v != "" {
			return v
		}
	}
	if p, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if i := strings.Index(p, "zoneinfo/"); i >= 0 {
			return p[i+len("zoneinfo/"):]
		}
	}
	return ""
}

// OperatorLocation is SystemTimezone as a *time.Location, UTC when unknown.
func OperatorLocation() *time.Location {
	if name := SystemTimezone(); name != "" {
		if l, err := time.LoadLocation(name); err == nil {
			return l
		}
	}
	return time.UTC
}
