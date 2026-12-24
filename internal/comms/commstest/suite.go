package commstest

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
)

// Item is one inbound item a fake provider hands to the channel under test,
// in provider-neutral words. The harness turns it into what its provider
// sends.
type Item struct {
	Account string // the KARMAX account (channel or source login) that receives it
	Chat    string // the provider's chat, space, thread root or repository
	ID      string // the provider's id for the item
	Thread  string // the thread it replies in; empty when none
	Sender  string
	Text    string
	// Audience is what the provider says about who can read the chat; empty
	// when it says nothing.
	Audience comms.Audience
	// Mention is true when the item mentions the account.
	Mention bool
	// FromUs is true when the account itself wrote the item.
	FromUs bool
	// File names a file the item carries; with no Text, the item is the
	// file alone.
	File string
	// Edits or Deletes names, by provider id, an earlier item this one edits
	// or deletes.
	Edits, Deletes string
	// ReplyToUs is true when the item replies to a message KARMAX sent.
	ReplyToUs bool
}

// Harness drives one channel through a fake of its provider.
type Harness interface {
	// Deliver hands it to the channel and returns the envelope the channel
	// produced for it; ok is false when the channel did not pass it on.
	Deliver(t *testing.T, it Item) (in comms.InboundMessage, ok bool)
}

// NoThreads is a harness whose provider has no threads; NoThreads says why,
// and the thread-reply part of the audience check is left out.
type NoThreads interface {
	NoThreads() string
}

// Run checks a channel against every capability. A capability the channel
// declares unsupported is skipped with its reason; one it neither supports
// nor explains fails, so a gap is never silent.
func Run(t *testing.T, h Harness, caps map[comms.Capability]comms.Support) {
	t.Helper()
	for _, c := range comms.AllCapabilities() {
		t.Run(string(c), func(t *testing.T) {
			s, declared := caps[c]
			switch {
			case !declared:
				t.Fatalf("capability %s is neither supported nor declared a gap", c)
			case !s.Yes && s.Reason == "":
				t.Fatalf("gap %s is declared without a reason", c)
			case !s.Yes:
				t.Skipf("declared gap: %s", s.Reason)
			}
			check, ok := checks[c]
			if !ok {
				t.Fatalf("capability %s is declared supported, but the suite cannot check it yet; declare it a gap", c)
			}
			check(t, h)
		})
	}
}

var checks = map[comms.Capability]func(*testing.T, Harness){
	comms.CapAccounts:        checkAccounts,
	comms.CapAudience:        checkAudience,
	comms.CapUnknownAudience: checkUnknownAudience,
	comms.CapRedelivery:      checkRedelivery,
	comms.CapDurableAck:      checkDurableAck,
	comms.CapOrdering:        checkOrdering,
	comms.CapNoSelfTurn:      checkNoSelfTurn,
	comms.CapFullInbox:       checkFullInbox,
	comms.CapTypedSend:       checkTypedSend,
	comms.CapSendRecorded:    checkSendRecorded,
	comms.CapThreadReply:     checkThreadReply,
	comms.CapAttachments:     checkAttachments,
	comms.CapRevisions:       checkRevisions,
}

