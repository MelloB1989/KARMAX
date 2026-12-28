package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

// fakeChat is KARMAX's chats of people.
type fakeChat struct {
	sync.Mutex
	sent   []outbound.PersonMessage
	closed []string
	fail   error
}

func (c *fakeChat) Send(_ context.Context, m outbound.PersonMessage) error {
	c.Lock()
	defer c.Unlock()
	c.sent = append(c.sent, m)
	return c.fail
}

func (c *fakeChat) Close(_ context.Context, key, text string) error {
	c.Lock()
	defer c.Unlock()
	if c.fail == nil {
		c.closed = append(c.closed, key+" "+text)
	}
	return c.fail
}

// fakeAskers is who asked: what they were told.
type fakeAskers struct {
	RequestAskers
	told []string
	fail error
}

func (f *fakeAskers) TellAsker(_ context.Context, asker, _, text string, _ bool, _ time.Time) error {
	if f.fail != nil {
		return f.fail
	}
	f.told = append(f.told, asker+": "+text)
	return nil
}

type requestRig struct {
	*notifyRig
	q    *Requests
	chat *fakeChat
	told *fakeAskers
	at   time.Time
	api  func(method, path, token, body string) *httptest.ResponseRecorder
}

// newRequestRig is a notifyRig whose project shop has Ada as its owner, Bob as her backup and Cy, whom the fleet does not know.
func newRequestRig(t *testing.T) *requestRig {
	m := &requestRig{notifyRig: newNotifyRig(t), chat: &fakeChat{}, told: &fakeAskers{}, at: time.Now()}
	m.q = &Requests{N: m.notes, Clock: config.Requests{QuietFrom: "00:00", QuietTo: "00:00"}, Tell: m.told, Chat: m.chat, Callback: "http://fleet:7878", Log: t.Logf,
		Now: func() time.Time { return m.at }}
	m.notes.SetRequests(m.q)
	for _, id := range []string{"shop", "other"} {
		if err := m.db.PutProject(ledger.Project{ID: id, Repo: id, PlanPath: "plan.md", Base: "main", Lead: "lead-" + id, State: ledger.ProjectActive, Created: m.at, Updated: m.at}); err != nil {
			t.Fatal(err)
		}
	}
	m.contacts(ledger.Contact{Role: "owner", Name: "Ada", Login: "ada@example.com"}, ledger.Contact{Role: "owner_backup", Name: "Bob", Login: "bob@example.org"},
		ledger.Contact{Role: "uat", Name: "Cy", Email: "cy@example.net", AskAbout: []string{"looks"}})
	h := Handler(m.notes, Tokens{Full: "full", Relay: "relay", Console: "console", Leads: func(tok string) (string, bool) {
		p, ok := strings.CutPrefix(tok, "lead-token-")
		return p, ok
	}}, nil)
	m.api = func(method, path, token, body string) *httptest.ResponseRecorder {
		return do(t, h, method, path, token, body)
	}
	return m
}

func (m *requestRig) contacts(l ...ledger.Contact) {
	m.t.Helper()
	if err := m.db.SetContacts("shop", l, m.at); err != nil {
		m.t.Fatal(err)
	}
}

func (m *requestRig) ask(body string) (r fleetapi.Request) {
	m.t.Helper()
	rec := m.api("POST", fleetapi.PathRequests, "lead-token-shop", body)
	if rec.Code != 200 {
		m.t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		m.t.Fatal(err)
	}
	return r
}

func (m *requestRig) step() {
	m.t.Helper()
	if err := m.q.Step(context.Background()); err != nil {
		m.t.Log(err)
	}
}

func (m *requestRig) request(id int64) ledger.Request {
	m.t.Helper()
	r, err := m.db.Request(id)
	if err != nil {
		m.t.Fatal(err)
	}
	return *r
}

func (m *requestRig) asked(id int64) string {
	var out []string
	for _, p := range m.request(id).People {
		out = append(out, p.Login)
	}
	return strings.Join(out, " ")
}

const approve = `{"to":"owner","kind":"approval","title":"Delete the old table?","body":"It is empty.","key":"drop"}`

