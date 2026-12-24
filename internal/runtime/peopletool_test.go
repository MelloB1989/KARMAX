package runtime

import (
	"slices"
	"testing"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"go.uber.org/zap"
)

func TestOnlyTheVerifiedOperatorConfirmsAHandle(t *testing.T) {
	f := newSourceFlow(t, "handle", 0.5)
	f.a.SetOperatorChats([]string{installOperator})
	f.rt.api = &api.Server{}
	people, err := identity.NewPeople(identity.ModeOn, identity.New("", []string{installOperator}), f.db, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	f.rt.people = people
	f.a.SetPeople(people)
	lent := func(evt bus.Event) bool {
		return slices.ContainsFunc(f.rt.operatorTurnTools(evt), func(l tools.Tool) bool { return l.Manifest().Name == "people.confirm" })
	}
	own := installOperator + "@s.whatsapp.net"
	forged := wrote("whatsapp", "wa", own, own)
	forged.Payload[comms.PayloadSenderUnverified] = true
	for name, c := range map[string]struct {
		evt  bus.Event
		want bool
	}{
		"the operator":     {wrote("whatsapp", "wa", own, own), true},
		"the app":          {bus.NewEvent("api.chat", "nexus", nil), true},
		"nobody proved it": {forged, false},
		"somebody else":    {wrote("whatsapp", "wa", testOutsider, testOutsider), false},
		"KARMAX by itself": {bus.NewEvent(bus.EventTimerFired, "nexus", nil), false},
	} {
		if got := lent(c.evt); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}

	asha, err := f.db.CreatePerson(store.Person{Name: "Asha", Role: "colleague"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"U0ONE", "U0TWO"} {
		if err := f.db.ProposeHandle(store.PersonProposal{Channel: "slack", ID: id, PersonID: asha.ID, Name: "Asha", Reason: "the same name"}); err != nil {
			t.Fatal(err)
		}
	}
	open, _ := f.db.ListPeopleProposals()
	tool := &peopleConfirmTool{store: f.db}
	run := func(in map[string]any) bool {
		res, err := tool.Execute(t.Context(), in)
		return err == nil && !res.IsError
	}
	if len(open) != 2 || !run(nil) || run(map[string]any{"key": open[0].Key}) {
		t.Fatalf("open %+v", open)
	}
	if !run(map[string]any{"key": open[0].Key, "decision": "confirm"}) || !run(map[string]any{"key": open[1].Key, "decision": "reject"}) {
		t.Fatal("not decided")
	}
	if hs, err := f.db.PersonHandles(asha.ID); err != nil || len(hs) != 1 || hs[0].ID != open[0].ID {
		t.Errorf("handles: %+v %v", hs, err)
	}
}
