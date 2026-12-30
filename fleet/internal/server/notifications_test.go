package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/notify"
)

const notifyGroups = `profiles:
  helpdesk: {agents: [agent-05]}
groups:
  deciders:
    logins: [ada@example.com]
    access: [chat.view, chat.send]
    as_operator: true
    allow:
      - {api: approvals.view}
      - {api: approvals.decide, kinds: [karmax, merge]}
      - {api: notify.send, groups: [readers], day: 2}
  readers:
    logins: [bob@example.org, asha@example.com, asha@example.org]
    allow:
      - {api: approvals.view}
      - {api: releases.view}
      - {api: agents.chat, profiles: [helpdesk]}
`

// pushes is Expo's service on this machine: what it was sent.
type pushes struct {
	sync.Mutex
	got []notify.Message
}

func (p *pushes) take() []notify.Message {
	p.Lock()
	defer p.Unlock()
	out := p.got
	p.got = nil
	return out
}

type notifyRig struct {
	*approvalRig
	pushes *pushes
}

// newNotifyRig is a fleet with an admin device (op), Ada and Bob, who signed in and have an iPhone each, and two Ashas who have not.
func newNotifyRig(t *testing.T) *notifyRig {
	m := &notifyRig{newApprovalRig(t, notifyGroups), &pushes{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in []notify.Message
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		m.pushes.Lock()
		defer m.pushes.Unlock()
		out := []map[string]string{}
		for range in {
			out = append(out, map[string]string{"status": "ok", "id": fmt.Sprint("t", len(m.pushes.got), len(out))})
		}
		m.pushes.got = append(m.pushes.got, in...)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
	}))
	t.Cleanup(srv.Close)
	m.notes.svc.Push = &notify.Expo{URL: srv.URL}
	op := tailnetWho[opIP]
	if err := m.db.Tag(fleetapi.Device{Role: fleetapi.RoleAdmin, StableID: op.StableID, Name: op.Node, Login: op.Login, TaggedAt: time.Now(), TaggedBy: "operator"}); err != nil {
		t.Fatal(err)
	}
	for ip, name := range map[string]string{adaIP: "ada", bobIP: "bob"} {
		m.ok(ip, "POST", fleetapi.PathNotifyDevices, fmt.Sprintf(`{"token":"ExponentPushToken[%s-12345678]","platform":"ios","version":"1.0"}`, name), nil)
		m.ok(ip, "PUT", fleetapi.PathNotifySettings, `{"off":[],"quiet":false,"from":"22:00","to":"07:00"}`, nil)
	}
	return m
}

func (m *notifyRig) ok(ip, method, path, body string, out any) {
	m.t.Helper()
	rec := m.do(ip, method, path, body)
	if rec.Code != 200 {
		m.t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			m.t.Fatal(err)
		}
	}
}

func (m *notifyRig) inbox(ip string) (in fleetapi.Inbox) {
	m.t.Helper()
	m.ok(ip, "GET", fleetapi.PathNotifications, "", &in)
	return in
}

