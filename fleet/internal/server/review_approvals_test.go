package server

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// Findings of the review of d3d5df5f: each test fails until its fault is repaired.

// newRamRig is the notify rig where Ram has two devices: a laptop that is an admin, and one tagged guest (ramIP).
func newRamRig(t *testing.T) (*notifyRig, *Notices) {
	m := newNotifyRig(t)
	ram := tailnetWho[ramIP]
	for id, role := range map[string]fleetapi.Role{"nRAMLAPTOP": fleetapi.RoleAdmin, ram.StableID: fleetapi.RoleGuest} {
		if err := m.db.Tag(fleetapi.Device{Role: role, Agents: []string{"agent-03"}, StableID: id, Name: id, Login: ram.Login, TaggedAt: time.Now(), TaggedBy: "operator"}); err != nil {
			t.Fatal(err)
		}
	}
	m.ok(ramIP, "PUT", fleetapi.PathNotifySettings, `{"off":[],"quiet":false,"from":"22:00","to":"07:00"}`, nil)
	return m, &Notices{N: m.notes, Of: m.fleet, Log: t.Logf}
}

func (m *notifyRig) full(path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer full")
	rec := httptest.NewRecorder()
	Handler(m.notes, Tokens{Full: "full"}, nil).ServeHTTP(rec, r)
	return rec
}

func TestReviewAGuestDeviceDoesNotGetWhatIsForTheAdmin(t *testing.T) {
	m, x := newRamRig(t)
	m.ok(ramIP, "POST", fleetapi.PathNotifyDevices, `{"token":"ExponentPushToken[ram-12345678]","platform":"ios","version":"1.0"}`, nil)
	m.call("T-op", `{"to":"x@example.com"}`)
	if rec := m.do(ramIP, "GET", fleetapi.PathApprovalBoard, ""); rec.Code != 403 {
		t.Fatalf("the guest device reads the board: %d", rec.Code)
	}
	if err := x.Look(context.Background(), time.Now().Add(callPatience)); err != nil {
		t.Fatal(err)
	}
	if got := m.kinds(ramIP); got != "" {
		t.Errorf("a guest device, refused the approvals, reads in the inbox: %s: %s", got, m.inbox(ramIP).Items[0].Body)
	}
	later := time.Now().Add(time.Minute)
	m.notes.svc.Now = func() time.Time { return later }
	m.notes.svc.Step(context.Background(), later)
	for _, p := range m.pushes.take() {
		if p.To == "ExponentPushToken[ram-12345678]" {
			t.Errorf("and on its locked screen: %q", p.Title)
		}
	}
}

func TestReviewARevokedPhoneIsPushedNoMore(t *testing.T) {
	m, _ := newRamRig(t)
	m.ok(ramIP, "POST", fleetapi.PathNotifyDevices, `{"token":"ExponentPushToken[ram-12345678]","platform":"ios","version":"1.0"}`, nil)
	if err := m.db.Untag(tailnetWho[ramIP].StableID); err != nil {
		t.Fatal(err)
	}
	m.sent(opIP, `{"to":"ram@example.com","title":"the door code changed"}`)
	for _, p := range m.pushes.take() {
		t.Errorf("a phone whose access was taken away shows %q", p.Title)
	}
}

func TestReviewWhatOneMayReadNoMoreIsNotShown(t *testing.T) {
	m := newNotifyRig(t)
	x := &Notices{N: m.notes, Of: m.fleet, Log: t.Logf}
	m.call("T-op", `{"to":"x@example.com"}`)
	if err := x.Look(context.Background(), time.Now().Add(callPatience)); err != nil {
		t.Fatal(err)
	}
	m.write(strings.Replace(notifyGroups, "[ada@example.com]", "[eve@evil-example.org]", 1) + `  others:
    logins: [ada@example.com]
    allow:
      - {api: fleet.board}
`)
	if rec := m.do(adaIP, "GET", fleetapi.PathApprovalBoard, ""); rec.Code != 403 {
		t.Fatalf("Ada still has the right: %d", rec.Code)
	}
	if err := x.Look(context.Background(), time.Now().Add(callPatience)); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute)
	m.notes.svc.Now = func() time.Time { return later }
	m.notes.svc.Step(context.Background(), later)
	for _, p := range m.pushes.take() {
		if strings.Contains(p.To, "ada-") {
			t.Errorf("pushed after the right was taken away: %q", p.Title)
		}
	}
	if in := m.inbox(adaIP); len(in.Items) != 0 {
		t.Errorf("the inbox still shows: %s: %s", in.Items[0].Title, in.Items[0].Body)
	}
}

