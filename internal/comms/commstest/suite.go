package commstest

import (
	"strings"
	"testing"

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

// An edit and a deletion reach KARMAX as revisions naming the original.
func checkRevisions(t *testing.T, h Harness) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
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