// An edit and a deletion reach KARMAX as revisions naming the original, and
// are published so; with the switch off, they are not passed on.
func checkRevisions(t *testing.T, h Harness) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "0")
	if in, ok := h.Deliver(t, Item{Account: "acct-a", Chat: "chat-1", ID: "100.9", Sender: "p1", Text: "meet at 5",
		Audience: comms.AudienceDM, Edits: "100.1"}); ok {
		t.Errorf("an edit was passed on with revisions off: %+v", in)
	}
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	defer checkRevisionPublished(t, h)
	orig := deliver(t, h, Item{Account: "acct-a", Chat: "chat-1", ID: "100.1", Sender: "p1", Text: "meet at 3",
		Audience: comms.AudienceDM})
	edited := deliver(t, h, Item{Account: "acct-a", Chat: "chat-1", ID: "100.2", Sender: "p1", Text: "meet at 4",
		Audience: comms.AudienceDM, Edits: "100.1"})
	if edited.Revision.Kind != comms.RevisionEdited || edited.Revision.Of != orig.ID || edited.ID == orig.ID {
		t.Errorf("edit: %+v (id %s), want edited of %s under an id of its own", edited.Revision, edited.ID, orig.ID)
	}
	deleted := deliver(t, h, Item{Account: "acct-a", Chat: "chat-1", ID: "100.3", Sender: "p1", Text: "meet at 4",
		Audience: comms.AudienceDM, Deletes: "100.1"})
	if deleted.Revision.Kind != comms.RevisionDeleted || deleted.Revision.Of != orig.ID || deleted.ID == orig.ID {
		t.Errorf("deletion: %+v (id %s), want deleted of %s under an id of its own", deleted.Revision, deleted.ID, orig.ID)
	}
	if orig.Revision.Kind != comms.RevisionNew {
		t.Errorf("original: %+v, want new", orig.Revision)
	}
}

// A file sent without text still reaches KARMAX as an entry that says so.
func checkAttachments(t *testing.T, h Harness) {
	in, ok := h.Deliver(t, Item{Account: "acct-a", Chat: "chat-1", ID: "f1", Sender: "p1", File: "report.pdf",
		Audience: comms.AudienceDM})
	if !ok {
		t.Fatal("a file without text was dropped")
	}
	if strings.TrimSpace(in.Text) == "" && len(in.Attachments) == 0 {
		t.Fatalf("a file without text became an empty entry: %+v", in)
	}
}

func deliver(t *testing.T, h Harness, it Item) comms.InboundMessage {
	t.Helper()
	in, ok := h.Deliver(t, it)
	if !ok {
		t.Fatalf("item %+v was not passed on", it)
	}
	return in
}

// Two accounts in one chat stay two conversations, each on its own account.
func checkAccounts(t *testing.T, h Harness) {
	defer checkTokens(t, h)
	it := Item{Account: "acct-a", Chat: "chat-1", ID: "m-acct-1", Sender: "person-1", Text: "hello",
		Audience: comms.AudienceGroup}
	a := deliver(t, h, it)
	it.Account = "acct-b"
	b := deliver(t, h, it)
	if !a.Conversation.Valid() || !b.Conversation.Valid() {
		t.Fatalf("no conversation: %+v / %+v", a.Conversation, b.Conversation)
	}
	if a.Conversation.Key() == b.Conversation.Key() {
		t.Fatalf("two accounts share conversation %q", a.Conversation.Key())
	}
	if a.Account == "" || a.Account == b.Account {
		t.Fatalf("accounts %q and %q, want two distinct", a.Account, b.Account)
	}
}

