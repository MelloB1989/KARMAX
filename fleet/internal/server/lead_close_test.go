package server

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// closeFake has tasks by who gave them and the project they are filed under.
type closeFake struct{ *fake }

var closeTasks = map[string]struct {
	by, project string
	closed      bool
}{
	"T-plan":         {by: "lead-shop", project: "shop"},
	"T-dispatched":   {by: "cc-0a1b2c3d", project: "shop"},
	"T-operator-in":  {by: "operator", project: "shop"},
	"T-adhoc":        {by: "lead-shop"},
	"T-ended":        {by: "lead-shop", project: "shop", closed: true},
	"T-moved":        {by: "lead-shop", project: "web"},
	"T-web":          {by: "lead-web", project: "web"},
	"T-web-adhoc":    {by: "lead-web"},
	"T-operator":     {by: "operator"},
	"T-review":       {by: "fleetd"},
	"T-review-filed": {by: "fleetd", project: "shop"},
	"T-member":       {by: "ram@example.com"},
	"T-member-in":    {by: "eve@example.com", project: "shop"},
}

func (f closeFake) TaskAgent(task string) (*ledger.Task, error) {
	c, ok := closeTasks[task]
	if !ok {
		return nil, fmt.Errorf("%w %s", daemon.ErrNoTask, task)
	}
	t := &ledger.Task{ID: task, Agent: "agent-03", Assigner: c.by}
	if c.closed {
		t.Closed = time.Unix(1, 0)
	}
	return t, nil
}

func (f closeFake) TaskProject(task string) (string, bool) {
	p := closeTasks[task].project
	return p, p != ""
}

// A lead closes its own project's open tasks, by the task alone; no other scope gained anything.
func TestDoneByScope(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, who, body string
		want            int
		call            string // what reaches the fleet, "" for nothing
	}{
		{"a plan task", "lead", `{"task":"T-plan","outcome":"done","branch":"fleet/agent-03/x"}`, 200, "done  T-plan done fleet/agent-03/x"},
		{"dispatched under the lead's session", "lead", `{"task":"T-dispatched","outcome":"merged"}`, 200, "done  T-dispatched merged "},
		{"the operator's, in the project", "lead", `{"task":"T-operator-in"}`, 200, "done  T-operator-in  "},
		{"the lead's own run, filed nowhere", "lead", `{"task":"T-adhoc"}`, 200, "done  T-adhoc  "},
		{"keeping the session", "lead", `{"task":"T-plan","keep_session":true}`, 200, "close  T-plan  "},
		{"an agent it names is not used", "lead", `{"task":"T-plan","agent":"agent-05"}`, 200, "done  T-plan  "},
		{"already closed", "lead", `{"task":"T-ended"}`, 409, ""},
		{"moved to another project", "lead", `{"task":"T-moved"}`, 403, ""},
		{"another project's", "lead", `{"task":"T-web"}`, 403, ""},
		{"another lead's run, filed nowhere", "lead", `{"task":"T-web-adhoc"}`, 403, ""},
		{"no project's", "lead", `{"task":"T-operator"}`, 403, ""},
		{"a merge review", "lead", `{"task":"T-review"}`, 403, ""},
		{"a merge review filed in the project", "lead", `{"task":"T-review-filed"}`, 403, ""},
		{"by agent alone", "lead", `{"agent":"agent-03"}`, 403, ""},
		{"unknown", "lead", `{"task":"T-missing"}`, 403, ""},

		{"a guest's own", "guest", `{"task":"T-member"}`, 200, "done  T-member  "},
		{"a project's, by a guest", "guest", `{"task":"T-plan"}`, 403, ""},
		{"another member's, in the project", "guest", `{"task":"T-member-in"}`, 403, ""},
		{"by agent alone, by a guest", "guest", `{"agent":"agent-03"}`, 400, ""},
		{"an agent's token", "relay", `{"task":"T-plan"}`, 403, ""},
		{"the console", "console", `{"task":"T-plan"}`, 403, ""},
		{"the full token", "full", `{"task":"T-web","agent":"agent-03"}`, 200, "done agent-03 T-web  "},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := &fake{}
			tok := Tokens{Full: "full", Relay: "relay", Console: "console",
				Leads: func(tok string) (string, bool) { return "shop", tok == "lead" }}
			h := Handler(closeFake{f}, tok, nil)
			rec := do(t, h, "POST", "/v1/done", c.who, c.body)
			if c.who == "guest" {
				rec = tdo(t, Tailnet(h, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()}), "POST", "/v1/done", ramIP, "", c.body)
			}
			if rec.Code != c.want {
				t.Fatalf("%d (%s), want %d", rec.Code, strings.TrimSpace(rec.Body.String()), c.want)
			}
			var want []string
			if c.call != "" {
				want = []string{c.call}
			}
			if !slices.Equal(f.calls, want) {
				t.Errorf("the fleet was asked %q, want %q", f.calls, want)
			}
		})
	}
}

// senderFake knows who can be answered.
type senderFake struct{ *fake }

func (senderFake) CanAnswer(name string) bool { return name == "review-1" }

// A desk message from a name no reply can reach is delivered marked, and its sender warned.
func TestADeskTellSaysWhenNoReplyCanReachItsSender(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		from, told string
		warned     bool
	}{
		{"fleet-setup", "tell api from fleet-setup: (from fleet-setup: no reply path)\nhi", true},
		{"cc-0a1b2c3d", "tell api from cc-0a1b2c3d: (from cc-0a1b2c3d: no reply path)\nhi", true},
		{"review-1", "tell api from review-1: hi", false},
	} {
		d := &fakeDesk{}
		h := Handler(WithDesk(senderFake{&fake{}}, d), Tokens{Full: "full"}, nil)
		rec := do(t, h, "POST", "/v1/desk/api/tell", "full", `{"from":"`+c.from+`","text":"hi"}`)
		var out fleetapi.DeskTold
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || !out.OK {
			t.Fatalf("from %s: %d (%s) %v", c.from, rec.Code, rec.Body, err)
		}
		if strings.Contains(out.Warning, c.from) != c.warned || !c.warned && out.Warning != "" {
			t.Errorf("from %s: warning %q", c.from, out.Warning)
		}
		if got := d.asked(); !slices.Equal(got, []string{c.told}) {
			t.Errorf("from %s: the desk was asked %q, want %q", c.from, got, c.told)
		}
	}
}
