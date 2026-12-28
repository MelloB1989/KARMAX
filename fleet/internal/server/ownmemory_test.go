package server

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/memory"
)

// A fleet whose fleet.yaml has no memory of the operator's own: a task of the
// operator's side has the shared one, unless somebody reaches it without the right.
func TestATaskOfTheOperatorsSideHasTheSharedMemoryInPlace(t *testing.T) {
	own := ledger.Task{ID: "T", Agent: "agent-07", Assigner: "operator", AdminWork: true}
	with := func(rules string) string {
		return peopleGroups + "  w:\n    logins: [carol@example.org]\n    allow: [" + rules + "]\n"
	}
	const right = ", {api: memory.recall, sessions: ['*'], reach: shared}"
	for name, c := range map[string]struct {
		yaml  string
		off   bool // fleet.yaml has the operator's own
		agent string
		from  string
		want  bool
	}{
		"nobody else":                             {yaml: peopleGroups, want: true},
		"with the operator's own":                 {yaml: peopleGroups, off: true},
		"in a sandbox":                            {yaml: peopleGroups, agent: "agent-09"},
		"from a session with a name of its own":   {yaml: peopleGroups, from: "my session é", want: true},
		"steered by one without":                  {yaml: with(`{api: agents.watch, agents: [agent-07]}, {api: agents.steer, agents: [agent-07]}`)},
		"watched on a project by one without":     {yaml: with(`{api: agents.watch, agents: [agent-07], projects: [bank]}`)},
		"watched by one with it":                  {yaml: with(`{api: agents.watch, agents: [agent-07]}` + right), want: true},
		"another agent is watched":                {yaml: with(`{api: agents.watch, agents: [agent-01]}`), want: true},
		"trusted tasks of one without":            {yaml: with(`{api: tasks.run, agents: [agent-07], repos: [web], trusted: true}`)},
		"a lead is written to by one without":     {yaml: with(`{api: desk.send, projects: [shop]}`)},
		"the operator's session is written to":    {yaml: with(`{api: desk.send, sessions: [desk-1]}`)},
		"the operator's session, by one with it":  {yaml: with(`{api: desk.send, sessions: [desk-1]}` + right), want: true},
		"the operator's session is read":          {yaml: with(`{api: desk.view, sessions: [desk-1]}`)},
		"another OS user's session is read":       {yaml: with(`{api: desk.view, sessions: [job-1]}`), want: true},
		"a lead that is not there yet is read":    {yaml: with(`{api: desk.view, projects: [bank]}`)},
		"a lead is read, by one with it":          {yaml: with(`{api: desk.view, sessions: ['lead-*']}` + right), want: true},
		"its approvals on a project are read":     {yaml: with(`{api: approvals.view, projects: [bank], kinds: [karmax]}`)},
		"another OS user's session is written to": {yaml: with(`{api: desk.send, sessions: [job-1]}`), want: true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPeopleRig(t, c.yaml)
			p.InPlace = !c.off
			p.Sessions = func(context.Context) ([]fleetapi.DeskSession, error) {
				return []fleetapi.DeskSession{{Name: "desk-1", Running: true}, {Name: "job-1", User: "builder", Running: true}}, nil
			}
			if g, ok := p.Groups.now()["w"]; strings.Contains(c.yaml, "  w:") && (!ok || len(g.Allow) == 0) {
				t.Fatal("the group does not count")
			}
			task := own
			if c.agent != "" {
				task.Agent = c.agent
			}
			if c.from != "" {
				task.Assigner = c.from
			}
			who, err := p.worker(task)
			if (err == nil) != c.want {
				t.Fatalf("%+v, %v", who, err)
			}
			if err == nil && (who.Reach != allow.ReachShared || !who.WithoutOwn || who.Boundary != "acme" || who.Login != "operator") {
				t.Errorf("asked as %+v", who)
			}
			if notes := p.BriefNotes(context.Background(), task, "Fix the invoices"); (notes != "") != c.want {
				t.Errorf("notes %q", notes)
			}
		})
	}
	p := newPeopleRig(t, peopleGroups)
	p.InPlace = true
	p.Sessions = func(context.Context) ([]fleetapi.DeskSession, error) { return nil, errors.New("tmux is gone") }
	if who, err := p.worker(own); err == nil {
		t.Errorf("the desk cannot be read, yet %+v", who)
	}
}

// ownFake is the fake fleet, which says too that agent-02 has T1.
type ownFake struct{ *fake }

func (f ownFake) TaskAgent(id string) (*ledger.Task, error) {
	t, err := f.fake.TaskAgent(id)
	if err == nil && id == "T1" {
		t.Agent = "agent-02"
	}
	return t, err
}