// A DM, a group message, a mention and a thread reply are each reported.
func checkAudience(t *testing.T, h Harness) {
	dm := deliver(t, h, Item{Account: "acct-a", Chat: "chat-dm", ID: "m-dm", Sender: "person-1", Text: "hi",
		Audience: comms.AudienceDM})
	if dm.Audience != comms.AudienceDM || !dm.AddressedToUs {
		t.Errorf("DM: audience %q addressed %v, want dm, true", dm.Audience, dm.AddressedToUs)
	}
	group := deliver(t, h, Item{Account: "acct-a", Chat: "chat-g", ID: "m-g", Sender: "person-1", Text: "hi all",
		Audience: comms.AudienceGroup})
	if group.Audience != comms.AudienceGroup || group.AddressedToUs {
		t.Errorf("group: audience %q addressed %v, want group, false", group.Audience, group.AddressedToUs)
	}
	mention := deliver(t, h, Item{Account: "acct-a", Chat: "chat-g", ID: "m-m", Sender: "person-1", Text: "hi",
		Audience: comms.AudienceGroup, Mention: true})
	if mention.Audience != comms.AudienceGroup || !mention.AddressedToUs {
		t.Errorf("mention: audience %q addressed %v, want group, true", mention.Audience, mention.AddressedToUs)
	}
	its := []Item{
		{Account: "acct-a", Chat: "chat-dm", ID: "m-dm", Sender: "person-1", Text: "hi", Audience: comms.AudienceDM},
		{Account: "acct-a", Chat: "chat-g", ID: "m-g", Sender: "person-1", Text: "hi all", Audience: comms.AudienceGroup},
		{Account: "acct-a", Chat: "chat-g", ID: "m-m", Sender: "person-1", Text: "hi", Audience: comms.AudienceGroup, Mention: true},
	}
	if _, ok := h.(RepliesToUs); ok {
		r := Item{Account: "acct-a", Chat: "chat-g", ID: "m-q", Sender: "person-1", Text: "yes", Audience: comms.AudienceGroup,
			ReplyToUs: true}
		if in := deliver(t, h, r); !in.AddressedToUs {
			t.Errorf("a group reply to KARMAX's message: not addressed to us: %+v", in)
		}
		its = append(its, r)
	}
	defer checkPublishedAudience(t, h, its)
	if nt, ok := h.(NoThreads); ok {
		t.Logf("thread reply not checked: %s", nt.NoThreads())
		return
	}
	reply := deliver(t, h, Item{Account: "acct-a", Chat: "chat-g", ID: "m-r", Thread: "thread-1", Sender: "person-1",
		Text: "yes", Audience: comms.AudienceGroup})
	if reply.Thread == "" {
		t.Errorf("thread reply: thread lost: %+v", reply)
	}
	if !reply.Conversation.Valid() {
		t.Errorf("thread reply: no conversation")
	}
}

// A chat the provider does not describe is unknown, never a DM.
func checkUnknownAudience(t *testing.T, h Harness) {
	in := deliver(t, h, Item{Account: "acct-a", Chat: "chat-u", ID: "m-u", Sender: "person-1", Text: "hi"})
	if in.Audience != comms.AudienceUnknown {
		t.Fatalf("audience %q, want unknown", in.Audience)
	}
}

