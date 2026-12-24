package gchat

import (
	"context"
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

func (p fakeChatAPI) Event(t *testing.T, it commstest.Item) (sources.Event, bool) {
	t.Helper()
	w := New(Config{}, nil, nil, sources.Seen{})
	sp, m := p.message(it)
	return w.event(it.Account, suiteMe, sp, m, Person{Name: it.Sender}), true
}

// Poll runs one tick of the watcher over a space that holds the item, with
// the suite's seen list and publish.
func (p fakeChatAPI) Poll(t *testing.T, seen sources.Seen, it commstest.Item, publish func(sources.Event) error) error {
	t.Helper()
	sp, m := p.message(it)
	m.Created = t0.Add(time.Minute)
	sp.LastActive = m.Created
	api := newFake()
	api.me = suiteMe
	api.spaces = []Space{sp}
	api.msgs[sp.Name] = []Message{m}
	api.people[m.Sender] = Person{Name: it.Sender}
	store := memStore{it.Account: State{FirstSeen: t0, Me: suiteMe, Cursors: map[string]time.Time{sp.Name: t0}}}
	w := New(Config{}, api, store, seen)
	w.now = func() time.Time { return m.Created }
	_, err := w.Tick(context.Background(), it.Account, publish)
	return err
}

var suiteMe = Me{User: "users/me", Name: "Me"}

// message is the item as the Chat API lists it, in its space.
func (fakeChatAPI) message(it commstest.Item) (Space, Message) {
	me := suiteMe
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
	if it.FromUs {
		m.Sender = me.User
	}
	return sp, m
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
		comms.CapNoSelfTurn:      comms.Supported(),
		comms.CapFullInbox:       comms.Unsupported(sources.NoInbox),
	}, sources.ReadOnly))
}
