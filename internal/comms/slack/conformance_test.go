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

func (fakeSocket) Deliver(t *testing.T, it commstest.Item) (comms.InboundMessage, bool) {
	t.Helper()
	c := New(it.Account, "xapp-x", "xoxb-x", zap.NewNop())
	c.botID = "UBOT"
	c.names[it.Sender] = it.Sender
	typ := map[comms.Audience]string{comms.AudienceDM: "im", comms.AudienceGroup: "mpim", comms.AudiencePublic: "channel"}[it.Audience]
	text := it.Text
	if it.Mention {
		text = "<@UBOT> " + text
	}
	c.handleEvent(context.Background(), slackevents.EventsAPIEvent{
		Type: slackevents.CallbackEvent,
		InnerEvent: slackevents.EventsAPIInnerEvent{Data: &slackevents.MessageEvent{
			User: it.Sender, Text: text, Channel: it.Chat, ChannelType: typ, TimeStamp: it.ID, ThreadTimeStamp: it.Thread,
		}},
	})
	select {
	case m := <-c.IncomingMessages():
		return comms.Envelope(c, m), true
	default:
		return comms.InboundMessage{}, false
	}
}

func TestSlackAppConforms(t *testing.T) {
	commstest.Run(t, fakeSocket{}, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Supported(),
		comms.CapAudience:        comms.Supported(),
		comms.CapUnknownAudience: comms.Supported(),
		comms.CapFullInbox:       comms.Unsupported("a full inbox drops the message after the socket acknowledged it"),
		comms.CapAttachments:     comms.Unsupported("a file without text is dropped"),
		comms.CapRevisions:       comms.Unsupported("edits and deletions are ignored"),
	}, commstest.NotChecked))
}
