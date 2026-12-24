package gmail

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"github.com/MelloB1989/karmax/internal/sources"
)

// fakeMailbox turns an item into the mail the Gmail API returns: a direct
// message is to the account alone, a group mail to someone else, a mention
// adds the account, and a mail with no recipients says nothing.
type fakeMailbox struct{}

func (p fakeMailbox) Deliver(t *testing.T, it commstest.Item) (comms.InboundMessage, bool) {
	t.Helper()
	e, _ := p.Event(t, it)
	return comms.InboundFromEvent(e.BusEvent("agent"))
}

func (p fakeMailbox) Event(t *testing.T, it commstest.Item) (sources.Event, bool) {
	t.Helper()
	me, m := p.mail(it)
	w := New(Config{}, nil, nil, sources.Seen{})
	return w.event(me, map[string]bool{me: true}, m, it.Thread != ""), true
}

// Poll runs the watcher's own handling of one mail it listed, with its seen
// list and publish.
func (p fakeMailbox) Poll(t *testing.T, seen sources.Seen, it commstest.Item, publish func(sources.Event) error) error {
	me, m := p.mail(it)
	m.ThreadID = m.ID // a thread's first mail: nothing to read about the thread
	w := New(Config{}, nil, nil, seen)
	res := Result{Skipped: map[string]int{}}
	return w.consider(context.Background(), me, State{}, map[string]bool{me: true}, m, &res, publish)
}

// mail is the item as the Gmail API lists it, and the account's address.
func (fakeMailbox) mail(it commstest.Item) (string, Message) {
	me := it.Account + "@example.com"
	from := it.Sender + "@example.com"
	if it.FromUs {
		from = me
	}
	h := []Header{{Name: "From", Value: from}, {Name: "Subject", Value: it.Text}}
	switch {
	case it.Audience == comms.AudienceDM:
		h = append(h, Header{Name: "To", Value: me})
	case it.Audience == comms.AudienceGroup && it.Mention:
		h = append(h, Header{Name: "To", Value: me + ", other@example.com"})
	case it.Audience == comms.AudienceGroup:
		h = append(h, Header{Name: "To", Value: "other@example.com"})
	}
	thread := it.Chat
	if it.Thread != "" {
		thread = it.Thread
	}
	m := Message{ID: it.ID, ThreadID: thread, Snippet: it.Text, At: time.Unix(1, 0), Headers: h, Labels: []string{"INBOX", "UNREAD"}}
	if it.File != "" {
		m.Attachments = []string{it.File}
	}
	return me, m
}

func TestGmailSourceConforms(t *testing.T) {
	commstest.Run(t, fakeMailbox{}, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Supported(),
		comms.CapAudience:        comms.Supported(),
		comms.CapUnknownAudience: comms.Supported(),
		comms.CapRedelivery:      comms.Supported(),
		comms.CapAttachments:     comms.Supported(),
		comms.CapDurableAck:      comms.Supported(),
		comms.CapOrdering:        comms.Supported(),
		comms.CapNoSelfTurn:      comms.Supported(),
		comms.CapFullInbox:       comms.Unsupported(sources.NoInbox),
		comms.CapRevisions:       comms.Unsupported("the cursor is by creation time, so an edit or withdrawal is never seen"),
	}, sources.ReadOnly))
}
