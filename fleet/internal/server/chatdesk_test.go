package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// deskRig is chatRig with two leads, and groups that have desk.* alone:
// stranger@other.org reads the leads, friend@example.com writes to them, ram
// answers the shop's, by its project, and pal's device has the board and nothing else.
func deskRig(t *testing.T) *chatRig {
	t.Helper()
	c := newChatRig(t)
	c.f.sessions = append(c.f.sessions,
		fleetapi.DeskSession{Name: "lead-shop", Label: "lead shop", Dir: "/home/op/code/shop", Command: "claude", Claude: "claude-lead-shop", Running: true, Status: fleetapi.StatusWaiting},
		fleetapi.DeskSession{Name: "lead-docs", Label: "lead docs", Dir: "/home/op/code/docs", Command: "claude", Claude: "claude-lead-docs", Running: true, Status: fleetapi.StatusIdle},
		fleetapi.DeskSession{Name: "lead-sh", Dir: "/home/op", Command: "htop", Running: true})
	c.f.questions = map[string]*fleetapi.ChatQuestion{"claude-lead-shop": {ID: "t1", Questions: []fleetapi.ChatQuestionPart{{Header: "H", Text: "Which?"}}}}
	c.yaml(`groups:
  readers:
    logins: [stranger@other.org]
    allow: [{api: desk.view, sessions: ["lead-*"]}]
  writers:
    logins: [friend@example.com]
    allow:
      - {api: desk.view, sessions: ["lead-*"]}
      - {api: desk.send, sessions: [lead-docs]}
  helpers:
    logins: [ram@example.com]
    allow:
      - {api: desk.view, projects: [shop]}
      - {api: desk.answer, projects: [shop]}
  boards:
    devices: [nPAL]
    allow: [{api: fleet.board}]
`)
	return c
}

