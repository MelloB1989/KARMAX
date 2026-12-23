package gchat

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"github.com/MelloB1989/karmax/internal/sources"
)

// fakeChatAPI turns an item into the space and message the Chat API lists.
type fakeChatAPI struct{}

func (p fakeChatAPI) Deliver(t *testing.T, it commstest.Item) (comms.InboundMessage, bool) {
	t.Helper()
	e, _ := p.Event(t, it)
	return comms.InboundFromEvent(e.BusEvent("agent"))
}

func (fakeChatAPI) Event(t *testing.T, it commstest.Item) (sources.Event, bool) {
	t.Helper()
	w := New(Config{}, nil, nil, sources.Seen{})
	me := Me{User: "users/me", Name: "Me"}
	sp := Space{Name: "spaces/" + it.Chat}
	switch it.Audience {
	case comms.AudienceDM:
		sp.Type = "DIRECT_MESSAGE"
	case comms.AudienceGroup:
		sp.Type = "SPACE"
	}
	m := Message{Name: sp.Name + "/messages/" + it.ID, Space: sp.Name, Text: it.Text, Sender: "users/" + it.Sender,
		SenderType: "HUMAN", Created: time.Unix(1, 0), Mentions: []string{}}
	if it.Mention {
		m.Mentions = []string{me.User}
	}
	if it.Thread != "" {
		m.Thread = sp.Name + "/threads/" + it.Thread
	}
	return w.event(it.Account, me, sp, m, Person{Name: it.Sender}), true
}

func TestGoogleChatSourceConforms(t *testing.T) {
	commstest.Run(t, fakeChatAPI{}, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Supported(),
		comms.CapAudience:        comms.Supported(),
		comms.CapUnknownAudience: comms.Supported(),
		comms.CapRedelivery:      comms.Supported(),
		comms.CapAttachments:     comms.Supported(),
		comms.CapDurableAck:      comms.Supported(),
		comms.CapOrdering:        comms.Supported(),
		comms.CapNoSelfTurn:      comms.Unsupported("the own-message filter is in the poll, which the suite cannot drive yet"),
		comms.CapFullInbox:       comms.Unsupported(sources.NoInbox),
	}, commstest.NotChecked))
}