// The fake fleet's agent-02 works on T1, the operator's (memory_test.go).
func TestAnAgentIsToldWhichMemoryItHas(t *testing.T) {
	for _, inPlace := range []bool{true, false} {
		p := newPeopleRig(t, peopleGroups)
		p.InPlace = inPlace
		f := &fake{}
		h := Handler(WithPeopleMemory(WithAccess(ownFake{f}, p.m.g), p.PeopleMemory), Tokens{Full: "full", Relay: "relay"}, nil)
		ask := func(method, path, body, agent string) (int, string) {
			req := newReq(method, path, "relay", body)
			asAgent(req, agent)
			resp := serve(h, req)
			b, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, string(b)
		}
		want := memory.AskedOperator
		if inPlace {
			want = memory.AskedShared
		}
		if code, got := ask("GET", "/v1/memory/recall?q=invoices", "", "agent-02"); code != 200 || strings.Contains(got, `"asked":"shared"`) != inPlace || strings.Contains(got, `"asked"`) != inPlace {
			t.Errorf("in place %v: recall: %d %s", inPlace, code, got)
		}
		if code, got := ask("GET", "/v1/whoami", "", "agent-02"); code != 200 || !strings.Contains(got, `"memory":"`+want+`"`) {
			t.Errorf("in place %v: whoami: %d %s", inPlace, code, got)
		}
		if code, got := ask("POST", "/v1/memory/suggest", `{"text":"A fact"}`, "agent-02"); code != 200 {
			t.Errorf("in place %v: suggest: %d %s", inPlace, code, got)
		}
		if n := strings.Count(strings.Join(f.calls, "|"), "recall") + strings.Count(strings.Join(f.calls, "|"), "suggest"); inPlace != (n == 0) || inPlace != (len(p.asked) == 1 && len(p.suggested) == 1) {
			t.Errorf("in place %v: the operator's memory %q, the shared one %v %q", inPlace, f.calls, p.asked, p.suggested)
		}
		if code, got := ask("GET", "/v1/memory/recall?q=invoices", "", "agent-05"); code != 403 { // it has no task
			t.Errorf("in place %v: without a task: %d %s", inPlace, code, got)
		}
		rec := do(t, h, "GET", "/v1/memory/recall?q=x", "full", "") // the operator's side itself has its own, or none
		if rec.Code != 200 || strings.Contains(rec.Body.String(), `"asked"`) {
			t.Errorf("in place %v: the full scope: %d %s", inPlace, rec.Code, rec.Body)
		}
	}
}

// Each right that a group can have either counts as reaching a task of the
// operator's side or does not: whoever adds one says which, here and in reaches.
func TestEveryRightCountsOnTheOperatorsTasksOrDoesNot(t *testing.T) {
	counts := map[string]bool{
		allow.AgentsWatch: true, allow.AgentsSteer: true, allow.ApprovalsView: true,
		allow.DeskView: true, allow.DeskSend: true, allow.DeskAnswer: true,
		allow.TasksRun: true, // trusted, in the agent's container

		allow.AgentsChat:      false, // as a user of its own in the container
		allow.AgentsView:      false, // never on what
		allow.QuotaView:       false,
		allow.TasksView:       false, // of others' tasks not a word
		allow.TasksFollow:     false, // one's own
		allow.TasksCancel:     false, // one's own
		allow.Projects:        false, // without briefs
		allow.FleetBoard:      false, // titles, never a brief
		allow.MemoryRecall:    false,
		allow.ApprovalsDecide: false, // nothing without approvals.view
		allow.NotifySend:      false,
		allow.DeskCreate:      false, // a session of one's own; with as_operator the group counts
		allow.DeskEnd:         false,
		allow.FilesGet:        false,
	}
	p := newPeopleRig(t, peopleGroups)
	p.InPlace = true
	reaches, err := p.reaches(ledger.Task{ID: "T", Agent: "agent-07", Assigner: "operator", AdminWork: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range allow.Table {
		if a.Access || slices.ContainsFunc(a.Routes, func(r string) bool { return strings.Contains(r, " /v1/x/") }) {
			// access:, which readsSession knows, or an extension's, which says itself what it shows
			continue
		}
		want, known := counts[a.Name]
		if !known {
			t.Errorf("%s: does who has it see anything of the operator's tasks?", a.Name)
			continue
		}
		all := allow.Rule{API: a.Name, Agents: []string{"*"}, Projects: []string{"*"}, Trusted: true}
		if got := reaches(Grant{"w", custom.Group{Allow: []allow.Rule{all}}}); got != want {
			t.Errorf("%s counts: %v, want %v", a.Name, got, want)
		}
	}
	if !reaches(Grant{"w", custom.Group{AsOperator: true}}) {
		t.Error("who runs commands as the operator does not count")
	}
}
