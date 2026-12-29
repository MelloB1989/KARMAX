package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/notify"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

const approvalGroups = `groups:
  deciders:
    logins: [ada@example.com]
    allow:
      - {api: approvals.view}
      - {api: approvals.decide, kinds: [karmax, merge], agents: [agent-03, lead-shop]}
  lookers:
    logins: [bob@example.org]
    allow:
      - {api: approvals.view, projects: [shop]}
      - {api: approvals.decide, kinds: ["*"], projects: [other]}
`

type approvalRig struct {
	cfg   *config.Config
	t     *testing.T
	fleet *daemon.Fleet
	db    *ledger.DB
	h     http.Handler
	file  string
	told  *toldNotify
	notes *Notifier
}

// toldNotify is the operator's chat.
type toldNotify struct{ texts chan string }

func (n *toldNotify) Notify(_ context.Context, text string) error {
	n.texts <- text
	return nil
}

func newApprovalRig(t *testing.T, yaml string) *approvalRig {
	t.Helper()
	cfg, err := config.Parse([]byte(gatewayYAML))
	if err != nil {
		t.Fatal(err)
	}
	m := &approvalRig{cfg: cfg, t: t, db: openLedger(t, filepath.Join(t.TempDir(), "fleet.db")), file: filepath.Join(t.TempDir(), custom.File), told: &toldNotify{make(chan string, 20)}}
	box := &orchBox{}
	if m.fleet, err = daemon.New(cfg, m.db, func(string) daemon.Box { return box }, nil, m.told); err != nil {
		t.Fatal(err)
	}
	m.fleet.Karmax = outbound.Karmax{}
	for task, by := range map[string]string{"T-op": "operator", "T-ada": "ada@example.com"} {
		if err := m.db.OpenTask(task, "agent-03", by, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	m.write(yaml)
	d := tagDevices(t)
	g := &Groups{Path: m.file, Moved: d.moved.fire}
	m.notes = WithNotify(WithAccess(m.fleet, g), &notify.Service{DB: m.db}, g)
	api := Handler(m.notes, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	who := fakeWho{
		adaIP: {Login: "ada@example.com", Name: "Ada", Node: "ada.tail1234.ts.net", StableID: "nADA"},
		bobIP: {Login: "bob@example.org", Name: "Bob", Node: "bob.tail1234.ts.net", StableID: "nBOB"},
		eveIP: {Login: "eve@evil-example.org", Node: "eve.tail1234.ts.net", StableID: "nEVE"},
	}
	for ip, w := range tailnetWho {
		who[ip] = w
	}
	m.h = Tailnet(api, who, d, &config.Tailnet{Listen: "100.64.0.1:7878", Dist: t.TempDir()}, WithGroups(g))
	return m
}

func (m *approvalRig) write(yaml string) {
	m.t.Helper()
	if err := os.WriteFile(m.file, []byte(yaml), 0o600); err != nil {
		m.t.Fatal(err)
	}
}

func (m *approvalRig) add(a ledger.Approval) int64 {
	m.t.Helper()
	a.At = time.Now()
	if a.Expires.IsZero() {
		a.Expires = a.At.Add(time.Hour)
	}
	id, err := m.db.AddApproval(a)
	if err != nil {
		m.t.Fatal(err)
	}
	return id
}

func (m *approvalRig) call(task, args string) int64 {
	return m.add(ledger.Approval{Agent: "agent-03", Task: task, Tool: "google.mail.send", Args: json.RawMessage(args), Reason: "the report is due"})
}

func (m *approvalRig) gate(kind, project string) int64 {
	return m.add(ledger.Approval{Agent: "lead-" + project, Tool: "merge", Args: json.RawMessage(`{"head":"abc"}`), Reason: "Merge x into main", Kind: kind, Project: project, Ref: "999", Head: "abc"})
}

func (m *approvalRig) do(ip, method, path, body string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://100.64.0.1:7878"+path, strings.NewReader(body))
	r.RemoteAddr = ip + ":40000"
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	m.h.ServeHTTP(rec, r)
	return rec
}

func (m *approvalRig) board(ip string) (b fleetapi.ApprovalBoard) {
	m.t.Helper()
	rec := m.do(ip, "GET", fleetapi.PathApprovalBoard, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil || rec.Code != 200 {
		m.t.Fatalf("board of %s: %d %s", ip, rec.Code, rec.Body)
	}
	return b
}

func (m *approvalRig) seen(id int64) string {
	m.t.Helper()
	a, err := m.fleet.ApprovalByID(id)
	if err != nil {
		m.t.Fatal(err)
	}
	return m.fleet.ApprovalView(a, daemon.Decider{}).Seen
}

// decide is a decision on the version as it is now, and the answer's code.
func (m *approvalRig) decide(ip string, id int64, approve bool, more string) (int, string) {
	m.t.Helper()
	rec := m.do(ip, "POST", fmt.Sprintf("/v1/approvals/%d/decide", id), fmt.Sprintf(`{"approve":%v,"seen":%q%s}`, approve, m.seen(id), more))
	return rec.Code, rec.Body.String()
}

func TestAMemberSeesAndDecidesWhatTheEntryNames(t *testing.T) {
	t.Parallel()
	m := newApprovalRig(t, approvalGroups)
	mail := m.call("T-op", `{"to":"ram@example.com","n":12345678901234567890,"api_key":"abc","body":"Bearer abcdefghijklmnop"}`)
	m.gate(ledger.ApprovalMerge, "shop")
	view := m.add(ledger.Approval{Agent: "lead-other", Tool: "view.command", Args: json.RawMessage(`{"view":"v","argv":["make","x"],"dir":"other"}`), Kind: ledger.ApprovalView, Project: "other", Ref: "h"})

	b := m.board(adaIP)
	if len(b.Open) != 3 || !b.Open[0].MayDecide || !b.Open[1].MayDecide || b.Open[2].MayDecide || b.Open[2].WhyNot == "" || !strings.Contains(b.Open[2].Title, "make x") {
		t.Fatalf("Ada's board: %+v", b.Open)
	}
	args := string(b.Open[0].Args)
	if !b.Open[0].Masked || strings.Contains(args, "abc") || !strings.Contains(args, "12345678901234567890") || !strings.Contains(args, "ram@example.com") {
		t.Errorf("arguments: %s", args)
	}
	if b := m.board(bobIP); len(b.Open) != 1 || b.Open[0].Project != "shop" || b.Open[0].MayDecide {
		t.Errorf("Bob's board: %+v", b.Open)
	}
	// Bob: one he does not see is refused as one that is not there, "*" is not the command on the host.
	for _, id := range []int64{mail, view, 4711} {
		if rec := m.do(bobIP, "GET", fmt.Sprintf("/v1/approvals/%d/detail", id), ""); rec.Code != 403 || !strings.Contains(rec.Body.String(), "of yours") {
			t.Errorf("approval %d for Bob: %d %s", id, rec.Code, rec.Body)
		}
	}
	m.write(strings.ReplaceAll(approvalGroups, "approvals.view, projects: [shop]", "approvals.view"))
	if code, text := m.decide(bobIP, view, true, ""); code != 403 {
		t.Errorf("a pattern gave the command on the host: %d %s", code, text)
	}
	if code, text := m.decide(adaIP, view, true, ""); code != 403 {
		t.Errorf("a kind the entry does not name: %d %s", code, text)
	}
	for ip, want := range map[string]int{eveIP: 403, ramIP: 403} {
		if rec := m.do(ip, "GET", fleetapi.PathApprovalBoard, ""); rec.Code != want {
			t.Errorf("%s: %d", ip, rec.Code)
		}
	}
}

func TestADecisionIsOneAndSaysWhoMadeIt(t *testing.T) {
	t.Parallel()
	m := newApprovalRig(t, approvalGroups)
	id := m.call("T-op", `{}`)
	path := fmt.Sprintf("/v1/approvals/%d/decide", id)
	for body, want := range map[string]int{
		`{"approve":true}`: 400, `{"seen":"x"}`: 400, `{"approve":true,"seen":"old"}`: 409,
		fmt.Sprintf(`{"approve":false,"seen":%q,"reason":"  "}`, m.seen(id)): 400,
	} {
		if rec := m.do(adaIP, "POST", path, body); rec.Code != want {
			t.Errorf("%s: %d %s, want %d", body, rec.Code, rec.Body, want)
		}
	}
	for range 2 { // the same press twice
		if code, text := m.decide(adaIP, id, true, ""); code != 200 || !strings.Contains(text, `"name":"Ada"`) || !strings.Contains(text, `"login":"ada@example.com"`) {
			t.Fatalf("approve: %d %s", code, text)
		}
	}
	if code, text := m.decide(adaIP, id, false, `,"reason":"no"`); code != 409 {
		t.Errorf("another decision: %d %s", code, text)
	}
	no := m.call("T-op", `{}`)
	if code, text := m.decide(adaIP, no, false, `,"reason":"wrong person"`); code != 200 {
		t.Fatalf("deny: %d %s", code, text)
	}
	_, err := m.fleet.AwaitApproval(context.Background(), daemon.Requester{Name: "agent-03", Task: "T-op"}, no)
	if err == nil || !strings.Contains(err.Error(), "Ada (ada@example.com)") || !strings.Contains(err.Error(), "wrong person") {
		t.Errorf("what the agent is told: %v", err)
	}
	if b := m.board(adaIP); len(b.Open) != 0 || len(b.Decided) != 2 || b.Decided[0].DecidedBy.Name != "Ada" {
		t.Errorf("the decided ones: %+v", b)
	}
}

func TestNobodyDecidesOnTheirOwnRequest(t *testing.T) {
	t.Parallel()
	m := newApprovalRig(t, strings.ReplaceAll(approvalGroups, ", agents: [agent-03, lead-shop]", ""))
	for name, a := range map[string]ledger.Approval{
		"an agent on their task": {Agent: "agent-03", Task: "T-ada", Tool: "google.mail.send"},
		"they themselves":        {Agent: "ada@example.com", Tool: "google.mail.send"},
		"a session with the full token, which may be theirs": {Agent: "cc-1234", Tool: "google.mail.send"},
	} {
		if code, text := m.decide(adaIP, m.add(a), true, ""); code != 403 {
			t.Errorf("%s: %d %s", name, code, text)
		}
	}
}

func TestAGateStillTakesTheOperatorsCode(t *testing.T) {
	t.Parallel()
	m := newApprovalRig(t, approvalGroups)
	id := m.gate(ledger.ApprovalMerge, "shop")
	if code, text := m.decide(adaIP, id, true, ""); code != 403 || !strings.Contains(text, "code") {
		t.Fatalf("without the code: %d %s", code, text)
	}
	if a, _ := m.fleet.ApprovalByID(id); a.State != ledger.Pending {
		t.Fatalf("it is %s", a.State)
	}
	if text := <-m.told.texts; !strings.Contains(text, "code") {
		t.Errorf("the operator's chat: %s", text)
	}
	if code, text := m.decide(adaIP, id, false, `,"reason":"not now"`); code != 200 {
		t.Errorf("a no takes none: %d %s", code, text)
	}
}

func TestTheBoardIsHeldUntilSomethingChanges(t *testing.T) {
	t.Parallel()
	m := newApprovalRig(t, approvalGroups)
	id := m.call("T-op", `{}`)
	tag := m.do(adaIP, "GET", fleetapi.PathApprovalBoard, "").Header().Get("ETag")
	if rec := m.do(adaIP, "GET", fleetapi.PathApprovalBoard+"?wait=10ms", "", "If-None-Match", tag); tag == "" || rec.Code != 304 {
		t.Fatalf("nothing new: %q %d", tag, rec.Code)
	}
	got := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		got <- m.do(adaIP, "GET", fleetapi.PathApprovalBoard+"?wait=30s", "", "If-None-Match", tag)
	}()
	select {
	case rec := <-got:
		t.Fatalf("not held: %d", rec.Code)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := m.fleet.Decide(id, "", false, true, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	select {
	case rec := <-got:
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"approved"`) {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a decision did not reach the held board")
	}
}

func TestTheOperatorsSideSeesAll(t *testing.T) {
	t.Parallel()
	m := newApprovalRig(t, approvalGroups)
	call, gate := m.call("T-op", `{}`), m.gate(ledger.ApprovalMerge, "shop")
	full := func(path, body string) *httptest.ResponseRecorder { // the full token: the orchestrator
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer full")
		rec := httptest.NewRecorder()
		Handler(m.fleet, Tokens{Full: "full"}, nil).ServeHTTP(rec, r)
		return rec
	}
	for id, want := range map[int64]int{call: 200, gate: 403} {
		if rec := full(fmt.Sprintf("/v1/approvals/%d/decide", id), fmt.Sprintf(`{"approve":true,"seen":%q}`, m.seen(id))); rec.Code != want {
			t.Errorf("the full token on %d: %d %s", id, rec.Code, rec.Body)
		}
	}
}

func TestOneWhoMayOnlyLookIsNotOfferedTheDecision(t *testing.T) {
	m := newApprovalRig(t, "groups:\n  lookers:\n    logins: [bob@example.org]\n    allow: [{api: approvals.view}]\n")
	id := m.call("T-op", `{"to":"x@example.com"}`)
	if b := m.board(bobIP); len(b.Open) != 1 || b.Open[0].MayDecide || b.Open[0].WhyNot == "" {
		t.Errorf("the board: %+v", b.Open)
	}
	if code, body := m.decide(bobIP, id, true, ""); code != 403 {
		t.Errorf("decided: %d %s", code, body)
	}
}
