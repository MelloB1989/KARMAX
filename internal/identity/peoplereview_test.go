package identity

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
)

func handlesOf(t *testing.T, s *store.Store, id string) int {
	t.Helper()
	hs, err := s.PersonHandles(id)
	if err != nil {
		t.Fatal(err)
	}
	return len(hs)
}

// Whoever has a webhook channel's token chooses every id in a post.
func TestAnAddressPostedToAWebhookVouchesForNothing(t *testing.T) {
	s := testStore(t)
	op := person(t, s, "Ram", RoleOperator, store.PersonHandle{Channel: "email", ID: "ram@example.com"},
		store.PersonHandle{Channel: "gchat", ID: "ram@example.com"})
	p := peopleWith(ModeOn, s, opPhone)
	for _, id := range []string{"ram@example.com", "Ram <ram@example.com>"} {
		from := Sender{Channel: "webhook:googlechat", Account: "team", ID: id, Name: "Ram"}
		if err := p.Observe(from); err != nil {
			t.Fatal(err)
		}
		if p.IsOperator(from) {
			t.Errorf("%q posted to a webhook is the operator", id)
		}
	}
	if n := handlesOf(t, s, op.ID); n != 2 {
		t.Errorf("%d handles, want the 2 linked by hand", n)
	}
}

func TestShadowSavesNoLink(t *testing.T) {
	s := testStore(t)
	a := person(t, s, "Asha", RoleColleague, store.PersonHandle{Channel: "phone", ID: Bare(stranger)})
	if err := peopleWith(ModeShadow, s, opPhone).Observe(Sender{Channel: "whatsapp", ID: stranger}); err != nil {
		t.Fatal(err)
	}
	if n := handlesOf(t, s, a.ID); n != 1 {
		t.Errorf("shadow linked a handle: %d", n)
	}
	if open, err := s.ListPeopleProposals(); err != nil || len(open) != 1 {
		t.Errorf("not proposed either: %+v %v", open, err)
	}
}

func TestAGoogleChatHandleHoldsOnItsAccountOnly(t *testing.T) {
	s := testStore(t)
	h, err := NewHandle("gchat", "team", "users/100")
	if err != nil || h.Account != "team" {
		t.Fatalf("%+v %v", h, err)
	}
	person(t, s, "Ram", RoleOperator, h)
	p := peopleWith(ModeOn, s)
	if !p.IsOperator(Sender{Channel: "webhook:googlechat", Account: "team", ID: "users/100"}) {
		t.Error("not the operator on their own channel")
	}
	if p.IsOperator(Sender{Channel: "webhook:googlechat", Account: "other", ID: "users/100"}) {
		t.Error("another channel's token speaks for the operator")
	}
}

func TestANumberWrittenForPeopleIsTheSameNumber(t *testing.T) {
	for _, id := range []string{"+1 555 000 1111", "+1 (555) 000-1111", "1555-0001111", "1.555.000.1111"} {
		s := testStore(t)
		h, err := NewHandle("whatsapp", "", id)
		if err != nil {
			t.Errorf("%q: %v", id, err)
			continue
		}
		person(t, s, "Ram", RoleOperator, h)
		if !peopleWith(ModeOn, s).IsOperator(Sender{Channel: "whatsapp", ID: opPhone + "@s.whatsapp.net"}) {
			t.Errorf("%q (%+v) locks the operator out", id, h)
		}
	}
	if _, err := NewHandle("whatsapp", "", "15550001111-1600000000"); err == nil {
		t.Error("an old group id became a person")
	}
}

func TestAVerifiedCallIsWhoeverHasTheNumber(t *testing.T) {
	s := testStore(t)
	call := Sender{Channel: "phone", ID: "+" + opPhone}
	if !peopleWith(ModeOn, s, opPhone).IsOperator(call) {
		t.Error("the configured number, on the phone")
	}
	if peopleWith(ModeOn, s, opPhone+"@lid").IsOperator(call) {
		t.Error("a WhatsApp internal id was taken for a number")
	}
	call.Unverified = true
	if peopleWith(ModeOn, s, opPhone).IsOperator(call) {
		t.Error("an unverified caller id")
	}
	h, _ := NewHandle("whatsapp", "", opPhone)
	person(t, s, "Ram", RoleOperator, h)
	call.Unverified = false
	if !peopleWith(ModeOn, s).IsOperator(call) {
		t.Error("the number linked on WhatsApp, on the phone")
	}
}