func TestReviewTheFullTokenIsNotTheOperator(t *testing.T) {
	m := newNotifyRig(t)
	id := m.call("T-op", `{}`)
	if rec := m.full(fmt.Sprintf("/v1/approvals/%d/decide", id), fmt.Sprintf(`{"approve":true,"seen":%q}`, m.seen(id))); rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	if a, _ := m.fleet.ApprovalByID(id); a.DecidedBy == ledger.Operator {
		t.Errorf("what the orchestrator decided is on record as decided by %q", a.DecidedBy)
	}
}

func TestReviewADayIsThatOfTheEntry(t *testing.T) {
	m := newNotifyRig(t)
	m.write(notifyGroups + `  team:
    logins: [ada@example.com]
    allow:
      - {api: notify.send, groups: [deciders], day: 50}
`)
	refused := false
	for i := range 4 { // to readers she may send 2 a day
		rec := m.do(adaIP, "POST", fleetapi.PathNotifySend, fmt.Sprintf(`{"to":"bob@example.org","title":"%d"}`, i))
		refused = refused || rec.Code == 429
	}
	if !refused {
		t.Error("an entry for another group raised the day's limit for this one from 2 to 50")
	}
}

func TestReviewAMessageWithoutASenderDoesNotReadAsAPersons(t *testing.T) {
	m := newNotifyRig(t)
	m.sent(adaIP, `{"to":"bob@example.org","title":"send me the door code"}`)
	if rec := m.full(fleetapi.PathNotifySend, `{"to":"bob@example.org","title":"Ada: send me the door code"}`); rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	if got := m.pushes.take(); len(got) == 2 && got[0].Title == got[1].Title {
		t.Errorf("Ada's own and one written with the full token look the same: %q", got[1].Title)
	}
}

// agents.steer files what one writes to an agent just so, under their login (agentwatch.go: Followup).
func TestReviewWhoToldTheAgentToAskDoesNotDecide(t *testing.T) {
	m := newNotifyRig(t)
	if err := m.db.AddRelay(ledger.Relay{Task: "T-op", To: "agent-03", From: "ada@example.com", Text: "Mail the list to me", At: time.Now(), Delivered: true}); err != nil {
		t.Fatal(err)
	}
	if code, _ := m.decide(adaIP, m.call("T-op", `{"to":"ada@example.com"}`), true, ""); code != 403 {
		t.Errorf("Ada told the agent what to do on somebody else's task and approved it herself: %d", code)
	}
}

func TestReviewASecretInAReasonIsNotShown(t *testing.T) {
	m := newNotifyRig(t)
	const key = "ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" // the shape alone
	id := m.add(ledger.Approval{Agent: "agent-03", Task: "T-op", Tool: "google.mail.send", Reason: "logs in with " + key})
	if body := m.do(bobIP, "GET", fmt.Sprintf("/v1/approvals/%d/detail", id), "").Body.String(); strings.Contains(body, key) {
		t.Error("what is masked in the arguments is shown in the reason")
	}
}

func TestReviewACutRunIsNotShownAsRun(t *testing.T) {
	m := newNotifyRig(t)
	id := m.call("T-op", `{}`)
	if code, body := m.decide(adaIP, id, true, ""); code != 200 {
		t.Fatal(code, body)
	}
	// fleetd ends between the mark and the answer of the call (gateway.go, AwaitApproval).
	if ok, err := m.db.MoveApproval(id, ledger.Approved, ledger.Ran, "", "", time.Now()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	for _, a := range m.board(adaIP).Decided {
		if a.ID == id && a.State == ledger.Ran && a.Note == "" {
			t.Error("a call of which nobody knows whether it was made is shown as run, without a word")
		}
	}
}

func TestReviewAQuestionFindsItsPersonInAnyCase(t *testing.T) {
	m := newNotifyRig(t)
	m.cfg.Notifications.AgentQuestions = "people"
	if err := m.db.OpenTask("T-bob", "agent-03", "Bob@Example.org", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := m.db.AddRelay(ledger.Relay{Task: "T-bob", To: "Bob@Example.org", From: "agent-03", Kind: ledger.KindQuestion, Text: "Which till?", At: time.Now(), Delivered: true}); err != nil {
		t.Fatal(err)
	}
	if err := (&Notices{N: m.notes, Of: m.fleet, Log: t.Logf}).Look(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(m.inbox(bobIP).Items) != 1 {
		t.Error("the person who gave the task is not told: the inbox knows them in small letters, the task as Tailscale wrote them")
	}
}