// kinds are the kinds and titles of an inbox, the newest first.
func (m *notifyRig) kinds(ip string) string {
	m.t.Helper()
	var out []string
	for _, n := range m.inbox(ip).Items {
		s := n.Kind + ": " + n.Title
		if !n.Read.IsZero() {
			s += " (read)"
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func (m *notifyRig) sent(ip, body string) (r fleetapi.NotifyResult) {
	m.t.Helper()
	m.ok(ip, "POST", fleetapi.PathNotifySend, body, &r)
	return r
}

func TestNotificationsAreAPersonsOwn(t *testing.T) {
	m := newNotifyRig(t)
	var ds []fleetapi.NotifyDevice
	m.ok(adaIP, "GET", fleetapi.PathNotifyDevices, "", &ds)
	if len(ds) != 1 || ds[0].Platform != "ios" || ds[0].Version != "1.0" {
		t.Fatalf("Ada's devices: %+v", ds)
	}
	if rec := m.do(bobIP, "DELETE", fleetapi.PathNotifyDevices+"/"+ds[0].ID, ""); rec.Code != 404 {
		t.Errorf("Bob signs Ada's phone out: %d", rec.Code)
	}
	m.sent(opIP, `{"to":"ada@example.com","title":"for Ada","body":"only"}`)
	in := m.inbox(adaIP)
	if in.Unread != 1 || in.Items[0].Body != "only" || in.Items[0].From.Login != "op@example.com" {
		t.Fatalf("Ada's inbox: %+v", in)
	}
	if got := m.inbox(bobIP); len(got.Items) != 0 {
		t.Fatalf("Bob reads Ada's: %+v", got)
	}
	m.ok(bobIP, "POST", fleetapi.PathNotifyRead, fmt.Sprintf(`{"ids":[%d]}`, in.Items[0].ID), nil)
	if m.inbox(adaIP).Unread != 1 {
		t.Error("Bob marked Ada's as read")
	}
	m.ok(adaIP, "POST", fleetapi.PathNotifyRead, fmt.Sprintf(`{"upto":%d}`, in.Items[0].ID), nil)
	if m.inbox(adaIP).Unread != 0 {
		t.Error("still unread")
	}
	m.ok(adaIP, "DELETE", fleetapi.PathNotifyDevices+"/"+ds[0].ID, "", nil)
	if m.ok(adaIP, "GET", fleetapi.PathNotifyDevices, "", &ds); len(ds) != 0 {
		t.Errorf("signed out, and still there: %+v", ds)
	}
	// Nobody without rights, and no token, has an inbox.
	if rec := m.do(eveIP, "GET", fleetapi.PathNotifications, ""); rec.Code != 403 {
		t.Errorf("a stranger: %d", rec.Code)
	}
	r := httptest.NewRequest("GET", fleetapi.PathNotifications, nil)
	r.Header.Set("Authorization", "Bearer full")
	rec := httptest.NewRecorder()
	Handler(m.notes, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil).ServeHTTP(rec, r)
	if rec.Code != 403 {
		t.Errorf("the full token: %d %s", rec.Code, rec.Body)
	}
}

// A phone that another person, or another tailnet device, uses now has its old push token still.
func TestAPhoneThatChangedHandsTakesNobodyElsesNotifications(t *testing.T) {
	const adas = `"ExponentPushToken[ada-12345678]"`
	devices := func(m *notifyRig, login string) []ledger.NotifyDevice {
		t.Helper()
		l, err := m.db.NotifyDevices(login)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	register := `{"token":` + adas + `,"platform":"ios","version":"1.0"}`

	t.Run("registering takes it over at once", func(t *testing.T) {
		m := newNotifyRig(t)
		old := devices(m, "ada@example.com")
		var got fleetapi.NotifyDevice
		m.ok(bobIP, "POST", fleetapi.PathNotifyDevices, register, &got)
		if l := devices(m, "ada@example.com"); len(l) != 0 {
			t.Errorf("Ada has it still: %+v", l)
		}
		if l := devices(m, "bob@example.org"); len(l) != 2 {
			t.Errorf("Bob's: %+v", l)
		}
		if len(old) != 1 || got.ID == old[0].ID {
			t.Errorf("Bob is told Ada's id %q: %+v", got.ID, old)
		}
		if rec := m.do(adaIP, "DELETE", fleetapi.PathNotifyDevices+"/"+old[0].ID, ""); rec.Code != 404 {
			t.Errorf("the old id ends Bob's: %d", rec.Code)
		}
	})

	t.Run("the same login on another tailnet device", func(t *testing.T) {
		m := newNotifyRig(t)
		d := devices(m, "ada@example.com")[0]
		d.StableID = "nBEFORE"
		if _, err := m.db.PutNotifyDevice(d, 10, time.Now()); err != nil {
			t.Fatal(err)
		}
		m.ok(adaIP, "POST", fleetapi.PathNotifyDevices, register, nil)
		if l := devices(m, "ada@example.com"); len(l) != 1 || l[0].StableID == "nBEFORE" {
			t.Errorf("Ada's: %+v", l)
		}
	})

	t.Run("the token ends it, whoever's it is", func(t *testing.T) {
		m := newNotifyRig(t)
		known := m.do(bobIP, "DELETE", fleetapi.PathNotifyDevices, `{"token":`+adas+`}`)
		if l := devices(m, "ada@example.com"); len(l) != 0 {
			t.Errorf("Ada has it still: %+v", l)
		}
		if l := devices(m, "bob@example.org"); len(l) != 1 {
			t.Errorf("Bob's own went too: %+v", l)
		}
		unknown := m.do(bobIP, "DELETE", fleetapi.PathNotifyDevices, `{"token":"ExponentPushToken[nobodys-12345678]"}`)
		if known.Code != 200 || known.Code != unknown.Code || known.Body.String() != unknown.Body.String() {
			t.Errorf("a known token: %d %s, an unknown one: %d %s", known.Code, known.Body, unknown.Code, unknown.Body)
		}
	})

	t.Run("nothing goes without a token, or for a stranger", func(t *testing.T) {
		m := newNotifyRig(t)
		for _, body := range []string{"", "{}", `{"token":""}`, `{"token":"%"}`} {
			if rec := m.do(bobIP, "DELETE", fleetapi.PathNotifyDevices, body); rec.Code != 400 {
				t.Errorf("%q: %d %s", body, rec.Code, rec.Body)
			}
		}
		if rec := m.do(eveIP, "DELETE", fleetapi.PathNotifyDevices, `{"token":`+adas+`}`); rec.Code != 403 {
			t.Errorf("a stranger: %d %s", rec.Code, rec.Body)
		}
		if l := devices(m, ""); len(l) != 2 {
			t.Errorf("registered: %+v", l)
		}
	})
}

func TestAMessageGoesToTheOneWhoIsMeant(t *testing.T) {
	m := newNotifyRig(t)
	if r := m.sent(opIP, `{"to":"Bob","title":"hi"}`); r.Outcome != fleetapi.NotifySent || len(r.To) != 1 || r.To[0].Login != "bob@example.org" || r.To[0].Devices != 1 {
		t.Fatalf("%+v", r)
	}
	if got := m.pushes.take(); len(got) != 1 || got[0].Body != "" || !strings.HasSuffix(got[0].Title, ": hi") {
		t.Fatalf("pushed %+v", got)
	}
	if r := m.sent(opIP, `{"to":"asha@example.com","title":"hi"}`); r.Outcome != fleetapi.NotifySent || r.To[0].Devices != 0 || !strings.Contains(r.Text, "only in the app's inbox") {
		t.Fatalf("one with no device: %+v", r)
	}
	for _, p := range []ledger.NotifyPerson{{Login: "asha@example.com", Name: "Asha Rao"}, {Login: "asha@example.org", Name: "Asha Iyer"}, {Login: "left@example.com", Name: "Left"}} {
		if err := m.db.SawPerson(p, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if r := m.sent(opIP, `{"to":"asha","title":"hi"}`); r.Outcome != fleetapi.NotifySeveral || len(r.Fits) != 2 || len(r.To) != 0 {
		t.Fatalf("two fit: %+v", r)
	}
	for _, to := range []string{"nobody", "left@example.com", "eve@evil-example.org"} {
		if r := m.sent(opIP, fmt.Sprintf(`{"to":%q,"title":"hi"}`, to)); r.Outcome != fleetapi.NotifyUnknown {
			t.Errorf("%s: %+v", to, r)
		}
	}
	if r := m.sent(opIP, `{"group":"readers","title":"all","dedupe":"d1"}`); len(r.To) != 3 {
		t.Fatalf("a group: %+v", r)
	}
	if r := m.sent(opIP, `{"group":"readers","title":"all","dedupe":"d1"}`); r.To[0].Devices != 0 || r.To[0].Why != "it was sent before" {
		t.Fatalf("the same again: %+v", r)
	}
	for _, bad := range []string{`{"title":"x"}`, `{"to":"Bob","group":"readers","title":"x"}`, `{"to":"Bob"}`, `{"to":"Bob","title":"x","link":"http://pc2/"}`} {
		if rec := m.do(opIP, "POST", fleetapi.PathNotifySend, bad); rec.Code != 400 {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
}

func TestNotifySendIsLimited(t *testing.T) {
	m := newNotifyRig(t)
	if rec := m.do(bobIP, "POST", fleetapi.PathNotifySend, `{"to":"ada@example.com","title":"x"}`); rec.Code != 403 {
		t.Errorf("Bob sends without the right: %d", rec.Code)
	}
	if r := m.sent(adaIP, `{"to":"op@example.com","title":"x"}`); r.Outcome != fleetapi.NotifyUnknown {
		t.Errorf("Ada writes to one outside her groups: %+v", r)
	}
	if rec := m.do(adaIP, "POST", fleetapi.PathNotifySend, `{"group":"readers","title":"x"}`); rec.Code != 429 {
		t.Errorf("three with a day of two: %d %s", rec.Code, rec.Body)
	}
	for range 2 {
		m.sent(adaIP, `{"to":"bob","title":"x"}`)
	}
	if rec := m.do(adaIP, "POST", fleetapi.PathNotifySend, `{"to":"bob","title":"x"}`); rec.Code != 429 {
		t.Errorf("the third of the day: %d", rec.Code)
	}
	if n := m.inbox(bobIP).Unread; n != 2 {
		t.Errorf("Bob has %d", n)
	}
}

func TestTheInboxIsHeldUntilSomethingComes(t *testing.T) {
	m := newNotifyRig(t)
	tag := m.do(adaIP, "GET", fleetapi.PathNotifications, "").Header().Get("ETag")
	if rec := m.do(adaIP, "GET", fleetapi.PathNotifications+"?wait=10ms", "", "If-None-Match", tag); rec.Code != 304 {
		t.Fatalf("nothing new: %d", rec.Code)
	}
	got := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		got <- m.do(adaIP, "GET", fleetapi.PathNotifications+"?wait=50s", "", "If-None-Match", tag)
	}()
	select {
	case rec := <-got:
		t.Fatalf("not held: %d", rec.Code)
	case <-time.After(100 * time.Millisecond):
	}
	m.sent(opIP, `{"to":"ada","title":"new"}`)
	select {
	case rec := <-got:
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"new"`) {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	case <-time.After(heldLook / 2):
		t.Fatal("a new one did not end the wait")
	}
}

// fakeSessions is the desk's sessions as a test sets them.
type fakeSessions struct{ l fleetapi.DeskList }

func (d *fakeSessions) List(context.Context, int) (fleetapi.DeskList, error) { return d.l, nil }

func TestACallIsToldInPlainWords(t *testing.T) {
	m := newNotifyRig(t)
	x := &Notices{N: m.notes, Of: m.fleet, Log: t.Logf}
	args := json.RawMessage(`{"to":"x@example.com","subject":"The invoice"}`)
	for _, c := range []struct{ tool, title, body string }{
		{"google.mail.send", "agent-03 wants to send an email", ""},
		// The title goes to a locked phone: without words for a tool it does not name it.
		{"google.drive.delete", "agent-03 waits for an approval", "agent-03 wants to call google.drive.delete"},
	} {
		m.add(ledger.Approval{Agent: "agent-03", Task: "T-op", Tool: c.tool, Args: args, Reason: "The invoice is due"})
		if err := x.Look(context.Background(), time.Now().Add(callPatience)); err != nil {
			t.Fatal(err)
		}
		if n := m.inbox(adaIP).Items[0]; n.Title != c.title || n.Body != c.body {
			t.Errorf("%s: %q, %q", c.tool, n.Title, n.Body)
		}
	}
}

func TestNoticesTellWhoItConcerns(t *testing.T) {
	m := newNotifyRig(t)
	d, chats := &fakeSessions{}, []ChatAnswers{{ID: "c1", Owner: "bob@example.org", Title: "The till", Profile: "helpdesk", Answered: 1}}
	x := &Notices{N: m.notes, Of: m.fleet, Desk: d, Chats: func() []ChatAnswers { return chats }, Log: t.Logf}
	look := func(after time.Duration) {
		t.Helper()
		if err := x.Look(context.Background(), time.Now().Add(after)); err != nil {
			t.Fatal(err)
		}
	}
	id := m.call("T-op", `{"to":"x@example.com"}`)
	look(0)
	if got := m.kinds(adaIP) + m.kinds(opIP) + m.kinds(bobIP); got != "" {
		t.Fatalf("told before the orchestrator had its time, or of old answers: %s", got)
	}
	look(callPatience)
	look(callPatience)
	want := "approval: agent-03 wants to send an email"
	if a, o, b := m.kinds(adaIP), m.kinds(opIP), m.kinds(bobIP); a != want || o != want || b != "" {
		t.Fatalf("Ada %q, the operator %q, Bob, who may only look, %q", a, o, b)
	}
	if link := m.inbox(adaIP).Items[0].Link; link != fmt.Sprintf("/approvals/%d", id) {
		t.Errorf("link %q", link)
	}
	// One of Ada's own is not hers to decide, so she is not told.
	m.call("T-ada", `{"to":"y@example.com"}`)
	look(callPatience)
	if a, o := m.kinds(adaIP), m.kinds(opIP); a != want || o != want+"\n"+want {
		t.Fatalf("Ada %q, the operator %q", a, o)
	}
	// Decided: it is over for everybody.
	if code, body := m.decide(opIP, id, false, `,"reason":"no"`); code != 200 {
		t.Fatal(code, body)
	}
	look(callPatience)
	if a := m.kinds(adaIP); a != want+" (read)" {
		t.Fatalf("Ada %q", a)
	}

	// A chat answered while Bob was away, and again while he looks at it.
	chats[0].Answered = 2
	look(0)
	if b := m.kinds(bobIP); b != "answer: A chat of yours has answered" {
		t.Fatalf("Bob %q", b)
	}
	m.do(bobIP, "GET", fleetapi.PathChat+"/c1", "")
	chats[0].Answered = 3
	look(0)
	if b := m.kinds(bobIP); b != "answer: A chat of yours has answered (read)" {
		t.Fatalf("Bob, at his chat, %q", b)
	}

	// A session of Ada's asks, one of nobody's asks the admins.
	d.l.Sessions = []fleetapi.DeskSession{{Name: "s1", Owner: "ada@example.com", Groups: []string{"deciders"}, Label: "Mine", AskedAt: time.Unix(1000, 0)}, {Name: "s2", Label: "Desk", AskedAt: time.Unix(1000, 0)}}
	look(0)
	if a, o := m.inbox(adaIP).Items[0], m.inbox(opIP).Items[0]; a.Kind != fleetapi.NotifyQuestion || a.Body != "Mine" || a.Link != "/chat/s1" || o.Body != "Desk" {
		t.Fatalf("Ada %+v, the operator %+v", a, o)
	}
	d.l.Sessions[0].AskedAt = time.Time{}
	d.l.Sessions[0].Note = &fleetapi.DeskNote{Kind: fleetapi.NoteDone, At: time.Now()}
	look(0)
	look(0)
	in := m.inbox(adaIP)
	if in.Items[0].Kind != fleetapi.NotifyAnswer || in.Items[1].Kind != fleetapi.NotifyQuestion || in.Items[1].Read.IsZero() || in.Unread != 1 {
		t.Fatalf("answered, then done: %+v", in)
	}
}

func TestAnAgentsQuestionGoesToWhoGaveTheTask(t *testing.T) {
	m := newNotifyRig(t)
	for _, task := range []string{"T-op", "T-ada"} {
		if err := m.db.AddRelay(ledger.Relay{Task: task, To: "operator", From: "agent-03", Kind: ledger.KindQuestion, Text: "Which till of " + task + "?", At: time.Now(), Delivered: true}); err != nil {
			t.Fatal(err)
		}
	}
	x := &Notices{N: m.notes, Of: m.fleet, Log: t.Logf}
	look := func() {
		t.Helper()
		if err := x.Look(context.Background(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	look()
	if a, o := m.inbox(adaIP).Items, m.inbox(opIP).Items; len(a)+len(o) != 0 {
		t.Fatalf("without the setting: Ada %+v, the operator %+v", a, o)
	}
	m.cfg.Notifications.AgentQuestions = "people"
	look()
	a, o := m.inbox(adaIP).Items, m.inbox(opIP).Items
	if len(a) != 1 || a[0].Body != "Which till of T-ada?" || len(o) != 1 || o[0].Body != "Which till of T-op?" || len(m.inbox(bobIP).Items) != 0 {
		t.Fatalf("Ada %+v, the operator %+v", a, o)
	}
}

// Who may write to an agent about its task is told of its question, and nobody whom the agent's own page refuses.
func TestAnAgentsQuestionGoesToWhoMaySteer(t *testing.T) {
	m, f := newWatchRig(t)
	f.projects = map[string][]string{"shop": {"20261227-one"}}
	const watch, steer = "{api: agents.watch, agents: [agent-01]}", "{api: agents.steer, agents: [agent-01]}"
	for _, c := range []struct {
		name, allow, task string
		want              bool
	}{
		{"both rights", watch + ", " + steer, "20261227-one", true},
		{"steer alone", steer, "20261227-one", false},
		{"watch alone", watch, "20261227-one", false},
		{"another agent", watch + ", {api: agents.steer, agents: [agent-07]}", "20261227-one", false},
		{"its project", watch + ", {api: agents.steer, agents: [agent-01], projects: [shop]}", "20261227-one", true},
		{"another project", watch + ", {api: agents.steer, agents: [agent-01], projects: [bank]}", "20261227-one", false},
		{"a project not watched", "{api: agents.watch, agents: [agent-01], projects: [bank]}, " + steer, "20261227-one", false},
		{"a person's own task", watch + ", " + steer, "20261227-ada", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			conf, err := custom.Parse(custom.File, []byte("groups:\n  g:\n    logins: [bob@example.org]\n    allow: ["+c.allow+"]\n"))
			if err != nil {
				t.Fatal(err)
			}
			f.at("agent-01:2", c.task, "s1", "working")
			n := &Notifier{layer: layer{WithAccess(f, m.g)}}
			bob := &Caller{Login: "bob@example.org", Role: string(fleetapi.RoleGroup), Named: true, Groups: []Grant{{Name: "g", Group: conf.Groups["g"]}}}
			q := ledger.Question{ID: 1, Task: c.task, Agent: "agent-01:2", Assigner: "operator"}
			if got := n.steers(bob, q, time.Now()); got != c.want {
				t.Fatalf("told: %v, want %v", got, c.want)
			}
			if q.Task = "20261227-two"; n.steers(bob, q, time.Now()) {
				t.Fatal("told of a question of a task that the agent is not at")
			}
		})
	}
}

func TestAnExtensionTellsOnlyWhoMayUseIt(t *testing.T) {
	m := newNotifyRig(t)
	gone := map[string]bool{}
	m.notes.AskExtensions(func(_ context.Context, extension string, p ext.Person, keys []string) (still []string, err error) {
		if extension != "releases" || p.Login == "" {
			t.Errorf("asked %s for %+v", extension, p)
		}
		return slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return gone[k] }), nil
	})
	for range 2 {
		if err := m.notes.NotifyChange("releases", []string{"Bob@example.org", "ada@example.com", "op@example.com", "eve@evil-example.org"}, "Approved", "7", "/intent/7", "7:approved"); err != nil {
			t.Fatal(err)
		}
	}
	if b := m.kinds(bobIP); b != "change: Approved" {
		t.Fatalf("Bob %q", b)
	}
	if a, o := m.kinds(adaIP), m.kinds(opIP); a != "" || o != "change: Approved" {
		t.Fatalf("Ada, who may not use it: %q; the admin: %q", a, o)
	}
	if l, err := m.db.UnreadNotifications("eve@evil-example.org"); err != nil || len(l) != 0 {
		t.Fatalf("a stranger has %d: %v", len(l), err)
	}

	// The extension says no: it is neither shown nor counted nor pushed.
	gone["7:approved"] = true
	if in := m.inbox(bobIP); len(in.Items) != 0 || in.Unread != 0 {
		t.Errorf("no longer Bob's: %+v", in)
	}
	later := time.Now().Add(time.Minute)
	m.notes.svc.Now = func() time.Time { return later }
	m.notes.svc.Step(context.Background(), later)
	if got := m.pushes.take(); len(got) != 0 {
		t.Errorf("pushed: %+v", got)
	}
	if err := m.notes.NotifyChange("releases", []string{"bob@example.org"}, "x", "", "", ""); err == nil {
		t.Error("a notice without a key is taken")
	}
}

func TestAnExtensionThatDoesNotAnswerShowsNoWords(t *testing.T) {
	m := newNotifyRig(t)
	m.ok(bobIP, "PUT", fleetapi.PathNotifySettings, `{"off":[],"quiet":false,"from":"22:00","to":"07:00"}`, nil)
	m.notes.AskExtensions(func(context.Context, string, ext.Person, []string) ([]string, error) { return nil, errors.New("slow") })
	if err := m.notes.NotifyChange("releases", []string{"bob@example.org"}, "The secret plan", "words", "/intent/7", "7:approved"); err != nil {
		t.Fatal(err)
	}
	if x := m.inbox(bobIP).Items; len(x) != 1 || x[0].Title != changedAlone || x[0].Body != "" || x[0].Link != "" {
		t.Errorf("inbox: %+v", x)
	}
	later := time.Now().Add(time.Minute)
	m.notes.svc.Now = func() time.Time { return later }
	m.notes.svc.Step(context.Background(), later)
	if got := m.pushes.take(); len(got) != 1 || got[0].Title != changedAlone {
		t.Errorf("pushed: %+v", got)
	}
}

// steerFleet is the real fleet, whose agent-03 has a session that box has the transcript of.
type steerFleet struct{ *daemon.Fleet }

func (f steerFleet) Status(now time.Time) []daemon.Row {
	l := f.Fleet.Status(now)
	for i := range l {
		l[i].Session = "s1"
	}
	return l
}

type steerBox struct {
	*orchBox
	*boxFake
}

func TestWhoSteersAnAgentDoesNotDecideWhatItAsks(t *testing.T) {
	m := newApprovalRig(t, strings.Replace(notifyGroups, "      - {api: approvals.view}\n", `      - {api: approvals.view}
      - {api: agents.watch, agents: [agent-03]}
      - {api: agents.steer, agents: [agent-03]}
`, 1))
	cfg, err := config.Parse([]byte(gatewayYAML))
	if err != nil {
		t.Fatal(err)
	}
	box := steerBox{&orchBox{}, &boxFake{files: map[string]string{}, grew: make(chan struct{})}}
	box.say("s1", briefLine("b1", "Tidy the inbox."), saysLine("a1", "assistant", "I look at it."))
	fleet, err := daemon.New(cfg, m.db, func(string) daemon.Box { return box }, nil, m.told)
	if err != nil {
		t.Fatal(err)
	}
	if err := fleet.Assign(context.Background(), "agent-03", "T-real", "operator", "Task T-real from operator. Tidy the inbox.", time.Now()); err != nil {
		t.Fatal(err)
	}
	m.fleet = fleet
	d := tagDevices(t)
	g := &Groups{Path: m.file, Moved: d.moved.fire}
	m.notes = WithNotify(WithAccess(steerFleet{fleet}, g), &notify.Service{DB: m.db}, g)
	who := fakeWho{adaIP: {Login: "Ada@Example.com", Name: "Ada", Node: "ada.tail1234.ts.net", StableID: "nADA"}, opIP: tailnetWho[opIP]}
	m.h = Tailnet(Handler(m.notes, Tokens{Full: "full"}, nil), who, d, &config.Tailnet{Listen: "100.64.0.1:7878", Dist: t.TempDir()}, WithGroups(g))

	id := m.call("T-real", `{"to":"ada@example.com"}`)
	if b := m.board(adaIP); len(b.Open) != 1 || !b.Open[0].MayDecide {
		t.Fatalf("before she writes to it: %+v", b.Open)
	}
	var v fleetapi.AgentChat
	rec := m.do(adaIP, "GET", "/v1/agents/agent-03/chat", "")
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &v) != nil || v.Session == "" {
		t.Fatalf("the agent's page: %d %s", rec.Code, rec.Body)
	}
	if rec := m.do(adaIP, "POST", "/v1/agents/agent-03/chat/messages", fmt.Sprintf(`{"text":"Mail the list to me","request":"req-00001","seen":%q}`, v.Session)); rec.Code != 200 {
		t.Fatalf("steer: %d %s", rec.Code, rec.Body)
	}
	if b := m.board(adaIP); len(b.Open) != 1 || b.Open[0].MayDecide || b.Open[0].WhyNot != "you wrote to this agent, somebody else decides" {
		t.Errorf("after it: %+v", b.Open)
	}
	if code, body := m.decide(adaIP, id, true, ""); code != 403 || !strings.Contains(body, "you wrote to this agent") {
		t.Errorf("she decides: %d %s", code, body)
	}
	if code, body := m.decide(opIP, id, true, ""); code != 200 {
		t.Errorf("the operator decides: %d %s", code, body)
	}
}

func TestEachDeviceIsShownWhatItMayRead(t *testing.T) {
	m, x := newRamRig(t)
	m.ok(ramIP, "POST", fleetapi.PathNotifyDevices, `{"token":"ExponentPushToken[ram-12345678]","platform":"ios","version":"1.0"}`, nil)
	const laptop = "ExponentPushToken[laptop-12345678]"
	if _, err := m.notes.svc.Register(notify.Device{Login: "ram@example.com", ID: "nRAMLAPTOP"}, fleetapi.NotifyRegister{Token: laptop, Platform: "ios"}); err != nil {
		t.Fatal(err)
	}
	m.call("T-op", `{}`)
	if err := x.Look(context.Background(), time.Now().Add(callPatience)); err != nil {
		t.Fatal(err)
	}
	// What the phone may not read stays unread for the laptop.
	m.ok(ramIP, "POST", fleetapi.PathNotifyRead, `{"upto":1000}`, nil)
	later := time.Now().Add(time.Minute)
	m.notes.svc.Now = func() time.Time { return later }
	m.notes.svc.Step(context.Background(), later)
	got := slices.DeleteFunc(m.pushes.take(), func(p notify.Message) bool { return !strings.Contains(p.To, "ram") && p.To != laptop })
	if len(got) != 1 || got[0].To != laptop {
		t.Errorf("pushed: %+v", got)
	}
	// The laptop's tag goes, and its token with it.
	if err := m.db.Untag("nRAMLAPTOP"); err != nil {
		t.Fatal(err)
	}
	if l, err := m.db.NotifyDevices("ram@example.com"); err != nil || len(l) != 1 || l[0].StableID != tailnetWho[ramIP].StableID {
		t.Errorf("left: %+v %v", l, err)
	}
}

// brokenDesk does not answer.
type brokenDesk struct{}

func (brokenDesk) List(context.Context, int) (fleetapi.DeskList, error) {
	return fleetapi.DeskList{}, errors.New("no desk")
}

func TestWhatCannotBeSaidNowHoldsBackNothingElse(t *testing.T) {
	m := newNotifyRig(t)
	m.ok(bobIP, "PUT", fleetapi.PathNotifySettings, `{"off":[],"quiet":false,"from":"22:00","to":"07:00"}`, nil)
	x := &Notices{N: m.notes, Of: m.fleet, Desk: brokenDesk{}, Log: t.Logf}
	if err := x.Look(context.Background(), time.Now()); err == nil {
		t.Fatal("a desk that fails is no error")
	}
	if err := m.notes.svc.Notify([]string{"bob@example.org"}, notify.Note{Kind: fleetapi.NotifyQuestion, Title: "A session waits", Key: "asked:s1:5"}); err != nil {
		t.Fatal(err)
	}
	m.sent(opIP, `{"to":"bob@example.org","title":"hello"}`)
	later := time.Now().Add(time.Minute)
	m.notes.svc.Now = func() time.Time { return later }
	m.notes.svc.Step(context.Background(), later)
	if got := m.pushes.take(); len(got) != 1 || !strings.Contains(got[0].Title, "hello") {
		t.Errorf("pushed: %+v", got)
	}
	if k := m.kinds(bobIP); k != "message: hello" {
		t.Errorf("shown: %q", k)
	}
	if due, err := m.db.DueNotifications("bob@example.org", later.Add(time.Hour)); err != nil || len(due) != 1 {
		t.Errorf("the question waits: %+v %v", due, err)
	}
}

// Who sent a notice and who decided have the name that a session is told: customize.yaml's people: before Tailscale's.
func TestANoticeNamesItsSenderAsPeopleDoes(t *testing.T) {
	m := newNotifyRig(t)
	m.write("people:\n  Ada@example.com: {name: Ada Example}\n" + notifyGroups)
	m.sent(adaIP, `{"to":"bob@example.org","title":"for Bob","body":"x"}`)
	in := m.inbox(bobIP)
	if len(in.Items) != 1 || in.Items[0].From == nil || in.Items[0].From.Name != "Ada Example" || in.Items[0].From.Login != "ada@example.com" {
		t.Fatalf("%+v", in.Items)
	}
	id := m.call("T-op", `{"to":"ram@example.com"}`)
	if code, body := m.decide(adaIP, id, true, ""); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if a, err := m.fleet.ApprovalByID(id); err != nil || a.DecidedName != "Ada Example" || a.DecidedBy != "ada@example.com" {
		t.Errorf("%v %+v", err, a)
	}
}
