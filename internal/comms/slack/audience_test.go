package slack

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/slack-go/slack/slackevents"
)

// Every Slack message says who can read its conversation and whether it
// speaks to KARMAX: a direct message or a mention does.
func TestASlackMessageSaysItsAudienceAndWhetherItSpeaksToUs(t *testing.T) {
	cases := []struct {
		name, channelType, text string
		audience                comms.Audience
		addressed               bool
	}{
		{"dm", "im", "hi", comms.AudienceDM, true},
		{"group dm", "mpim", "hi all", comms.AudienceGroup, false},
		{"channel", "channel", "hi all", comms.AudiencePublic, false},
		{"channel mention", "channel", "<@UBOT> status?", comms.AudiencePublic, true},
		{"unsaid", "", "hi", comms.AudienceUnknown, false},
	}
	for _, tc := range cases {
		c := newTestChannel(map[string]string{"U1": "maya"})
		c.handleEvent(context.Background(), slackevents.EventsAPIEvent{
			Type: slackevents.CallbackEvent,
			InnerEvent: slackevents.EventsAPIInnerEvent{Data: &slackevents.MessageEvent{
				User: "U1", Text: tc.text, Channel: "C1", ChannelType: tc.channelType, TimeStamp: "1717171700.000100",
			}},
		})
		select {
		case msg := <-c.IncomingMessages():
			if msg.Audience != tc.audience || msg.AddressedToUs != tc.addressed {
				t.Errorf("%s: audience %q addressed %v, want %q %v", tc.name, msg.Audience, msg.AddressedToUs, tc.audience, tc.addressed)
			}
		default:
			t.Fatalf("%s: not routed", tc.name)
		}
	}
}

// An app mention speaks to KARMAX.
func TestAnAppMentionSpeaksToUs(t *testing.T) {
	c := newTestChannel(map[string]string{"U2": "sam"})
	c.handleEvent(context.Background(), slackevents.EventsAPIEvent{
		Type: slackevents.CallbackEvent,
		InnerEvent: slackevents.EventsAPIInnerEvent{Data: &slackevents.AppMentionEvent{
			User: "U2", Text: "<@UBOT> status?", Channel: "C9", TimeStamp: "1717171718.000100",
		}},
	})
	msg := <-c.IncomingMessages()
	if !msg.AddressedToUs || msg.Audience != comms.AudienceUnknown {
		t.Fatalf("audience %q addressed %v", msg.Audience, msg.AddressedToUs)
	}
}
