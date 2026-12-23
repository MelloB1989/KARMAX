package slack

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"github.com/slack-go/slack/slackevents"
	"go.uber.org/zap"
)

// fakeSocket turns an item into the event Slack's socket delivers.
type fakeSocket struct{}

func (p fakeSocket) Deliver(t *testing.T, it commstest.Item) (comms.InboundMessage, bool) {
	t.Helper()
	c, m, ok := p.route(t, it)
	if !ok {
		return comms.InboundMessage{}, false
	}
	return comms.Envelope(c, m), true
}

func (p fakeSocket) Message(t *testing.T, it commstest.Item) (comms.Message, bool) {
	t.Helper()
	_, m, ok := p.route(t, it)
	return m, ok
}

// route hands the item to the channel as the socket would and returns what
// reached the inbox.
func (fakeSocket) route(t *testing.T, it commstest.Item) (*Channel, comms.Message, bool) {
	t.Helper()
	c := New(it.Account, "xapp-x", "xoxb-x", zap.NewNop())
	c.botID = "UBOT"
	c.names[it.Sender] = it.Sender
	typ := map[comms.Audience]string{comms.AudienceDM: "im", comms.AudienceGroup: "mpim", comms.AudiencePublic: "channel"}[it.Audience]
	text, user := it.Text, it.Sender
	if it.FromUs {
		user = "UBOT"
	}
	if it.Mention {
		text = "<@UBOT> " + text
	}
	c.handleEvent(context.Background(), slackevents.EventsAPIEvent{
		Type: slackevents.CallbackEvent,
		InnerEvent: slackevents.EventsAPIInnerEvent{Data: &slackevents.MessageEvent{
			User: user, Text: text, Channel: it.Chat, ChannelType: typ, TimeStamp: it.ID, ThreadTimeStamp: it.Thread,
		}},
	})
	select {
	case m := <-c.IncomingMessages():
		return c, m, true
	default:
		return c, comms.Message{}, false
	}
}

func TestSlackAppConforms(t *testing.T) {
	commstest.Run(t, fakeSocket{}, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Supported(),
		comms.CapAudience:        comms.Supported(),
		comms.CapUnknownAudience: comms.Supported(),
		comms.CapFullInbox:       comms.Unsupported("a full inbox drops the message after the socket acknowledged it"),
		comms.CapRedelivery:      comms.Supported(),
		comms.CapDurableAck:      comms.Unsupported("the socket acknowledges an event before it is stored"),
		comms.CapOrdering:        comms.Supported(),
		comms.CapNoSelfTurn:      comms.Supported(),
		comms.CapAttachments:     comms.Unsupported("a file without text is dropped"),
		comms.CapRevisions:       comms.Unsupported("edits and deletions are ignored"),
	}, commstest.NotChecked))
}