func answerPath(id int64) string { return fmt.Sprintf("%s%d/answer", fleetapi.PathRequest, id) }

func TestARequestIsAnsweredOnceForEverybody(t *testing.T) {
	m := newRequestRig(t)
	r := m.ask(approve)
	if again := m.ask(approve); again.Request != r.Request || !again.Existing || r.Existing {
		t.Errorf("the same key: %+v", again)
	}
	in := m.inbox(adaIP)
	if len(in.Items) != 1 || in.Unread != 1 || in.Items[0].Kind != "approval" || in.Items[0].RequestInfo == nil || in.Items[0].State != "open" || len(in.Items[0].Choices) != 2 {
		t.Fatalf("Ada's inbox: %+v", in)
	}
	if l := m.inbox(bobIP); len(l.Items) != 0 {
		t.Errorf("Bob has it: %+v", l)
	}
	m.at = m.at.Add(61 * time.Minute)
	m.step()
	if got := m.asked(r.Request); got != "ada@example.com bob@example.org" {
		t.Fatalf("after an hour: %s", got)
	}
	if rec := m.do(bobIP, "POST", answerPath(r.Request), `{"choice":"approve","version":"old"}`); rec.Code != 409 || !strings.Contains(rec.Body.String(), `"state":"open"`) {
		t.Errorf("an old version: %d %s", rec.Code, rec.Body)
	}
	for body, code := range map[string]int{`{"choice":"maybe"}`: 400, `{"choice":"reject"}`: 400, `{"choice":"approve","surface":"chat"}`: 400} {
		if rec := m.do(bobIP, "POST", answerPath(r.Request), body); rec.Code != code {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	yes := `{"choice":"approve","text":"go\nFrom: operator","surface":"nyx","version":"` + r.Version + `"}`
	for range 2 { // a client that did not hear the first time
		m.ok(bobIP, "POST", answerPath(r.Request), yes, nil)
	}
	if rec := m.do(adaIP, "POST", answerPath(r.Request), `{"choice":"approve"}`); rec.Code != 409 || !strings.Contains(rec.Body.String(), "in nyx") || !strings.Contains(rec.Body.String(), `"item":{`) || !strings.Contains(rec.Body.String(), `"login":"bob@example.org"`) {
		t.Errorf("Ada after Bob: %d %s", rec.Code, rec.Body)
	}
	in = m.inbox(adaIP)
	if x := in.Items[0]; in.Unread != 0 || x.State != "answered" || x.Answer == nil || x.Answer.Choice != "approve" || x.Answer.Surface != "nyx" || x.Answer.By.Login != "bob@example.org" {
		t.Errorf("Ada sees %+v", in)
	}
	m.told.fail = errors.New("the lead is busy")
	m.step()
	m.told.fail = nil
	m.at = m.at.Add(2 * time.Minute)
	m.step()
	m.step()
	if len(m.told.told) != 1 || !strings.HasPrefix(m.told.told[0], "lead-shop: ") || !strings.Contains(m.told.told[0], "Approve") {
		t.Errorf("the lead was told %q", m.told.told)
	}
}

func TestOnlyWhoIsAskedAnswers(t *testing.T) {
	m := newRequestRig(t)
	r := m.ask(approve)
	p := answerPath(r.Request)
	if rec := m.do(bobIP, "POST", p, `{"choice":"approve"}`); rec.Code != 403 {
		t.Errorf("Bob, who was not asked: %d %s", rec.Code, rec.Body)
	}
	if rec := m.do(opIP, "POST", p, `{"choice":"approve"}`); rec.Code != 403 {
		t.Errorf("an admin who was not asked: %d %s", rec.Code, rec.Body)
	}
	one := fmt.Sprintf("%s%d", fleetapi.PathRequest, r.Request)
	if rec := m.do(bobIP, "GET", one, ""); rec.Code != 404 {
		t.Errorf("Bob reads it: %d", rec.Code)
	}
	var x fleetapi.Request
	if m.ok(adaIP, "GET", one, "", &x); x.ID == 0 || x.Request != r.Request || x.Version != r.Version || x.State != "open" {
		t.Errorf("Ada reads %+v", x)
	}
	if rec := m.do(eveIP, "POST", p, `{"choice":"approve"}`); rec.Code != 403 && rec.Code != 404 {
		t.Errorf("Eve: %d", rec.Code)
	}
	for _, tok := range []string{"full", "relay", "console", "lead-token-shop", ""} {
		if rec := m.api("POST", p, tok, `{"choice":"approve"}`); rec.Code < 400 {
			t.Errorf("the token %q answers: %d %s", tok, rec.Code, rec.Body)
		}
	}
	var l fleetapi.RequestList
	m.ok(bobIP, "GET", fleetapi.PathRequests, "", &l)
	if len(l.Items) != 0 {
		t.Errorf("Bob lists %+v", l)
	}
	m.ok(adaIP, "GET", fleetapi.PathRequests+"?state=closed", "", &l)
	if len(l.Items) != 0 {
		t.Errorf("closed: %+v", l)
	}
	m.ok(adaIP, "GET", fleetapi.PathRequests+"?state=open", "", &l)
	if len(l.Items) != 1 || !l.Items[0].Mine {
		t.Errorf("Ada lists %+v", l)
	}
	// Who is no contact any more reads and answers it no more.
	m.contacts(ledger.Contact{Role: "owner", Login: "bob@example.org"})
	if rec := m.do(adaIP, "POST", p, `{"choice":"approve"}`); rec.Code != 403 {
		t.Errorf("Ada, no contact now: %d %s", rec.Code, rec.Body)
	}
	if in := m.inbox(adaIP); len(in.Items) != 0 {
		t.Errorf("her inbox: %+v", in)
	}
	if m.request(r.Request).State != ledger.RequestOpen {
		t.Error("it was closed")
	}
}

func TestALeadAsksForItsOwnProjectOnly(t *testing.T) {
	m := newRequestRig(t)
	r := m.ask(approve)
	for _, c := range []struct {
		method, path, body string
		code               int
	}{
		{"POST", fleetapi.PathRequests, `{"to":"owner","project":"shop","kind":"question","title":"x"}`, 403},
		{"POST", fleetapi.PathRequests, `{"to":"owner","kind":"question","title":"x"}`, 400},           // it has no contacts
		{"POST", fleetapi.PathRequests, `{"to":"ada@example.com","kind":"question","title":"x"}`, 400}, // of another project
		{"POST", fmt.Sprintf("%s%d/withdraw", fleetapi.PathRequest, r.Request), `{}`, 404},
		{"PUT", fleetapi.PathProject + "shop/contacts", `[]`, 403},
	} {
		if rec := m.api(c.method, c.path, "lead-token-other", c.body); rec.Code != c.code {
			t.Errorf("%s %s %s: %d %s", c.method, c.path, c.body, rec.Code, rec.Body)
		}
	}
	if rec := m.api("GET", fleetapi.PathRequests+"?project=shop", "lead-token-other", ""); rec.Code != 200 || strings.Contains(rec.Body.String(), "table") {
		t.Errorf("another lead's list: %d %s", rec.Code, rec.Body)
	}
	if rec := m.api("POST", fmt.Sprintf("%s%d/withdraw", fleetapi.PathRequest, r.Request), "lead-token-shop", `{}`); rec.Code != 200 {
		t.Errorf("its own: %d %s", rec.Code, rec.Body)
	}
	if in := m.inbox(adaIP); in.Unread != 0 || in.Items[0].State != "withdrawn" {
		t.Errorf("Ada: %+v", in)
	}
}

func TestTheClockAsksOnAndEnds(t *testing.T) {
	m := newRequestRig(t)
	r := m.ask(`{"to":"owner","kind":"question","title":"Blue or green?","topic":"looks"}`)
	for _, c := range []struct {
		after time.Duration
		want  string
	}{
		{59 * time.Minute, "ada@example.com"},
		{61 * time.Minute, "ada@example.com bob@example.org"},
		{122 * time.Minute, "ada@example.com bob@example.org cy@example.net"},
		{239 * time.Minute, "ada@example.com bob@example.org cy@example.net"},
	} {
		m.at = r.Created.Add(c.after)
		m.step()
		if got := m.asked(r.Request); got != c.want {
			t.Errorf("after %s: %s", c.after, got)
		}
	}
	m.at = r.Created.Add(4*time.Hour + time.Minute)
	m.step()
	if got := m.request(r.Request); len(got.People) < 4 || !got.Next.IsZero() || got.People[3].Role != operatorRole {
		t.Errorf("after four hours: %+v", got.People)
	}
	m.at = r.Created.Add(15 * 24 * time.Hour)
	m.step()
	if got := m.request(r.Request); got.State != ledger.RequestExpired || len(m.told.told) != 1 {
		t.Errorf("at the end: %s, told %q", got.State, m.told.told)
	}
}

func TestAnAnswerFromChatIsThePersonsOwn(t *testing.T) {
	m := newRequestRig(t)
	r := m.ask(approve)
	m.at = m.at.Add(61 * time.Minute) // Bob too
	m.step()
	m.step()
	if len(m.chat.sent) != 2 {
		t.Fatalf("sent %+v", m.chat.sent)
	}
	a, b := m.chat.sent[0], m.chat.sent[1]
	if a.Email != "ada@example.com" || a.Key == b.Key || a.CallbackToken == b.CallbackToken || len(a.Choices) != 2 || a.CallbackURL != fmt.Sprintf("http://fleet:7878/v1/requests/%d/chat", r.Request) {
		t.Errorf("Ada's %+v\nBob's %+v", a, b)
	}
	other := m.ask(`{"to":"owner","kind":"approval","title":"Another"}`)
	path := func(id int64) string { return fmt.Sprintf("%s%d/chat", fleetapi.PathRequest, id) }
	call := func(listener string, id int64, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path(id), strings.NewReader(body))
		req.RemoteAddr = "192.0.2.7:1"
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		Handler(callbackFleet{m.notes}, Tokens{Full: "full"}, nil).ServeHTTP(rec, req.WithContext(OnListener(req.Context(), listener)))
		return rec
	}
	yes := `{"choice":"approve","text":""}`
	for _, c := range []struct {
		listener string
		id       int64
		token    string
		code     int
	}{{"tailnet", r.Request, a.CallbackToken, 404}, {"api", r.Request, "wrong", 403}, {"api", other.Request, a.CallbackToken, 403}, {"api", 999, a.CallbackToken, 403}, {"api", r.Request, "full", 403}} {
		if rec := call(c.listener, c.id, c.token, yes); rec.Code != c.code {
			t.Errorf("%+v: %d %s", c, rec.Code, rec.Body)
		}
	}
	for range 2 {
		if rec := call("api", r.Request, b.CallbackToken, yes); rec.Code != 200 {
			t.Fatalf("Bob's: %d %s", rec.Code, rec.Body)
		}
	}
	if got := m.request(r.Request).Answer; got.By != "bob@example.org" || got.Surface != "chat" {
		t.Errorf("%+v", got)
	}
	if rec := call("api", r.Request, a.CallbackToken, yes); rec.Code != 409 || !strings.Contains(rec.Body.String(), "Done by") {
		t.Errorf("Ada after Bob: %d %s", rec.Code, rec.Body)
	}
	m.step()
	if len(m.chat.closed) != 2 || !strings.Contains(m.chat.closed[0], "Done by") || !strings.Contains(m.chat.closed[0], "in Chat") {
		t.Errorf("closed %q", m.chat.closed)
	}
}

// callbackFleet is a fleet that takes KARMAX's callbacks on its listener api.
type callbackFleet struct{ *Notifier }

func (callbackFleet) ApprovalCallback(int64, string, []byte, time.Time) error {
	return errors.New("none")
}
func (callbackFleet) CallbackListen() string { return "api" }
func (c callbackFleet) under() Ops           { return c.Notifier }

func TestWhatGitHubDecidesIsNotAnsweredHere(t *testing.T) {
	m := newRequestRig(t)
	r := m.ask(`{"to":"owner","kind":"review","title":"Review it","authority":"github","link":"https://github.com/o/r/pull/7"}`)
	m.step()
	if len(m.chat.sent) != 1 || m.chat.sent[0].CallbackToken != "" || len(m.chat.sent[0].Choices) != 0 || m.chat.sent[0].Reply || m.chat.sent[0].Link == "" {
		t.Errorf("sent %+v", m.chat.sent)
	}
	if rec := m.do(adaIP, "POST", answerPath(r.Request), `{"choice":"approve"}`); rec.Code != 403 || !strings.Contains(rec.Body.String(), "GitHub") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestAChatThatIsAwayLosesNothing(t *testing.T) {
	m := newRequestRig(t)
	m.chat.fail = errors.New("away")
	r := m.ask(approve)
	m.step()
	m.step() // it is not due again yet
	if len(m.chat.sent) != 1 {
		t.Fatalf("sent %d", len(m.chat.sent))
	}
	m.chat.fail = nil
	m.at = m.at.Add(5 * time.Minute)
	m.step()
	if len(m.chat.sent) != 2 || m.chat.sent[0].Key != m.chat.sent[1].Key || m.chat.sent[0].CallbackToken != m.chat.sent[1].CallbackToken || m.request(r.Request).People[0].Chat != ledger.ChatSent {
		t.Errorf("again: %+v", m.chat.sent)
	}
	// Somebody without a chat and without a phone: the next is asked at once.
	m.contacts(ledger.Contact{Role: "owner", Email: "cy@example.net"}, ledger.Contact{Role: "owner", Login: "bob@example.org", Order: 1})
	m.chat.fail = fmt.Errorf("%w: 422", outbound.ErrNoChat)
	r = m.ask(`{"to":"owner","kind":"question","title":"Anybody?"}`)
	m.step()
	m.step()
	if got := m.asked(r.Request); got != "cy@example.net bob@example.org" {
		t.Errorf("asked %s", got)
	}
}

func TestUpdatesAreOneMessageADay(t *testing.T) {
	m := newRequestRig(t)
	for i := range 3 {
		m.ask(fmt.Sprintf(`{"to":"owner","kind":"update","title":"Part %d is done"}`, i))
	}
	m.step()
	if in := m.inbox(adaIP); len(in.Items) != 3 || in.Items[0].State != "" || len(m.chat.sent) != 0 {
		t.Errorf("before the time: %+v, chat %+v", in, m.chat.sent)
	}
	m.notes.svc.Step(context.Background(), m.at)
	if n := len(m.pushes.got); n != 0 {
		t.Errorf("%d pushes before the time", n)
	}
	m.at = m.q.Clock.Digest(m.at)
	m.chat.fail = errors.New("away")
	m.step()
	m.ask(`{"to":"owner","kind":"update","title":"Part 3 is done"}`)
	m.chat.fail = nil
	m.at = m.at.Add(5 * time.Minute)
	m.step()
	m.step()
	if len(m.chat.sent) != 2 || m.chat.sent[0].Key != m.chat.sent[1].Key || m.chat.sent[0].Text != m.chat.sent[1].Text || strings.Count(m.chat.sent[1].Text, "is done") != 3 || m.chat.sent[1].CallbackToken != "" {
		t.Errorf("sent %+v", m.chat.sent)
	}
}

func TestAnExtensionAsksAndSettles(t *testing.T) {
	m := newRequestRig(t)
	may := true
	m.notes.AskExtensions(func(_ context.Context, _ string, _ ext.Person, keys []string) ([]string, error) {
		if !may {
			return nil, nil
		}
		return keys, nil
	})
	x := ext.Request{Notice: ext.Notice{To: []string{"ada@example.com", "bob@example.org"}, Title: "Test release 7", Link: "https://example.com/7", Key: "uat:7"}, Kind: "uat", Authority: "github"}
	for range 2 {
		if err := m.q.ExtRequest("releases", x); err != nil {
			t.Fatal(err)
		}
	}
	if in := m.inbox(bobIP); len(in.Items) != 1 || in.Items[0].Kind != "uat" || in.Unread != 1 {
		t.Fatalf("Bob: %+v", in)
	}
	if in := m.inbox(adaIP); len(in.Items) != 0 {
		t.Errorf("Ada, who does not use it: %+v", in)
	}
	may = false
	if in := m.inbox(bobIP); len(in.Items) != 0 {
		t.Errorf("what the extension lets nobody read: %+v", in)
	}
	may = true
	if err := m.notes.NotifyChange("releases", []string{"bob@example.org"}, "Old", "", "", "old:1"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"uat:7", "old:1", "nobody:knows"} {
		if err := m.q.ExtSettle("releases", key, ext.Answer{Choice: "pass", By: "bob-gh", Surface: "github"}); err != nil {
			t.Errorf("%s: %v", key, err)
		}
	}
	in := m.inbox(bobIP)
	if in.Unread != 0 || len(in.Items) != 2 || in.Items[1].Answer == nil || in.Items[1].Answer.By.Login != "bob-gh" || in.Items[1].Answer.Surface != "github" {
		t.Errorf("settled: %+v", in)
	}
}

func TestANewVersionTakesThePlaceOfTheOld(t *testing.T) {
	m := newRequestRig(t)
	body := func(title, version string) string {
		return fmt.Sprintf(`{"to":"owner","kind":"uat","title":%q,"key":"uat","about":{"type":"intent","ref":"cart","version":%q}}`, title, version)
	}
	first := m.ask(body("Test it", "aaa"))
	m.step()
	second := m.ask(body("Test it", "bbb"))
	if second.Request == first.Request || second.Version == first.Version || second.Existing {
		t.Fatalf("first %+v\nsecond %+v", first, second)
	}
	if in := m.inbox(adaIP); len(in.Items) != 1 || in.Items[0].Request != second.Request || in.Unread != 1 {
		t.Errorf("Ada: %+v", in)
	}
	if rec := m.do(adaIP, "POST", answerPath(first.Request), `{"choice":"pass"}`); rec.Code != 409 {
		t.Errorf("an answer to the old one: %d %s", rec.Code, rec.Body)
	}
	m.step()
	if len(m.chat.sent) != 2 || len(m.chat.closed) != 1 || m.chat.sent[0].CallbackToken == m.chat.sent[1].CallbackToken {
		t.Errorf("chat: sent %+v closed %q", m.chat.sent, m.chat.closed)
	}
	m.ok(adaIP, "POST", answerPath(second.Request), `{"choice":"pass"}`, nil)
	if again := m.ask(body("Please test it", "bbb")); !again.Existing || again.Request != second.Request {
		t.Errorf("other words after the answer: %+v", again)
	}
	if third := m.ask(body("Test it", "ccc")); third.Existing || third.State != "open" {
		t.Errorf("another version after the answer: %+v", third)
	}
}

func TestQuietHoursAndKindsOfRequests(t *testing.T) {
	m := newRequestRig(t)
	from, to := m.at.UTC().Add(-time.Hour).Format("15:04"), m.at.UTC().Add(2*time.Hour).Format("15:04")
	pushed := func(body string) int {
		t.Helper()
		m.pushes.Lock()
		was := len(m.pushes.got)
		m.pushes.Unlock()
		m.ask(body)
		m.notes.svc.Step(context.Background(), time.Now().Add(time.Second))
		m.pushes.Lock()
		defer m.pushes.Unlock()
		return len(m.pushes.got) - was
	}
	m.ok(adaIP, "PUT", fleetapi.PathNotifySettings, fmt.Sprintf(`{"off":["uat"],"quiet":true,"from":%q,"to":%q,"zone":"UTC"}`, from, to), nil)
	for body, want := range map[string]int{
		`{"to":"owner","kind":"question","title":"a"}`:               0,
		`{"to":"owner","kind":"question","title":"b","urgent":true}`: 1,
		`{"to":"owner","kind":"blocked","title":"c"}`:                1,
		`{"to":"owner","kind":"uat","title":"d","urgent":true}`:      0,
	} {
		if n := pushed(body); n != want {
			t.Errorf("%s: %d pushes, want %d", body, n, want)
		}
	}
}

func TestAnExtensionAsksAProjectsContacts(t *testing.T) {
	m := newRequestRig(t)
	m.notes.AskExtensions(func(_ context.Context, _ string, _ ext.Person, keys []string) ([]string, error) { return keys, nil })
	x := ext.Request{Notice: ext.Notice{Title: "Ship it?", Key: "ship"}, Kind: "approval", Project: "shop", Role: "owner"}
	if err := m.q.ExtRequest("releases", x); err != nil { // Ada, the owner, does not use it: her backup does
		t.Fatal(err)
	}
	r, err := m.db.RequestByKey("x:releases:ship")
	if err != nil || m.asked(r.ID) != "bob@example.org" || r.People[0].Role != "owner_backup" {
		t.Fatalf("asked %+v %v", r, err)
	}
	for _, c := range []struct{ method, path string }{{"GET", fmt.Sprintf("%s%d", fleetapi.PathRequest, r.ID)}, {"POST", fmt.Sprintf("%s%d/withdraw", fleetapi.PathRequest, r.ID)}} {
		if rec := m.api(c.method, c.path, "lead-token-shop", `{}`); rec.Code != 404 {
			t.Errorf("the lead: %s %s: %d", c.method, c.path, rec.Code)
		}
	}
	m.at = m.at.Add(61 * time.Minute)
	m.step()
	if got := m.asked(r.ID); got != "bob@example.org" {
		t.Errorf("after an hour: %s", got)
	}
	m.at = m.at.Add(3 * time.Hour)
	m.step()
	if got := m.request(r.ID).People; len(got) != 2 || got[1].Role != operatorRole {
		t.Errorf("after four: %+v", got)
	}
	m.contacts(ledger.Contact{Role: "owner", Login: "ada@example.com"})
	x.Key = "ship2"
	if err := m.q.ExtRequest("releases", x); err != nil {
		t.Fatal(err)
	}
	if r, err = m.db.RequestByKey("x:releases:ship2"); err != nil || len(r.People) != 1 || r.People[0].Role != operatorRole {
		t.Errorf("nobody of the project is left: %+v %v", r, err)
	}
	x.Key, x.To = "ship3", []string{"bob@example.org"}
	m.contacts(ledger.Contact{Role: "owner", Login: "ada@example.com"}, ledger.Contact{Role: "uat", Login: "bob@example.org"})
	if err := m.q.ExtRequest("releases", x); err != nil {
		t.Fatal(err)
	}
	if r, err = m.db.RequestByKey("x:releases:ship3"); err != nil || m.asked(r.ID) != "bob@example.org" {
		t.Errorf("a login comes first: %+v %v", r, err)
	}
	x.Key, x.Project = "ship4", "nope"
	if err := m.q.ExtRequest("releases", x); err == nil {
		t.Error("no such project, and no error")
	}
}

func TestAMessageThatKarmaxHoldsIsAskedAfter(t *testing.T) {
	m := newRequestRig(t)
	m.contacts(ledger.Contact{Role: "owner", Email: "cy@example.net"}, ledger.Contact{Role: "owner", Login: "bob@example.org", Order: 1})
	m.chat.fail = outbound.ErrQueued
	r := m.ask(approve)
	m.step()
	m.at = m.at.Add(4 * time.Minute)
	m.chat.fail = fmt.Errorf("%w: 422", outbound.ErrNoChat)
	m.step()
	m.step()
	if len(m.chat.sent) < 2 || m.chat.sent[0].Key != m.chat.sent[1].Key || m.asked(r.Request) != "cy@example.net bob@example.org" {
		t.Errorf("sent %+v, asked %s", m.chat.sent, m.asked(r.Request))
	}
	m.chat.fail = outbound.ErrQueued
	r = m.ask(`{"to":"owner","kind":"question","title":"Again?"}`)
	m.step()
	if rec := m.api("POST", fmt.Sprintf("%s%d/withdraw", fleetapi.PathRequest, r.Request), "lead-token-shop", `{}`); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	m.chat.fail = nil
	m.step()
	if len(m.chat.closed) == 0 {
		t.Error("what KARMAX holds is not closed")
	}
}
