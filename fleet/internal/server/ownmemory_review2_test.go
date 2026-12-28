package server

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// A session of the desk that runs as fleetd's own user stays its starter's
// after their group lost as_operator: they still read it, and what runs in it
// can read fleetd's full token. So they count for the operator's side, as they
// do in the desk's own memory (DeskMemory.who, errFleetds).
func TestReviewWhoStartedASessionAsTheOperatorStillCounts(t *testing.T) {
	const was = "  w:\n    logins: [carol@example.org]\n    user: builder\n    dirs: [/srv]\n    access: [chat.view, chat.create, chat.send]\n    sessions: own\n"
	const right = "    allow: [{api: memory.recall, sessions: ['*'], reach: shared}]\n"
	hers := fleetapi.DeskSession{Name: "chat-1", Owner: "carol@example.org", OwnerDevice: "nCAROL", Groups: []string{"w"}, Running: true}
	for name, c := range map[string]struct {
		yaml string
		desk []fleetapi.DeskSession
		want bool
	}{
		"without the right":                     {was, []fleetapi.DeskSession{hers}, false},
		"with it":                               {was + right, []fleetapi.DeskSession{hers}, true},
		"without the right, and has no session": {was, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPeopleRig(t, peopleGroups+c.yaml)
			p.InPlace, p.Sessions = true, func(context.Context) ([]fleetapi.DeskSession, error) { return c.desk, nil }
			if len(p.Groups.now()["w"].Access) == 0 {
				t.Fatal("the group does not count")
			}
			of := p.Groups.Of(tailnet.Who{Login: hers.Owner, StableID: hers.OwnerDevice})
			if err := (chatRights{login: hers.Owner, groups: of}).may(custom.ChatView, hers); err != nil {
				t.Fatalf("the starter does not read the session: %v", err)
			}
			task := ledger.Task{ID: "T", Agent: "agent-07", Assigner: "operator", AdminWork: true}
			who, err := p.worker(task)
			if (err == nil) != c.want {
				t.Errorf("the operator's task has the shared memory: %v, want %v (%v)", err == nil, c.want, err)
			}
			if err == nil && who.Reach != allow.ReachShared {
				t.Errorf("asked as %+v", who)
			}
			code := map[bool]int{true: 200, false: 403}[c.want]
			if rec := do(t, p.m.api, "GET", "/v1/memory/recall?q=invoices", "full", ""); rec.Code != code {
				t.Errorf("the full token's recall: %d, want %d: %s", rec.Code, code, rec.Body)
			}
		})
	}
}
