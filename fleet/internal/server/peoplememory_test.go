package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/memory"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

const peopleGroups = `groups:
  devs:
    logins: [ada@example.com]
    allow:
      - {api: memory.recall, projects: [shop], reach: shared}
      - {api: tasks.run, agents: [agent-07], repos: [web], trusted: true}
  own:
    logins: [bob@example.org]
    allow: [{api: memory.recall, sessions: ["*"], reach: own}]
  others:
    logins: [carol@example.org]
    allow: [{api: quota.view}]
`

type peopleRig struct {
	*PeopleMemory
	m         *memberRig
	asked     []outbound.MemoryAsker
	suggested []string
	err       error
}

func newPeopleRig(t *testing.T, yaml string) *peopleRig {
	m := newMemberRig(t, yaml)
	m.g.WideMemory, m.g.Boundary = true, "acme" // reach own is refused without the first
	p := &peopleRig{m: m}
	p.PeopleMemory = &PeopleMemory{Groups: m.g, Log: t.Logf,
		Lead: func(t ledger.Task) string {
			l, ok := strings.CutPrefix(t.Assigner, "lead-")
			if !ok {
				return ""
			}
			return l
		},
		Sandbox: func(a string) bool { return a == "agent-09" },
		Ask: func(_ context.Context, _ string, _ int, w outbound.MemoryAsker) (outbound.PersonNotes, error) {
			p.asked = append(p.asked, w)
			return outbound.PersonNotes{Applied: true, Notes: []outbound.PersonNote{{Content: "Invoices are made at night.", Score: 0.9, At: time.Unix(1790000000, 0)}}}, p.err
		},
		Suggest: func(_ context.Context, from, text, why string, _ time.Time) (string, error) {
			p.suggested = append(p.suggested, from+": "+text+" / "+why)
			return "karmax", nil
		}}
	m.api = Handler(WithPeopleMemory(WithAccess(m.f, m.g), p.PeopleMemory), Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	m.h = rigListener(m)
	return p
}

func TestAPersonReadsTheSharedMemoryFromTheirOwnMachine(t *testing.T) {
	p := newPeopleRig(t, peopleGroups)
	rec := p.m.do(adaIP, "GET", "/v1/memory/recall?q=invoices", "")
	var got memory.Result
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Memories) != 1 || got.Memories[0].Content != "Invoices are made at night." {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(p.asked) != 1 || p.asked[0].Login != "ada@example.com" || !p.asked[0].WithoutOwn || p.asked[0].Reach != allow.ReachShared {
		t.Fatalf("asked for %+v", p.asked)
	}
	if rec := p.m.do(adaIP, "POST", "/v1/memory/suggest", `{"from":"operator","text":"A fact","why":"seen"}`); rec.Code != 200 {
		t.Fatalf("suggest: %d %s", rec.Code, rec.Body)
	}
	if len(p.suggested) != 1 || p.suggested[0] != "ada@example.com: A fact\nWhy: seen / " {
		t.Fatalf("suggested %q", p.suggested)
	}
	if rec := p.m.do(adaIP, "GET", "/v1/whoami", ""); !strings.Contains(rec.Body.String(), `"memory":"shared"`) {
		t.Fatalf("whoami: %s", rec.Body)
	}
	for _, c := range p.m.f.calls { // the operator's memory was never asked
		if strings.HasPrefix(c, "recall") || strings.HasPrefix(c, "suggest") {
			t.Fatalf("the operator's memory: %s", c)
		}
	}
}

func TestOthersHaveNoSharedMemory(t *testing.T) {
	p := newPeopleRig(t, peopleGroups)
	for name, ip := range map[string]string{"own notes alone": bobIP, "another right": sharedIP, "no group": eveIP, "no login": robotIP} {
		for _, r := range [][3]string{{"GET", "/v1/memory/recall?q=x"}, {"POST", "/v1/memory/suggest", `{"text":"x"}`}} {
			if rec := p.m.do(ip, r[0], r[1], r[2]); rec.Code != 403 {
				t.Errorf("%s: %s %s: %d %s", name, r[0], r[1], rec.Code, rec.Body)
			}
		}
		if rec := p.m.do(ip, "GET", "/v1/whoami", ""); strings.Contains(rec.Body.String(), `"memory"`) {
			t.Errorf("%s: whoami: %s", name, rec.Body)
		}
	}
	if len(p.asked)+len(p.suggested) != 0 {
		t.Fatalf("asked %v, suggested %v", p.asked, p.suggested)
	}
}

func TestAMemoryThatCannotBeReadIsSaidInPlainWords(t *testing.T) {
	p := newPeopleRig(t, peopleGroups)
	p.err = errors.New("dial tcp 192.0.2.1: secret detail")
	if rec := p.m.do(adaIP, "GET", "/v1/memory/recall?q=x", ""); rec.Code != 503 || strings.Contains(rec.Body.String(), "192.0.2.1") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	p.err = outbound.ErrOldKarmax
	if rec := p.m.do(adaIP, "GET", "/v1/memory/recall?q=x", ""); rec.Code != 503 || !strings.Contains(rec.Body.String(), "needs an update") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestAWorkerHasTheSharedMemoryOfWhoeverGaveItsTask(t *testing.T) {
	watch := func(group string) string { return peopleGroups + group }
	ada := ledger.Task{ID: "T", Agent: "agent-07:2", Assigner: "ada@example.com/laptop", Given: "nADA"}
	with := func(f func(*ledger.Task)) ledger.Task { t := ada; f(&t); return t }
	for name, c := range map[string]struct {
		yaml string
		task ledger.Task
		want bool
	}{
		"a person's":               {peopleGroups, ada, true},
		"a guest's":                {peopleGroups, with(func(t *ledger.Task) { t.Given = "" }), false},
		"passed on for a person":   {peopleGroups, with(func(t *ledger.Task) { t.Given = ""; t.Assigner = "ada@example.com" }), false},
		"in a sandbox":             {peopleGroups, with(func(t *ledger.Task) { t.Agent = "agent-09" }), false},
		"the operator's":           {peopleGroups, ledger.Task{Agent: "agent-07", Assigner: "operator", AdminWork: true}, false},
		"of one with own notes":    {peopleGroups, with(func(t *ledger.Task) { t.Assigner, t.Given = "bob@example.org", "nBOB" }), false},
		"a lead's":                 {peopleGroups, ledger.Task{Agent: "agent-07", Assigner: "lead-shop"}, true},
		"another project's lead's": {peopleGroups, ledger.Task{Agent: "agent-07", Assigner: "lead-bank"}, false},
		"watched by one without": {watch(`  w:
    logins: [carol@example.org]
    allow: [{api: agents.watch, agents: [agent-07]}]
`), ada, false},
		"watched elsewhere": {watch(`  w:
    logins: [carol@example.org]
    allow: [{api: agents.watch, agents: [agent-01]}]
`), ada, true},
		"shared with one without": {watch(`  w:
    logins: [carol@example.org]
    allow: [{api: tasks.run, agents: [agent-07], repos: [web], trusted: true}]
`), ada, false},
	} {
		p := newPeopleRig(t, c.yaml)
		who, err := p.worker(c.task)
		if (err == nil) != c.want {
			t.Errorf("%s: %+v, %v", name, who, err)
		}
		if err == nil && (!who.WithoutOwn || who.Reach != allow.ReachShared || who.Login == "") {
			t.Errorf("%s: asked as %+v", name, who)
		}
		notes := p.BriefNotes(context.Background(), c.task, "Fix the invoices")
		if (notes != "") != c.want || c.want && !strings.Contains(notes, "Invoices are made at night.") {
			t.Errorf("%s: notes %q", name, notes)
		}
	}
}

func TestATaskThatAMemberGivesSaysFromWhere(t *testing.T) {
	p := newPeopleRig(t, peopleGroups)
	if rec := p.m.do(adaIP, "POST", "/v1/run", `{"brief":"Fix it","repo":"web"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if n := len(p.m.f.runs); n == 0 || p.m.f.runs[n-1].Given != "nADA" {
		t.Fatalf("runs %+v", p.m.f.runs)
	}
}

func TestWhoMayWriteToSomeLeadCountsOnlyWithoutTheRight(t *testing.T) {
	const right = ", {api: memory.recall, projects: [docs], reach: shared}"
	for rule, lead := range map[string]bool{
		`{api: desk.send, projects: ["*"]}`:            true,
		`{api: desk.send, sessions: ["*"]}`:            true,
		`{api: desk.send, sessions: ["lead-*"]}`:       true,
		`{api: desk.answer, sessions: ["le*"]}`:        true,
		`{api: desk.answer, sessions: ["[k-m]ead-x"]}`: true,
		`{api: desk.send, sessions: ["*-other"]}`:      true,
		`{api: desk.send, sessions: [notes, lead-x]}`:  true,
		`{api: desk.send, sessions: ["chat-*", lead]}`: false,
		`{api: desk.send, sessions: ["leader-*"]}`:     false,
		`{api: desk.view, projects: [other]}`:          false,
		`{api: desk.end, projects: [other]}`:           false,
	} {
		for _, task := range []ledger.Task{
			{ID: "T", Agent: "agent-07:2", Assigner: "ada@example.com/laptop", Given: "nADA"},
			{ID: "T", Agent: "agent-07:2", Assigner: "lead-shop"},
		} {
			for more, want := range map[string]bool{"": !lead, right: true} {
				// With the right, the entry takes the memory from nobody.
				p := newPeopleRig(t, peopleGroups+"  w:\n    logins: [dave@example.org]\n    allow: ["+rule+more+"]\n")
				if len(p.Groups.now()["w"].Allow) == 0 {
					t.Fatalf("%s%s: the group does not count", rule, more)
				}
				if who, err := p.worker(task); (err == nil) != want {
					t.Errorf("%s, dave has %s%s: asked as %+v, %v", task.Assigner, rule, more, who, err)
				}
			}
		}
	}
}