// checkRevisionPublished runs an edit through the manager: the event says it
// is an edit, and of which message.
func checkRevisionPublished(t *testing.T, h Harness) {
	c, ok := h.(ChatPipe)
	if !ok {
		return
	}
	// The message first, then its author's edit.
	orig := chatMessage(t, c, Item{Account: "acct-a", Chat: "chat-1", ID: "200.1", Sender: "p1", Text: "meet at 3",
		Audience: comms.AudienceDM})
	m := chatMessage(t, c, Item{Account: "acct-a", Chat: "chat-1", ID: "200.2", Sender: "p1", Text: "meet at 4",
		Audience: comms.AudienceDM, Edits: "200.1"})
	r := newRig(t)
	r.startChat()
	for _, msg := range []comms.Message{orig, m} {
		if err := r.push(msg); err != nil {
			t.Fatal(err)
		}
	}
	evs := r.events(comms.EventCommsMessage)
	if len(evs) == 2 {
		evs = evs[1:]
	}
	if len(evs) != 1 || evs[0].Payload[comms.PayloadRevision] != string(comms.RevisionEdited) ||
		evs[0].Payload[comms.PayloadRevisionOf] == "" {
		t.Fatalf("an edit was published without saying so: %+v", evs)
	}
	// The turn reads the text: it must say it is an edit, of which message.
	if text, _ := evs[0].Payload["content"].(string); !strings.Contains(text, "edited") ||
		!strings.Contains(text, evs[0].Payload[comms.PayloadRevisionOf].(string)) {
		t.Errorf("an edit's text does not say it is an edit of %v: %q", evs[0].Payload[comms.PayloadRevisionOf], text)
	}
	// A deletion runs no turn, and takes the text out of the history.
	orig = chatMessage(t, c, Item{Account: "acct-a", Chat: "chat-1", ID: "300.1", Sender: "p1", Text: "my pin is 1234",
		Audience: comms.AudienceDM})
	del := chatMessage(t, c, Item{Account: "acct-a", Chat: "chat-1", ID: "300.2", Sender: "p1",
		Audience: comms.AudienceDM, Deletes: "300.1"})
	for _, m := range []comms.Message{orig, del} {
		if err := r.push(m); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(r.events(comms.EventCommsMessage)); n != 3 {
		t.Errorf("%d messages published, want 3: a deletion runs no turn", n)
	}
	rows, err := r.st.ListChannelMessages(orig.ChannelID, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if strings.Contains(row.Content, "1234") {
			t.Errorf("a deleted message's text is still in the history: %+v", row)
		}
	}
}

// RepliesToUs is a harness whose provider says when a message replies to
// one of KARMAX's; such a reply speaks to KARMAX even in a group.
type RepliesToUs interface {
	RepliesToUs()
}

// checkPublishedAudience runs each item through the manager: what is
// published says the same conversation, audience and address as the adapter.
func checkPublishedAudience(t *testing.T, h Harness, its []Item) {
	c, ok := h.(ChatPipe)
	if !ok {
		return
	}
	r := newRig(t)
	r.startChat()
	for _, it := range its {
		want := deliver(t, h, it)
		m := chatMessage(t, c, it)
		if err := r.push(m); err != nil {
			t.Fatal(err)
		}
		var got comms.InboundMessage
		for _, e := range r.events(comms.EventCommsMessage) {
			if e.ID == comms.InboundEventID("suite", m.ID) {
				got, _ = comms.InboundFromEvent(bus.Event{ID: e.ID, Kind: bus.EventKind(e.Kind), Payload: e.Payload, Meta: e.Meta})
			}
		}
		if got.Audience != want.Audience || got.AddressedToUs != want.AddressedToUs || got.Thread != want.Thread ||
			got.Conversation.Valid() != want.Conversation.Valid() {
			t.Errorf("item %s published as %+v, the adapter said %+v", it.ID, got, want)
		}
	}
}

// TokenProbe is a harness whose adapter checks a token on each post. PostAs
// posts the item to a channel set up with configured (empty: none), carrying
// sent as its token.
type TokenProbe interface {
	PostAs(t *testing.T, it Item, configured, sent string) (accepted bool, m comms.Message)
}

// A post with the wrong token is refused; a post to a channel with no token
// names nobody known, and with tokens required is refused.
func checkTokens(t *testing.T, h Harness) {
	p, ok := h.(TokenProbe)
	if !ok {
		return
	}
	it := plain
	it.ID = "tok-1"
	if accepted, _ := p.PostAs(t, it, "tok", "wrong"); accepted {
		t.Error("a post with the wrong token was accepted")
	}
	if accepted, m := p.PostAs(t, it, "tok", "tok"); !accepted || m.SenderUnverified {
		t.Errorf("a post with the right token: accepted %v, unverified %v", accepted, m.SenderUnverified)
	}
	t.Setenv("KARMAX_COMMS_REQUIRE_TOKEN", "0")
	accepted, m := p.PostAs(t, it, "", "")
	if !accepted || !m.SenderUnverified {
		t.Fatalf("a post to a channel with no token: accepted %v, unverified %v", accepted, m.SenderUnverified)
	}
	if m.Metadata == nil {
		m.Metadata = map[string]any{}
	}
	m.Metadata["sender_is_operator"] = true // whatever an adapter claims
	r := newRig(t)
	r.startChat()
	if err := r.push(m); err != nil {
		t.Fatal(err)
	}
	for _, e := range r.events(comms.EventCommsMessage) {
		if e.Payload["sender_is_operator"] == true || e.Payload[comms.PayloadSenderUnverified] != true {
			t.Errorf("an unverified sender was published as %v", e.Payload)
		}
	}
	t.Setenv("KARMAX_COMMS_REQUIRE_TOKEN", "1")
	if accepted, _ := p.PostAs(t, it, "", ""); accepted {
		t.Error("tokens required: a post to a channel with no token was accepted")
	}
}
