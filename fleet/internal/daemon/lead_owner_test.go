package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// otherDesk has, by the lead's name, a session a member started with desk.create.
type otherDesk struct {
	*fakeDesk
	label string
}

func (d otherDesk) List(context.Context, int) (fleetapi.DeskList, error) {
	return fleetapi.DeskList{Sessions: []fleetapi.DeskSession{{Name: "lead-wordcount", Label: d.label, Owner: "friend@example.com", Running: true, Created: t0.Add(time.Hour)}}}, nil
}

// A member's session by the lead's name hears nothing of the project, and is not taken for its lead.
func TestAMembersSessionIsNoLead(t *testing.T) {
	for _, label := range []string{"", "lead wordcount"} {
		f, _, hd, _ := leadFleet(t, 0)
		ctx := context.Background()
		if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "wordcount", Repo: "wordcount", Plan: "plan.yaml"}, t0); err != nil {
			t.Fatal(err)
		}
		p, err := f.db.Project("wordcount")
		if err != nil {
			t.Fatal(err)
		}
		f.Settle() // its brief is on the way
		hd.fakeDesk.told = nil
		f.SetLeadDesk(otherDesk{hd.fakeDesk, label})
		f.tellLead(ctx, *p, "merge 7 (branch fleet/x) is held: SECRET REASON", t0)
		s, foreign, err := f.leadSession(ctx, *p)
		if s != nil || foreign == "" || err != nil {
			t.Errorf("label %q: taken for the lead: %v, %q %v", label, s, foreign, err)
		}
		if err := f.briefLead(ctx, *p); err == nil {
			t.Errorf("label %q: briefed", label)
		}
		if got := f.leadState(ctx, p.Lead); got == "idle" || got == "busy" {
			t.Errorf("label %q: the lead is %s", label, got)
		}
		if len(hd.fakeDesk.told) > 0 {
			t.Errorf("label %q: told %q", label, hd.fakeDesk.told)
		}
	}
}
