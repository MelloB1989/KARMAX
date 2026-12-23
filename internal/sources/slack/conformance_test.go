package slack

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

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

func (fakeHistory) Event(t *testing.T, it commstest.Item) (sources.Event, bool) {
	t.Helper()
	s := New(Config{}, newKV(), func(sources.Event) error { return nil })
	tm := &team{id: "T1", name: it.Account, account: it.Account, self: "USELF",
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
	m := message{Type: "message", User: user, Text: text, TS: "1." + it.ID, ThreadTS: it.Thread}
	if it.File != "" {
		m.Subtype = "file_share"
		if err := json.Unmarshal([]byte(`{"files":[{"name":`+strconv.Quote(it.File)+`}]}`), &m); err != nil {
			t.Fatal(err)
		}
	}
	return s.event(context.Background(), tm, c, m)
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
	}, commstest.NotChecked))
}
