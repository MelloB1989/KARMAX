package identity

import (
	"errors"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"go.uber.org/zap"
)

const opLID = "200000000000009"

func TestOnRefusesANumberNothingShowsMessagesArriveUnder(t *testing.T) {
	number := opPhone + "@s.whatsapp.net"
	for name, c := range map[string]struct {
		accounts []string // configured
		linked   string   // by set-operator
		heard    [][2]string
		ok       bool
	}{
		"only the number":              {accounts: []string{opPhone}},
		"set-operator, only a number":  {linked: opPhone},
		"set-operator, a LID bare":     {linked: opLID},
		"set-operator, a LID":          {linked: opLID + "@lid", ok: true},
		"both configured":              {accounts: []string{opPhone, opLID + "@lid"}, ok: true},
		"heard under the number":       {accounts: []string{opPhone}, heard: [][2]string{{number, number}}, ok: true},
		"heard under the LID":          {accounts: []string{opPhone}, heard: [][2]string{{number, opLID + "@lid"}}, ok: true},
		"heard in a chat under a LID":  {linked: opPhone, heard: [][2]string{{opLID + "@lid", number}}, ok: true},
		"heard somebody else":          {accounts: []string{opPhone}, heard: [][2]string{{stranger, stranger}, {stranger, "77@lid"}}},
		"heard an unknown LID, alone":  {accounts: []string{opPhone}, heard: [][2]string{{opLID + "@lid", opLID + "@lid"}}},
		"no WhatsApp id at all, slack": {ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			if c.linked != "" {
				h, err := NewHandle("whatsapp", "", c.linked)
				if err != nil {
					t.Fatal(err)
				}
				person(t, s, "Ram", RoleOperator, h)
			}
			p := peopleWith(ModeShadow, s, c.accounts...)
			for _, m := range c.heard {
				if err := p.NoteWhatsApp(m[0], m[1]); err != nil {
					t.Fatal(err)
				}
			}
			err := peopleWith(ModeOn, s, c.accounts...).CheckWhatsApp()
			if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrNoWhatsAppID) {
				t.Fatalf("%v, want ok %v", err, c.ok)
			}
			if err != nil && !strings.Contains(err.Error(), "@lid") {
				t.Errorf("does not name what is missing: %v", err)
			}
		})
	}
}

func TestALearnedPairIsTheOperatorUnderEitherID(t *testing.T) {
	s := testStore(t)
	h, _ := NewHandle("whatsapp", "", opPhone)
	op := person(t, s, "Ram", RoleOperator, h)
	if err := peopleWith(ModeShadow, s).NoteWhatsApp(opPhone+"@s.whatsapp.net", opLID+"@lid"); err != nil {
		t.Fatal(err)
	}
	p := peopleWith(ModeOn, s)
	from := Sender{Channel: "whatsapp", ID: opLID + "@lid", Audience: comms.AudienceDM}
	if !p.IsOperator(from) {
		t.Error("locked out under the internal id")
	}
	if p.IsOperator(Sender{Channel: "whatsapp", ID: "77@lid"}) || p.IsOperator(Sender{Channel: "whatsapp", ID: opLID + "@s.whatsapp.net"}) {
		t.Error("another id is the operator")
	}
	if got, ok := p.Who("whatsapp", "", opLID+"@lid"); !ok || got.ID != op.ID {
		t.Errorf("%+v %v", got, ok)
	}
	// The pair holds no right of its own: it goes with the number.
	if _, err := s.UnlinkHandle(h.Channel, h.Account, h.ID, op.CreatedAt); err != nil {
		t.Fatal(err)
	}
	if p.IsOperator(from) {
		t.Error("the number was unlinked, and its internal id still commands")
	}
}

func TestKarmaxsOwnAccountTeachesNothing(t *testing.T) {
	s := testStore(t)
	dir := New("Ram", []string{opPhone})
	dir.SetLinked("15550009999@s.whatsapp.net", "88@lid")
	p := &People{mode: ModeShadow, dir: dir, store: s, log: zap.NewNop()}
	if err := p.NoteWhatsApp(opPhone+"@s.whatsapp.net", "88@lid"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.KVList(AliasGroup); len(got) != 0 {
		t.Errorf("learned %v", got)
	}
}

// What the operator says to others in a group is theirs, and no command.
func TestTheOperatorsChatterIsTheirsAndNoCommand(t *testing.T) {
	p := peopleWith(ModeOn, testStore(t), opPhone)
	evt := func(sender string, unverified bool) bus.Event {
		return bus.NewEvent(bus.EventCommsMessage, "nexus", map[string]any{"channel_type": "whatsapp", "channel_id": opGroup,
			"sender_jid": sender, "audience": "group", comms.PayloadSenderUnverified: unverified})
	}
	own := evt(opPhone+"@s.whatsapp.net", false)
	if !SentByOperator(own, false, p) || FromOperator(own, true, p) {
		t.Error("the operator's own words in a group")
	}
	if SentByOperator(evt(stranger, false), true, p) || SentByOperator(evt(opPhone+"@s.whatsapp.net", true), true, p) {
		t.Error("somebody else, or nobody proven")
	}
	p.mode = ModeOff
	if SentByOperator(own, false, p) || !SentByOperator(own, true, p) {
		t.Error("with the switch off, the chat's answer changed")
	}
}

// Nothing is kept about how WhatsApp addresses anybody else.
func TestOnlyTheOperatorsPairIsKept(t *testing.T) {
	s := testStore(t)
	p := peopleWith(ModeShadow, s, opPhone)
	for _, m := range [][2]string{{stranger, "77@lid"}, {stranger, stranger}, {opPhone + "@s.whatsapp.net", opLID + "@lid"}} {
		if err := p.NoteWhatsApp(m[0], m[1]); err != nil {
			t.Fatal(err)
		}
	}
	pairs, _ := s.KVList(AliasGroup)
	seen, _ := s.KVList(seenGroup)
	if len(pairs) != 1 || pairs[0].Key != opLID+"@lid" || len(seen) != 0 {
		t.Errorf("kept %v %v", pairs, seen)
	}
}
