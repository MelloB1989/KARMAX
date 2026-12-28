package server

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const reviewRight = ", {api: memory.recall, sessions: ['*'], reach: shared}"

func reviewWith(rules string) string {
	return peopleGroups + "  w:\n    logins: [carol@example.org]\n    allow: [" + rules + "]\n"
}

func reviewDesk(context.Context) ([]fleetapi.DeskSession, error) {
	return []fleetapi.DeskSession{
		{Name: "desk-1", Running: true, Claude: "abcd1234-0000-4000-8000-000000000000"},
		{Name: "lead-shop", Label: "lead shop", Running: true, User: "leads"},
	}, nil
}

// filedFake is ownFake with T1, the operator's, filed under the project shop.
type filedFake struct{ ownFake }

func (filedFake) TaskProject(string) (string, bool) { return "shop", true }
func (filedFake) TaskFiled(string) (string, error)  { return "shop", nil }

// The lead of the project that a task of the operator's is filed under reads
// the agent's screen at it, so whoever may read the lead's session counts, as they do on the
// lead's own tasks.
func TestReviewWhoReadsTheLeadOfTheProjectCountsOnTheOperatorsTaskInIt(t *testing.T) {
	const reads = `{api: desk.view, projects: [shop]}`
	for name, c := range map[string]struct {
		rules string
		want  int
	}{"without the right": {reads, 403}, "with it": {reads + reviewRight, 200}} {
		t.Run(name, func(t *testing.T) {
			p := newPeopleRig(t, reviewWith(c.rules))
			p.InPlace, p.Sessions = true, reviewDesk
			if len(p.Groups.now()["w"].Allow) == 0 {
				t.Fatal("the group does not count")
			}
			h := Handler(WithPeopleMemory(WithAccess(filedFake{ownFake{&fake{}}}, p.m.g), p.PeopleMemory),
				Tokens{Full: "full", Relay: "relay", Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
			if rec := do(t, h, "GET", "/v1/peek?agent=agent-02", "lead-token", ""); rec.Code != 200 {
				t.Fatalf("the lead does not read the agent's screen: %d %s", rec.Code, rec.Body)
			}
			req := newReq("GET", "/v1/memory/recall?q=invoices", "relay", "")
			asAgent(req, "agent-02")
			resp := serve(h, req)
			if b, _ := io.ReadAll(resp.Body); resp.StatusCode != c.want {
				t.Errorf("the agent's recall: %d, want %d: %s", resp.StatusCode, c.want, b)
			}
		})
	}
}

// Who else reads a task's work: the session that gave it is told its results,
// and an agent's calls for the operator's accounts, which only tasks of the
// operator's side can make, stand on the approvals board with their arguments.
func TestReviewWhoReadsTheResultsOfTheOperatorsTaskCounts(t *testing.T) {
	for name, c := range map[string]struct {
		rules string
		want  bool
	}{
		"the session that gave it is read":         {`{api: desk.view, sessions: [desk-1]}`, false},
		"the session that gave it, by one with it": {`{api: desk.view, sessions: [desk-1]}` + reviewRight, true},
		"the agent's approvals are read":           {`{api: approvals.view, agents: [agent-07]}`, false},
		"the agent's approvals, by one with it":    {`{api: approvals.view, agents: [agent-07]}` + reviewRight, true},
		"the approvals of another agent are read":  {`{api: approvals.view, agents: [agent-01]}`, true},
		"the approvals of merges alone are read":   {`{api: approvals.view, agents: [agent-07], kinds: [merge]}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPeopleRig(t, reviewWith(c.rules))
			p.InPlace, p.Sessions = true, reviewDesk
			if len(p.Groups.now()["w"].Allow) == 0 {
				t.Fatal("the group does not count")
			}
			task := ledger.Task{ID: "T", Agent: "agent-07", Assigner: "cc-abcd1234", AdminWork: true}
			if who, err := p.worker(task); (err == nil) != c.want {
				t.Errorf("has the shared memory %v, want %v: %+v, %v", err == nil, c.want, who, err)
			}
			if notes := p.BriefNotes(context.Background(), task, "Fix the invoices"); (notes != "") != c.want {
				t.Errorf("notes beside the brief: %q", strings.TrimSpace(notes))
			}
		})
	}
}