func TestInAGroupOnlyWhatIsSaidToKarmaxIsACommand(t *testing.T) {
	p := peopleWith(ModeOn, testStore(t), opPhone, opGroup)
	evt := func(audience comms.Audience, addressed, unverified bool) bus.Event {
		return bus.NewEvent(bus.EventCommsMessage, "nexus", map[string]any{"channel_type": "whatsapp", "channel_id": opGroup,
			"sender_jid": opPhone + "@s.whatsapp.net", "audience": string(audience),
			comms.PayloadAddressedToUs: addressed, comms.PayloadSenderUnverified: unverified})
	}
	for _, c := range []struct {
		name string
		evt  bus.Event
		want bool
	}{
		{"chatter in a group", evt(comms.AudienceGroup, false, false), false},
		{"chatter in public", evt(comms.AudiencePublic, false, false), false},
		{"said to KARMAX in a group", evt(comms.AudienceGroup, true, false), true},
		{"a direct message", evt(comms.AudienceDM, false, false), true},
		{"said to KARMAX, unproven", evt(comms.AudienceGroup, true, true), false},
	} {
		// Twice: a replayed event gets the answer it had.
		for range 2 {
			if got := FromOperator(c.evt, true, p); got != c.want {
				t.Errorf("%s: %v, want %v", c.name, got, c.want)
			}
		}
		p.mode = ModeOff
		if got := FromOperator(c.evt, true, p); got == c.evt.Payload[comms.PayloadSenderUnverified].(bool) {
			t.Errorf("%s: the switch is off and the answer changed", c.name)
		}
		p.mode = ModeOn
	}
}

