package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/identity"
	"go.uber.org/zap"
)

const (
	opNumber        = "15550001111@s.whatsapp.net"
	colleagueNumber = "15550002222@s.whatsapp.net"
	secondColleague = "15550003333@s.whatsapp.net"
	listedGroup     = "120363000000000001@g.us"
	otherGroup      = "120363000000000002@g.us"
)

// listedGroupAgent is an agent whose operator listed a group among their
// chats, with KARMAX_PEOPLE as mode.
func listedGroupAgent(t *testing.T, mode identity.Mode) *Agent {
	t.Helper()
	a := replyTestAgent(t)
	a.SetOperatorChats([]string{opNumber, listedGroup})
	p, err := identity.NewPeople(mode, identity.New("", []string{opNumber}), a.store, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	a.SetPeople(p)
	return a
}

// inGroup is a WhatsApp group message to KARMAX, as the channel puts it on
// the bus.
func inGroup(group, sender, text string) bus.Event {
	return bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_type": "whatsapp", "karmax_channel_id": "wa",
		"channel_id": group, "is_group": true, "audience": "group", "addressed_to_us": true,
		"sender_id": identity.Bare(sender), "sender_jid": sender, "content": text})
}

// While KARMAX_PEOPLE leaves it to the chat, whoever writes in a listed group
// is taken for the operator, as before. On, only the operator is.
func TestAColleaguesMessageInAListedGroupIsTheirOwn(t *testing.T) {
	for mode, byChat := range map[identity.Mode]bool{identity.ModeOff: true, identity.ModeOn: false} {
		a := listedGroupAgent(t, mode)
		if got := a.isOperatorMessage(inGroup(listedGroup, colleagueNumber, "hi")); got != byChat {
			t.Errorf("%v: a colleague's is the operator's: %v", mode, got)
		}
		if !a.isOperatorMessage(inGroup(listedGroup, opNumber, "hi")) {
			t.Errorf("%v: the operator's own is not", mode)
		}
		if a.isOperatorMessage(inGroup(otherGroup, colleagueNumber, "hi")) || a.isOperatorMessage(inGroup(otherGroup, opNumber, "hi")) {
			t.Errorf("%v: one in a chat that is not the operator's is", mode)
		}
		if a.isOperatorMessage(unverified(inGroup(listedGroup, opNumber, "hi"))) {
			t.Errorf("%v: one nobody vouches for is", mode)
		}
	}
}

func TestAColleaguesMessageInAListedGroupIsLeftToLoops(t *testing.T) {
	for mode, byChat := range map[identity.Mode]bool{identity.ModeOff: true, identity.ModeOn: false} {
		a := listedGroupAgent(t, mode)
		recordSends(a)
		if got := a.leftToLoops(inGroup(listedGroup, colleagueNumber, "hi")); got == byChat {
			t.Errorf("%v: a colleague's is left to loops: %v", mode, got)
		}
		if a.leftToLoops(inGroup(listedGroup, opNumber, "hi")) {
			t.Errorf("%v: the operator's own is left to loops", mode)
		}
	}
}

// A turn has the rights of all its events, so nobody shares one with the
// operator, and in the operator's chat nobody shares one at all.
func TestNobodySharesATurnInAListedGroup(t *testing.T) {
	for _, mode := range []identity.Mode{identity.ModeOff, identity.ModeOn} {
		a := listedGroupAgent(t, mode)
		seen := map[string]string{}
		for name, e := range map[string]bus.Event{
			"the operator":       inGroup(listedGroup, opNumber, "hi"),
			"a colleague":        inGroup(listedGroup, colleagueNumber, "hi"),
			"another":            inGroup(listedGroup, secondColleague, "hi"),
			"claims to be them":  unverified(inGroup(listedGroup, opNumber, "hi")),
			"elsewhere, theirs":  inGroup(otherGroup, opNumber, "hi"),
			"elsewhere, another": inGroup(otherGroup, colleagueNumber, "hi"),
		} {
			party := a.partyOf(e)
			if with, ok := seen[party]; ok && (mode == identity.ModeOn || !strings.HasPrefix(name, "elsewhere")) {
				t.Errorf("%v: %s shares a turn with %s", mode, name, with)
			}
			seen[party] = name
		}
		if a.partyOf(inGroup(listedGroup, opNumber, "one")) != a.partyOf(inGroup(listedGroup, opNumber, "two")) {
			t.Errorf("%v: the operator's own messages do not share a turn", mode)
		}
	}
}

// The operator reads their own conversation, so its turns are not reported. A
// colleague's are, in a listed group too, once the sender decides.
func TestAColleaguesTurnInAListedGroupIsReported(t *testing.T) {
	for mode, byChat := range map[identity.Mode]bool{identity.ModeOff: true, identity.ModeOn: false} {
		for sender, quiet := range map[string]bool{colleagueNumber: byChat, opNumber: true} {
			a := listedGroupAgent(t, mode)
			var told []string
			a.SetOperatorReport(func(text string) error { told = append(told, text); return nil })
			since := time.Now().Add(-time.Minute)
			outbound(t, a, "s1", "Dana Example", "", "Looking at it now")
			a.deliverReport(turnInput{events: []bus.Event{inGroup(listedGroup, sender, "tell Dana"), inGroup(listedGroup, sender, "now")}},
				inGroup(listedGroup, sender, "now"), since, "")
			if (len(told) == 0) != quiet {
				t.Errorf("%v, %s: told %q", mode, sender, told)
			}
		}
	}
}