func TestTheDesksSessionsForAGroup(t *testing.T) {
	t.Parallel()
	c := deskRig(t)
	const answer = `{"question":"t1","answers":[{"choices":["A"]}]}`
	for _, k := range []struct {
		who, ip, id                   string
		view, read, send, answer, del int
	}{
		{"a reader", outIP, "lead-shop", 200, 200, 403, 403, 403},
		{"a reader, outside", outIP, "desk-1", 404, 404, 404, 404, 404},
		{"a reader, a chat session", outIP, "chat-friend", 404, 404, 404, 404, 404},
		{"a reader, a shell by a name of theirs", outIP, "lead-sh", 404, 404, 404, 404, 404},
		{"a reader, none", outIP, "lead-none", 404, 404, 404, 404, 404},
		{"a writer", friendIP, "lead-docs", 200, 200, 200, 403, 403},
		{"a writer, one it only reads", friendIP, "lead-shop", 200, 200, 403, 403, 403},
		{"a writer, outside", friendIP, "chat-op", 404, 404, 404, 404, 404},
		{"a helper, by project", ramIP, "lead-shop", 200, 200, 403, 200, 403},
		{"a helper, another project", ramIP, "lead-docs", 404, 404, 404, 404, 404},
		{"an admin", opIP, "lead-shop", 200, 200, 200, 200, 200},
	} {
		before, one := slices.Clone(c.f.sessions), chats+"/"+k.id
		for _, r := range []struct {
			name, method, path, body string
			want                     int
		}{
			{"view", "GET", one, "", k.view},
			{"read", "GET", one + "/messages", "", k.read},
			{"send", "POST", one + "/messages", `{"text":"hi"}`, k.send},
			{"answer", "POST", one + "/answer", answer, k.answer},
			{"delete", "DELETE", one, "", k.del},
		} {
			c.f.did()
			rec := c.do(k.ip, r.method, r.path, r.body)
			if rec.Code != r.want {
				t.Errorf("%s: %s: %d %s, want %d", k.who, r.name, rec.Code, strings.TrimSpace(rec.Body.String()), r.want)
			}
			if did := c.f.did(); r.want != 200 && len(did) > 0 {
				t.Errorf("%s: %s did %q", k.who, r.name, did)
			}
			c.f.sessions = slices.Clone(before)
		}
	}
	for ip, want := range map[string][]string{outIP: {"lead-shop", "lead-docs"}, ramIP: {"lead-shop"}} {
		var l fleetapi.ChatList
		var got []string
		if err := json.Unmarshal(c.do(ip, "GET", chats, "").Body.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		for _, s := range l.Sessions {
			got = append(got, s.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s lists %q, want %q", ip, got, want)
		}
	}
	if rec := c.do(palIP, "GET", chats, ""); rec.Code != 403 {
		t.Errorf("the list with fleet.board alone: %d %s", rec.Code, rec.Body)
	}
}

// Who wrote is told to a session that many write to, for a group's member only.
func TestAMessageToADeskSessionIsSigned(t *testing.T) {
	t.Parallel()
	c := deskRig(t)
	for ip, want := range map[string]string{friendIP: "[friend@example.com] hi", opIP: "hi"} {
		if rec := c.do(ip, "POST", chats+"/lead-docs/messages", `{"text":"hi"}`); rec.Code != 200 || c.f.lastSaid() != want {
			t.Errorf("%s: %d, said %q, want %q", ip, rec.Code, c.f.lastSaid(), want)
		}
	}
	c.yaml(c.groups())
	if rec := c.do(outIP, "POST", chats+"/chat-out/messages", `{"text":"hi"}`); rec.Code != 200 || c.f.lastSaid() != "hi" {
		t.Errorf("one's own chat: %d, said %q", rec.Code, c.f.lastSaid())
	}
}

func TestAStaleQuestionIsAConflict(t *testing.T) {
	t.Parallel()
	c := deskRig(t)
	post := func(body string) *httptest.ResponseRecorder {
		return c.do(ramIP, "POST", chats+"/lead-shop/answer", body)
	}
	if rec := post(`{"question":"t0","answers":[{"choices":["A"]}]}`); rec.Code != http.StatusConflict {
		t.Errorf("a stale question: %d %s", rec.Code, rec.Body)
	}
	if rec := post(`{"answers":[]}`); rec.Code != http.StatusBadRequest {
		t.Errorf("no question: %d %s", rec.Code, rec.Body)
	}
	if did := c.f.did(); len(did) > 0 {
		t.Errorf("did %q", did)
	}
}

// A member's own session is no project's lead, whatever they call it.
func TestLedProject(t *testing.T) {
	t.Parallel()
	for want, s := range map[string]fleetapi.DeskSession{
		"shop": {Name: "lead-shop", Label: "lead shop"},
		"":     {Name: "lead-shop", Label: "lead shop", Owner: "friend@example.com"},
	} {
		if got := ledProject(s); got != want {
			t.Errorf("%+v: %q", s, got)
		}
	}
	if got := ledProject(fleetapi.DeskSession{Name: "desk-1", Label: "lead shop"}); got != "" {
		t.Errorf("by its label alone: %q", got)
	}
}

func TestDeskRightsAreCheckedAndExplained(t *testing.T) {
	t.Parallel()
	for entry, want := range map[string]string{
		`{api: desk.view}`:                               "needs sessions",
		`{api: desk.view, sessions: all}`:                "want a list",
		`{api: desk.view, sessions: []}`:                 "want a list",
		`{api: desk.send, sessions: ["lead-["]}`:         "no name or pattern",
		`{api: desk.answer, sessions: [a], agents: [b]}`: "agents",
	} {
		c := newChatRig(t)
		c.yaml("groups:\n  g:\n    logins: [stranger@other.org]\n    allow: [" + entry + "]\n")
		c.do(outIP, "GET", chats, "")
		if w := c.g.Warning(); !strings.Contains(w, want) {
			t.Errorf("%s: %q, want %q", entry, w, want)
		}
	}
	m := newMemberRig(t, "groups:\n  g:\n    logins: [ada@example.com]\n    allow: [{api: desk.view, sessions: [\"lead-*\"]}, {api: desk.send, sessions: [lead-docs]}]\n")
	rec := m.do(opIP, "GET", fleetapi.PathAccessExplain+"?login=ada@example.com", "")
	for _, want := range []string{`"api":"desk.send"`, "sessions: lead-docs", "sessions: lead-*", "a shell as the OS user"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("explain lacks %q: %s", want, rec.Body)
		}
	}
}

// desk.create starts what one entry allows in full, and what it starts is no chat session of anybody's.
func TestDeskCreateAndEnd(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	yaml := func(more string) {
		c.yaml(fmt.Sprintf(`groups:
  g:
    logins: [friend@example.com]
    user: builder
    allow:
      - {api: desk.create, sessions: ["job-*"], dirs: [%q], models: [opus], open: 1}
      - {api: desk.end, sessions: ["job-*"]}
%s`, c.root, more))
	}
	yaml("")
	body := func(name, dir, model, more string) string {
		return fmt.Sprintf(`{"name":%q,"dir":%q,"model":%q%s}`, name, dir, model, more)
	}
	for name, k := range map[string]struct {
		body string
		want int
	}{
		"another name":     {body("lead-shop", c.root, "opus", ""), 403},
		"another folder":   {body("job-1", "/", "opus", ""), 403},
		"no such folder":   {body("job-1", c.root+"/none", "opus", ""), 403},
		"another model":    {body("job-1", c.root, "sonnet", ""), 403},
		"no model":         {body("job-1", c.root, "", ""), 400},
		"flags for one":    {body("job-1", c.root, "opus --x", ""), 400},
		"a lead's title":   {body("job-1", c.root, "opus", `,"title":"Lead shop"`), 400},
		"a chat session":   {fmt.Sprintf(`{"dir":%q}`, c.root), 403},
		"fleetd's own ids": {body("agent-1", c.root, "opus", ""), 400},
	} {
		if rec := c.do(friendIP, "POST", chats, k.body); rec.Code != k.want {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, k.want)
		}
	}
	if did := c.f.did(); len(did) > 0 {
		t.Fatalf("did %q", did)
	}
	if rec := c.do(friendIP, "POST", chats, body("job-1", c.root, "opus", `,"text":"go"`)); rec.Code != 200 || c.f.lastSaid() != "[friend@example.com] go" {
		t.Fatalf("%d %s, said %q", rec.Code, rec.Body, c.f.lastSaid())
	}
	m := c.f.made[len(c.f.made)-1]
	if m.Name != "job-1" || !m.Exact || m.User != "builder" || m.Owner != "friend@example.com" || len(m.Groups) > 0 || m.Command != deskCommand+" --model opus" {
		t.Errorf("made %+v", m)
	}
	if rec := c.do(friendIP, "POST", chats, body("job-2", c.root, "opus", "")); rec.Code != http.StatusTooManyRequests {
		t.Errorf("one too many: %d %s", rec.Code, rec.Body)
	}
	if rec := c.do(friendIP, "GET", chats+"/job-1", ""); rec.Code != 403 {
		t.Errorf("read without desk.view: %d", rec.Code)
	}
	if rec := c.do(friendIP, "DELETE", chats+"/desk-1", ""); rec.Code != 404 {
		t.Errorf("end outside: %d", rec.Code)
	}
	// The right to chat with one's own sessions is not one to this.
	c.yaml(c.groups())
	if rec := c.do(friendIP, "GET", chats+"/job-1", ""); rec.Code != 404 {
		t.Errorf("by access: %d", rec.Code)
	}
	yaml("")
	if rec := c.do(friendIP, "DELETE", chats+"/job-1", ""); rec.Code != 200 {
		t.Errorf("end: %d %s", rec.Code, rec.Body)
	}
	// Whose account it runs as must be said.
	c.yaml("groups:\n  g:\n    logins: [friend@example.com]\n    allow: [{api: desk.create, sessions: [a], dirs: [/srv]}]\n")
	c.do(friendIP, "GET", chats, "")
	if w := c.g.Warning(); !strings.Contains(w, "as_operator") {
		t.Errorf("no user: %q", w)
	}
}

