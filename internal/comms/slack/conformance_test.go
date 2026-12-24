package slack

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
	"go.uber.org/zap"
)

// fakeSocket turns an item into the event Slack's socket delivers. full is
// the channel whose inbox the full-inbox check fills.
type fakeSocket struct{ full *Channel }

func (p *fakeSocket) Deliver(t *testing.T, it commstest.Item) (comms.InboundMessage, bool) {
	t.Helper()
	c, m, ok := p.route(t, it)
	if !ok {
		return comms.InboundMessage{}, false
	}
	return comms.Envelope(c, m), true
}

func (p *fakeSocket) Message(t *testing.T, it commstest.Item) (comms.Message, bool) {
	t.Helper()
	_, m, ok := p.route(t, it)
	return m, ok
}

func newSuiteChannel(account string) *Channel {
	c := New(account, "xapp-x", "xoxb-x", zap.NewNop())
	c.botID = "UBOT"
	return c
}

// socketEvent is the event the socket delivers for the item.
func socketEvent(c *Channel, it commstest.Item) slackevents.EventsAPIEvent {
	c.names[it.Sender] = it.Sender
	typ := map[comms.Audience]string{comms.AudienceDM: "im", comms.AudienceGroup: "mpim", comms.AudiencePublic: "channel"}[it.Audience]
	text, user := it.Text, it.Sender
	if it.FromUs {
		user = "UBOT"
	}
	if it.Mention {
		text = "<@UBOT> " + text
	}
	ev := &slackevents.MessageEvent{
		User: user, Text: text, Channel: it.Chat, ChannelType: typ, TimeStamp: it.ID, ThreadTimeStamp: it.Thread,
	}
	switch {
	case it.File != "":
		ev.SubType = "file_share"
		ev.Message = &slack.Msg{User: user, Text: text, Timestamp: it.ID,
			Files: []slack.File{{ID: "F1", Name: it.File, Mimetype: "application/octet-stream"}}}
	case it.Edits != "":
		ev = &slackevents.MessageEvent{SubType: "message_changed", Channel: it.Chat, ChannelType: typ, TimeStamp: it.ID,
			Message: &slack.Msg{User: user, Text: text, Timestamp: it.Edits}}
	case it.Deletes != "":
		ev = &slackevents.MessageEvent{SubType: "message_deleted", Channel: it.Chat, ChannelType: typ, TimeStamp: it.ID,
			DeletedTimeStamp: it.Deletes, PreviousMessage: &slack.Msg{User: user, Text: text, Timestamp: it.Deletes}}
	}
	return slackevents.EventsAPIEvent{Type: slackevents.CallbackEvent, InnerEvent: slackevents.EventsAPIInnerEvent{Data: ev}}
}

// route hands the item to the channel as the socket would and returns what
// reached the inbox.
func (*fakeSocket) route(t *testing.T, it commstest.Item) (*Channel, comms.Message, bool) {
	t.Helper()
	c := newSuiteChannel(it.Account)
	c.handleEvent(context.Background(), socketEvent(c, it))
	select {
	case m := <-c.IncomingMessages():
		return c, m, true
	default:
		return c, comms.Message{}, false
	}
}

func (p *fakeSocket) Fill(t *testing.T) func() {
	p.full = newSuiteChannel("acct-a")
	for len(p.full.inbox) < cap(p.full.inbox) {
		p.full.inbox <- comms.Message{ID: "filler"}
	}
	return func() {
		for len(p.full.inbox) > 0 {
			<-p.full.inbox
		}
	}
}

// Offer hands the item to the socket pump; accepted is an acknowledgement,
// given once the message is handled.
func (p *fakeSocket) Offer(t *testing.T, it commstest.Item) (bool, comms.Message) {
	acked := make(chan struct{}, 1)
	p.full.ackHook = func(socketmode.Request) { acked <- struct{}{} }
	wasFull := len(p.full.inbox) == cap(p.full.inbox)
	p.full.handleDurably(context.Background(), socketEvent(p.full, it), &socketmode.Request{EnvelopeID: "env-" + it.ID})
	if wasFull {
		select {
		case <-acked:
			return true, comms.Message{}
		default:
			return false, comms.Message{}
		}
	}
	m := <-p.full.inbox
	m.Done(nil)
	select {
	case <-acked:
		return true, m
	case <-time.After(time.Second):
		return false, m
	}
}

func TestSlackAppConforms(t *testing.T) {
	commstest.Run(t, &fakeSocket{}, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Supported(),
		comms.CapAudience:        comms.Supported(),
		comms.CapUnknownAudience: comms.Supported(),
		comms.CapFullInbox:       comms.Supported(),
		comms.CapAttachments:     comms.Supported(),
		comms.CapRevisions:       comms.Supported(),
		comms.CapRedelivery:      comms.Supported(),
		comms.CapDurableAck:      comms.Supported(),
		comms.CapOrdering:        comms.Supported(),
		comms.CapNoSelfTurn:      comms.Supported(),
		comms.CapSendRecorded:    comms.Supported(),
		comms.CapThreadReply:     comms.Supported(),
		comms.CapTypedSend:       comms.Supported(),
	}, commstest.NotChecked))
}

// With durable acknowledgement, an event is acknowledged only once its
// message is handled; a failure leaves it for Slack to deliver again.
func TestASocketEventIsAcknowledgedOnlyOnceHandled(t *testing.T) {
	c := newSuiteChannel("acct-a")
	it := commstest.Item{Account: "acct-a", Chat: "D1", ID: "1.1", Sender: "U1", Text: "hi", Audience: comms.AudienceDM}
	acks := 0
	c.ackHook = func(socketmode.Request) { acks++ }
	c.handleDurably(context.Background(), socketEvent(c, it), &socketmode.Request{EnvelopeID: "e1"})
	m := <-c.inbox
	if acks != 0 {
		t.Fatal("acknowledged before the message was handled")
	}
	m.Done(errFailed)
	if acks != 0 {
		t.Fatal("acknowledged a message that was not stored")
	}
	c.handleDurably(context.Background(), socketEvent(c, it), &socketmode.Request{EnvelopeID: "e1"})
	(<-c.inbox).Done(nil)
	if acks != 1 {
		t.Fatalf("%d acknowledgements after handling, want 1", acks)
	}
}

var errFailed = context.DeadlineExceeded

// Without KARMAX_COMMS_REVISIONS an edit is dropped, as before.
func TestAnEditIsDroppedUnlessRevisionsAreOn(t *testing.T) {
	c := newSuiteChannel("acct-a")
	it := commstest.Item{Account: "acct-a", Chat: "D1", ID: "2.2", Sender: "U1", Text: "fixed", Audience: comms.AudienceDM, Edits: "2.1"}
	c.handleEvent(context.Background(), socketEvent(c, it))
	if len(c.inbox) != 0 {
		t.Fatal("an edit was passed on with revisions off")
	}
}

// Post hands the item to the socket pump while handle answers for the
// manager; accepted is an acknowledgement to Slack.
func (*fakeSocket) Post(t *testing.T, it commstest.Item, handle func(comms.Message)) bool {
	c := newSuiteChannel(it.Account)
	acked := make(chan struct{}, 1)
	c.ackHook = func(socketmode.Request) { acked <- struct{}{} }
	go func() { handle(<-c.inbox) }()
	c.handleDurably(context.Background(), socketEvent(c, it), &socketmode.Request{EnvelopeID: "env-" + it.ID})
	select {
	case <-acked:
		return true
	case <-time.After(300 * time.Millisecond):
		return false
	}
}