// An event replayed after somebody lost a handle, or left, is judged as things
// are now: a stored event carries no right.
func TestAReplayedEventCarriesNoRight(t *testing.T) {
	s := testStore(t)
	h, _ := NewHandle("slack", "", "U0RAM")
	op := person(t, s, "Ram", RoleOperator, h)
	p := peopleWith(ModeOn, s)
	evt := bus.NewEvent(bus.EventCommsMessage, "nexus", map[string]any{"channel_type": "slack", "sender_id": "U0RAM", "audience": "dm"})
	if !FromOperator(evt, false, p) {
		t.Fatal("not the operator to begin with")
	}
	left := time.Now().Add(-time.Hour)
	if err := s.SetPersonLeft(op.ID, &left); err != nil {
		t.Fatal(err)
	}
	if FromOperator(evt, true, p) {
		t.Error("a replayed event of somebody who left is a command")
	}
	if err := s.SetPersonLeft(op.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UnlinkHandle(h.Channel, h.Account, h.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if FromOperator(evt, true, p) {
		t.Error("a replayed event from an unlinked id is a command")
	}
}

func TestSomebodyWhoLeftIsDemotedFromThatDay(t *testing.T) {
	s := testStore(t)
	h, _ := NewHandle("slack", "", "U0RAM")
	op := person(t, s, "Ram", RoleOperator, h)
	from := Sender{Channel: "slack", ID: "U0RAM"}
	for _, c := range []struct { // in this order: the last one stays for the check below
		name string
		in   time.Duration
		want Role
	}{{"tomorrow", 24 * time.Hour, RoleOperator}, {"yesterday", -24 * time.Hour, RoleOutsider}} {
		at := time.Now().Add(c.in)
		if err := s.SetPersonLeft(op.ID, &at); err != nil {
			t.Fatal(err)
		}
		who, err := peopleWith(ModeOn, s).Resolve(from)
		if err != nil || !who.Known || who.Person.ID != op.ID || who.Person.Role != string(c.want) {
			t.Errorf("leaves %s: %+v %v, want %s", c.name, who, err, c.want)
		}
	}
	if set, err := peopleWith(ModeOn, s).operatorSet(); err != nil || set {
		t.Errorf("the only operator left, yet one is set: %v %v", set, err)
	}
}

func TestLookAlikeIDsAreOtherPeople(t *testing.T) {
	s := testStore(t)
	person(t, s, "Kim", RoleOperator, store.PersonHandle{Channel: "github", ID: "kim"},
		store.PersonHandle{Channel: "slack", ID: "U0KIM"}, store.PersonHandle{Channel: "gchat", ID: "kim@example.com"},
		store.PersonHandle{Channel: "whatsapp", ID: opPhone})
	p := peopleWith(ModeOn, s, opPhone)
	for _, from := range []Sender{
		{Channel: "github", ID: "\u212aim"},            // Kelvin sign
		{Channel: "github", ID: "k\u0456m"},            // Cyrillic i
		{Channel: "slack", ID: "U0\u041aIM"},           // Cyrillic K
		{Channel: "slack", ID: "\uff350KIM"},           // fullwidth U
		{Channel: "slack", ID: "U0KIM\u200b"},          // zero width space
		{Channel: "gchat", ID: "\u212aim@example.com"}, // Kelvin sign
		{Channel: "whatsapp", ID: "\uff11" + opPhone[1:] + "@s.whatsapp.net"},
	} {
		if p.IsOperator(from) {
			t.Errorf("%s %q is the operator", from.Channel, from.ID)
		}
	}
	if !p.IsOperator(Sender{Channel: "github", ID: "KIM"}) {
		t.Error("the case of a GitHub login matters")
	}
}

func TestThreeIDsAreOnePersonAndTwoOfANameAreTwo(t *testing.T) {
	s := testStore(t)
	a := person(t, s, "Asha", RoleColleague, store.PersonHandle{Channel: "slack", ID: "U0ASHA"},
		store.PersonHandle{Channel: "email", ID: "asha@example.com"}, store.PersonHandle{Channel: "whatsapp", ID: Bare(stranger)})
	if err := s.AddPersonCompany(a.ID, "acme"); err != nil {
		t.Fatal(err)
	}
	b := person(t, s, "asha", RoleOutsider, store.PersonHandle{Channel: "slack", ID: "U0OTHER"})
	p := peopleWith(ModeOff, s, opPhone)
	for _, id := range [][2]string{{"slack", "U0ASHA"}, {"gmail", "Asha@example.com"}, {"whatsapp", stranger}} {
		if got, ok := p.Who(id[0], "", id[1]); !ok || got.ID != a.ID || got.Company != "acme" || !got.Left.IsZero() {
			t.Errorf("%v: %+v %v, want %s", id, got, ok, a.ID)
		}
	}
	if got, ok := p.Who("slack", "", "U0OTHER"); !ok || got.ID != b.ID {
		t.Errorf("the other Asha: %+v %v", got, ok)
	}
	if got := p.Named(" ASHA "); len(got) != 2 || got[0].ID == got[1].ID {
		t.Errorf("named: %+v", got)
	}
	if got, ok := p.Who("slack", "", "U0NOBODY"); ok || got.ID != "" {
		t.Errorf("nobody: %+v %v", got, ok)
	}
	left := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	if err := s.SetPersonLeft(a.ID, &left); err != nil {
		t.Fatal(err)
	}
	if got, ok := p.Who("slack", "", "U0ASHA"); !ok || !got.Left.Equal(left) {
		t.Errorf("a leaver: %+v %v, want left %s", got, ok, left)
	}
	var none *People
	if _, ok := none.Who("slack", "", "U0ASHA"); ok || none.Named("Asha") != nil {
		t.Error("no directory knows somebody")
	}
}

// The configured WhatsApp number and a Slack id linked by hand are one operator.
func TestTheConfiguredOperatorIsTheLinkedOne(t *testing.T) {
	s := testStore(t)
	op := person(t, s, "Ram", RoleOperator, store.PersonHandle{Channel: "slack", ID: "U0RAM"})
	p := peopleWith(ModeOff, s, opPhone)
	for _, id := range [][2]string{{"slack", "U0RAM"}, {"whatsapp", opPhone}, {"phone", opPhone}} {
		if got, ok := p.Who(id[0], "", id[1]); !ok || got.ID != op.ID {
			t.Errorf("%v: %+v %v", id, got, ok)
		}
	}
}