type boardFake struct{ *memberFake }

func (boardFake) Status(now time.Time) []daemon.Row {
	return []daemon.Row{
		{Agent: "agent-01", State: "working", Task: "20260102-fix-the-cart-0a1b"},
		{Agent: "agent-02", State: "idle", IdleS: 60},
		{Agent: "agent-07", State: "working", Task: "T-shop"},
	}
}

func (boardFake) Tasks(bool, string, string, int) ([]ledger.Task, error) {
	at := time.Unix(1700000000, 0).UTC()
	return []ledger.Task{{ID: "20260102-fix-the-cart-0a1b", Agent: "agent-01", Repo: "web", Assigned: at}, {ID: "T-shop", Agent: "agent-07", Repo: "shop", Assigned: at}}, nil
}

func (boardFake) ProjectList(bool) ([]fleetapi.ProjectSummary, error) {
	return []fleetapi.ProjectSummary{{ID: "shop"}}, nil
}

func (boardFake) ProjectDetail(string) (*fleetapi.ProjectDetail, error) {
	return &fleetapi.ProjectDetail{Tasks: []fleetapi.PlanTask{{ID: "p1", Task: "T-shop", Title: "The till", Brief: "secret words"}}}, nil
}

func TestBoard(t *testing.T) {
	t.Parallel()
	for limits, want := range map[string]string{
		"":                       "agent-01 fix the cart web  | agent-02    | agent-07 The till shop shop",
		`, agents: ["agent-07"]`: "agent-07 The till shop shop",
		`, projects: [shop]`:     "agent-01    | agent-02    | agent-07 The till shop shop",
	} {
		m := newMemberRig(t, "groups:\n  g:\n    logins: [ada@example.com]\n    allow: [{api: fleet.board"+limits+"}]\n")
		m.api = Handler(WithAccess(boardFake{m.f}, m.g), Tokens{Full: "full"}, nil)
		m.h = rigListener(m)
		rec := m.do(adaIP, "GET", fleetapi.PathBoard, "")
		var b fleetapi.Board
		if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil || rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		var got []string
		for _, r := range b.Agents {
			got = append(got, fmt.Sprintf("%s %s %s %s", r.Name, r.Title, r.Repo, r.Project))
		}
		if s := strings.Join(got, " | "); s != want {
			t.Errorf("%q: %q, want %q", limits, s, want)
		}
		if strings.Contains(rec.Body.String(), "secret words") {
			t.Errorf("a brief: %s", rec.Body)
		}
		if rec := m.do(bobIP, "GET", fleetapi.PathBoard, ""); rec.Code != 403 {
			t.Errorf("without the right: %d", rec.Code)
		}
	}
}
