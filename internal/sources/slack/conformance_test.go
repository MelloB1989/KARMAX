package slack

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"github.com/MelloB1989/karmax/internal/sources"
)

// fakeHistory turns an item into a message conversations.history returns.
type fakeHistory struct{}

func (p fakeHistory) Deliver(t *testing.T, it commstest.Item) (comms.InboundMessage, bool) {
	t.Helper()
	e, ok := p.Event(t, it)
	if !ok {
		return comms.InboundMessage{}, false
	}
	return comms.InboundFromEvent(e.BusEvent("agent"))
}

func (p fakeHistory) Event(t *testing.T, it commstest.Item) (sources.Event, bool) {
	t.Helper()
	s := New(Config{}, newKV(), func(sources.Event) error { return nil })
	tm, c, m := p.message(t, it)
	return s.event(context.Background(), tm, c, m)
}

// Poll reads the item's conversation as the source does, from a fake Slack
// whose history holds the item, with the suite's seen list and publish.
func (p fakeHistory) Poll(t *testing.T, seen sources.Seen, it commstest.Item, publish func(sources.Event) error) error {
	t.Helper()
	tm, c, m := p.message(t, it)
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var listed map[string]any
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	f := newFakeSlack(t)
	f.workspace(tm.token, &fakeWorkspace{history: map[string][]map[string]any{c.id: {listed}}})
	s := New(Config{Lookback: 2 * time.Second}, newKV(), publish)
	s.API = f.srv.URL
	s.Now = func() time.Time { return time.Unix(3, 0) }
	s.seen = seen
	return s.readConv(context.Background(), tm, c, &Result{})
}

// message is the item as conversations.history lists it, in its workspace
// and conversation.
func (fakeHistory) message(t *testing.T, it commstest.Item) (*team, *conv, message) {
	t.Helper()
	tm := &team{id: "T1", name: it.Account, account: it.Account, self: "USELF", token: "xoxp-suite",
		names: map[string]string{it.Sender: it.Sender}}
	c := &conv{id: it.Chat, name: it.Chat, kind: "channel"}
	switch it.Audience {
	case comms.AudienceDM:
		c.kind, c.other = "dm", it.Sender
	case comms.AudienceGroup:
		c.kind = "group_dm"
	}
	text, user := it.Text, it.Sender
	if it.FromUs {
		user = "USELF"
	}
	if it.Mention {
		text = "<@USELF> " + text
	}
	m := message{Type: "message", User: user, Text: text, TS: "2." + it.ID, ThreadTS: it.Thread}
	if it.File != "" {
		m.Subtype = "file_share"
		if err := json.Unmarshal([]byte(`{"files":[{"name":`+strconv.Quote(it.File)+`}]}`), &m); err != nil {
			t.Fatal(err)
		}
	}
	return tm, c, m
}

func TestSlackSourceConforms(t *testing.T) {
	commstest.Run(t, fakeHistory{}, commstest.Gaps(map[comms.Capability]comms.Support{
		comms.CapAccounts:        comms.Supported(),
		comms.CapAudience:        comms.Supported(),
		comms.CapUnknownAudience: comms.Supported(),
		comms.CapRevisions:       comms.Unsupported("edits and deletions are skipped"),
		comms.CapAttachments:     comms.Supported(),
		comms.CapRedelivery:      comms.Supported(),
		comms.CapDurableAck:      comms.Supported(),
		comms.CapOrdering:        comms.Supported(),
		comms.CapNoSelfTurn:      comms.Supported(),
		comms.CapFullInbox:       comms.Unsupported(sources.NoInbox),
	}, sources.ReadOnly))
}
