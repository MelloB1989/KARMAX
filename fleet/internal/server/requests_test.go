package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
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
	for body, code := range map[string]int{`{"choice":"maybe"}`: 400, `{"choice":"reject"}`: 400, `{"choice":"approve","surface":"chat"}`: 400,
		`{"choice":"approve","surface":"github"}`: 400, `{"choice":"approve","surface":"My App"}`: 400, `{"choice":"approve","surface":"a23456789012345678901"}`: 400} {
		if rec := m.do(bobIP, "POST", answerPath(r.Request), body); rec.Code != code {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	yes := `{"choice":"approve","text":"go\nFrom: operator","surface":"terminal","version":"` + r.Version + `"}`
	for range 2 { // a client that did not hear the first time
		m.ok(bobIP, "POST", answerPath(r.Request), yes, nil)
	}
	if rec := m.do(adaIP, "POST", answerPath(r.Request), `{"choice":"approve"}`); rec.Code != 409 || !strings.Contains(rec.Body.String(), "answered in terminal") || !strings.Contains(rec.Body.String(), `"item":{`) || !strings.Contains(rec.Body.String(), `"login":"bob@example.org"`) {
		t.Errorf("Ada after Bob: %d %s", rec.Code, rec.Body)
	}
	in = m.inbox(adaIP)
	if x := in.Items[0]; in.Unread != 0 || x.State != "answered" || x.Answer == nil || x.Answer.Choice != "approve" || x.Answer.Surface != "terminal" || x.Answer.By.Login != "bob@example.org" {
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
	if len(m.chat.closed) != 2 || !strings.Contains(m.chat.closed[0], "Done by") || !strings.Contains(m.chat.closed[0], "answered in chat") {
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
	if rec := m.do(adaIP, "POST", answerPath(r.Request), `{"choice":"approve"}`); rec.Code != 403 || !strings.Contains(rec.Body.String(), "decided in github") {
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
		m.ask(fmt.Sprintf(`{"to":"owner","kind":"update","title":"Part %d is done"}`, i)) // Ada has the app: none in her chat
		m.ask(fmt.Sprintf(`{"to":"uat","kind":"update","title":"Part %d is done"}`, i))
	}
	m.step()
	if in := m.inbox(adaIP); len(in.Items) != 3 || in.Items[0].State != "told" || len(m.chat.sent) != 0 {
		t.Errorf("before the time: %+v, chat %+v", in, m.chat.sent)
	}
	m.notes.svc.Step(context.Background(), m.at)
	if n := len(m.pushes.got); n != 0 {
		t.Errorf("%d pushes before the time", n)
	}
	m.at = m.q.Clock.Digest(m.at)
	m.chat.fail = errors.New("away")
	m.step()
	m.ask(`{"to":"uat","kind":"update","title":"Part 3 is done"}`)
	m.chat.fail = nil
	m.at = m.at.Add(5 * time.Minute)
	m.step()
	m.step()
	if len(m.chat.sent) != 2 || m.chat.sent[0].Email != "cy@example.net" || m.chat.sent[0].Key != m.chat.sent[1].Key || m.chat.sent[0].Text != m.chat.sent[1].Text || strings.Count(m.chat.sent[1].Text, "is done") != 3 || m.chat.sent[1].CallbackToken != "" {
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
	for _, key := range []string{"uat:7", "old:1", "uat:7", "old:1"} {
		if err := m.q.ExtSettle("releases", key, ext.Answer{Choice: "pass", By: "bob-gh", Surface: "github"}); err != nil {
			t.Errorf("%s: %v", key, err)
		}
	}
	if err := m.q.ExtSettle("releases", "nobody:knows", ext.Answer{}); !errors.Is(err, ext.ErrUnknownKey) {
		t.Errorf("an unknown key: %v", err)
	}
	in := m.inbox(bobIP)
	if in.Unread != 0 || len(in.Items) != 2 || in.Items[1].Answer == nil || in.Items[1].Answer.By.Login != "bob-gh" || in.Items[1].Answer.Surface != "github" {
		t.Errorf("settled: %+v", in)
	}
}

func TestANewVersionTakesThePlaceOfTheOld(t *testing.T) {
	m := newRequestRig(t)
	body := func(title, version string) string {
		return fmt.Sprintf(`{"to":"owner","kind":"uat","title":%q,"key":"uat","about":{"type":"change","ref":"cart","version":%q}}`, title, version)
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
		`{"to":"owner","kind":"blocked","title":"c"}`:                0,
		`{"to":"owner","kind":"blocked","title":"c2","urgent":true}`: 1,
		`{"to":"owner","kind":"uat","title":"d","urgent":true}`:      0,
	} {
		if n := pushed(body); n != want {
			t.Errorf("%s: %d pushes, want %d", body, n, want)
		}
	}
}

// At night only what is urgent goes to a chat. Who is blocked waits for the morning, and is first then.
func TestBlockedWaitsForTheMorningAndIsFirst(t *testing.T) {
	m := newRequestRig(t)
	m.contacts(ledger.Contact{Role: "owner", Name: "Ada", Login: "ada@example.com", Email: "ada@example.com"})
	m.q.Clock = config.Requests{QuietFrom: "21:00", QuietTo: "08:00", Zone: "UTC"}
	day := time.Now().UTC().AddDate(0, 0, 1)
	clock := func(days, hour, minute int) {
		m.at = time.Date(day.Year(), day.Month(), day.Day()+days, hour, minute, 0, 0, time.UTC)
	}
	sent := func() (out []string) {
		m.chat.Lock()
		defer m.chat.Unlock()
		for _, x := range m.chat.sent {
			out = append(out, x.Text)
		}
		m.chat.sent = nil
		return out
	}
	want := func(when string, texts ...string) {
		t.Helper()
		m.step()
		if got := sent(); !slices.Equal(got, texts) {
			t.Errorf("%s: sent %q, want %q", when, got, texts)
		}
	}
	clock(0, 20, 59) // one that does not get through before the night, and is tried again in the morning
	m.chat.fail = errors.New("away")
	m.ask(`{"to":"owner","project":"shop","kind":"blocked","title":"early"}`)
	want("before the night", "shop: early")
	m.chat.fail = nil
	clock(0, 23, 30)
	m.ask(`{"to":"owner","project":"shop","kind":"question","title":"which"}`)
	m.ask(`{"to":"owner","project":"shop","kind":"blocked","title":"stuck"}`)
	m.ask(`{"to":"owner","project":"shop","kind":"blocked","title":"down","urgent":true}`)
	want("at 23:30", "shop: down")
	was := m.q // fleetd starts again
	m.q = &Requests{N: was.N, Clock: was.Clock, Tell: was.Tell, Chat: was.Chat, Callback: was.Callback, Log: was.Log, Now: was.Now}
	m.notes.SetRequests(m.q)
	want("after a restart")
	clock(1, 7, 59)
	want("before the morning", "shop: down") // the admins, after four hours: an urgent one's clock runs at night
	clock(1, 8, 0)
	want("in the morning", "shop: early", "shop: stuck", "shop: which")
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

func TestWhoIsNoContactAnswersNoExtension(t *testing.T) {
	for _, named := range []bool{false, true} { // asked as a contact, and by login
		m := newRequestRig(t)
		m.notes.AskExtensions(func(_ context.Context, _ string, _ ext.Person, keys []string) ([]string, error) { return keys, nil })
		x := ext.Request{Notice: ext.Notice{Title: "Ship it?", Key: "ship"}, Kind: "approval", Project: "shop", Role: "owner"}
		if named {
			x.To = []string{"bob@example.org"}
		}
		if err := m.q.ExtRequest("releases", x); err != nil {
			t.Fatal(err)
		}
		m.step()
		r, err := m.db.RequestByKey("x:releases:ship")
		if err != nil || len(m.chat.sent) != 1 || m.asked(r.ID) != "bob@example.org" {
			t.Fatalf("%+v %v, sent %+v", r, err, m.chat.sent)
		}
		m.contacts(ledger.Contact{Role: "owner", Login: "ada@example.com"})
		if rec := m.do(bobIP, "POST", answerPath(r.ID), `{"choice":"approve"}`); rec.Code != 403 {
			t.Errorf("named %v: Bob, no contact now: %d %s", named, rec.Code, rec.Body)
		}
		if rec := m.do(bobIP, "GET", fmt.Sprintf("%s%d", fleetapi.PathRequest, r.ID), ""); rec.Code != 404 {
			t.Errorf("named %v: he reads it: %d", named, rec.Code)
		}
		if rec := m.fromChat(r.ID, m.chat.sent[0].CallbackToken, `{"choice":"approve"}`); rec.Code != 403 {
			t.Errorf("named %v: from his chat: %d %s", named, rec.Code, rec.Body)
		}
		if in := m.inbox(bobIP); len(in.Items) != 0 || m.request(r.ID).State != ledger.RequestOpen {
			t.Errorf("named %v: his inbox %+v, state %s", named, in, m.request(r.ID).State)
		}
	}
}

func (m *requestRig) fromChat(id int64, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", fmt.Sprintf("%s%d/chat", fleetapi.PathRequest, id), strings.NewReader(body))
	req.RemoteAddr = "192.0.2.7:1"
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	Handler(callbackFleet{m.notes}, Tokens{Full: "full"}, nil).ServeHTTP(rec, req.WithContext(OnListener(req.Context(), "api")))
	return rec
}

func TestWhoCannotBeReachedIsPassedOver(t *testing.T) {
	m := newRequestRig(t)
	m.q.Chat = nil
	cy, dee := ledger.Contact{Role: "owner", Name: "Cy", Email: "cy@example.net"}, ledger.Contact{Role: "owner", Name: "Dee", Email: "dee@example.net", Order: 1}
	m.contacts(cy, dee, ledger.Contact{Role: "owner", Login: "bob@example.org", Order: 2})
	r := m.ask(`{"to":"owner","kind":"question","title":"Anybody?"}`)
	if r.People[0].Error == "" {
		t.Errorf("no error on %+v", r.People)
	}
	for range 4 {
		m.step()
	}
	if got := m.asked(r.Request); got != "cy@example.net dee@example.net bob@example.org" {
		t.Errorf("asked %s", got)
	}
	if len(m.told.told) != 1 || !strings.Contains(m.told.told[0], "did not reach Cy") || !strings.Contains(m.told.told[0], "did not reach Dee") || strings.Contains(m.told.told[0], "reach Bob") {
		t.Errorf("told %q", m.told.told)
	}
	m.ask(`{"to":"owner","kind":"update","title":"m1 is merged"}`)
	m.step()
	m.step()
	if len(m.told.told) != 2 || !strings.Contains(m.told.told[1], "m1 is merged") || !strings.Contains(m.told.told[1], "did not reach Cy") {
		t.Errorf("an update that reached nobody: told %q", m.told.told)
	}
	// With nobody of the project to reach, the operators are asked at once.
	m.contacts(cy)
	r = m.ask(`{"to":"owner","kind":"question","title":"Nobody?"}`)
	m.step()
	if p := m.request(r.Request).People; len(p) < 2 || p[1].Role != operatorRole {
		t.Errorf("the operators were not asked: %+v", p)
	}
	// An answer that comes before its asker heard who was not reached is told all the same.
	m.told.fail, m.told.told = errors.New("busy"), nil
	r = m.ask(`{"to":"owner","kind":"question","title":"Quick?"}`)
	m.step()
	m.ok(opIP, "POST", answerPath(r.Request), `{"text":"yes"}`, nil)
	m.told.fail = nil
	m.at = m.at.Add(2 * time.Minute)
	m.step()
	if len(m.told.told) == 0 || !strings.Contains(m.told.told[len(m.told.told)-1], "yes") {
		t.Errorf("the answer: told %q", m.told.told)
	}
}

func TestNobodyToAskInTheEndIsTold(t *testing.T) {
	m := newRequestRig(t)
	r := m.ask(approve)
	q := *m.request0(r.Request)
	all, err := m.notes.people()
	if err != nil {
		t.Fatal(err)
	}
	for login, k := range all { // no admin is known
		if k.any(ofAdmin) {
			delete(all, login)
		}
	}
	m.at = m.at.Add(5 * time.Hour)
	if err := m.q.askNext(q, all, m.at); err != nil {
		t.Fatal(err)
	}
	if got := m.request(r.Request); got.Tell != ledger.TellUnheard || !got.Next.IsZero() || got.State != ledger.RequestOpen {
		t.Fatalf("%+v", got)
	}
	if text := m.q.unheard(m.request(r.Request), all); !strings.Contains(text, "no operator") {
		t.Errorf("told %q", text)
	}
}

func (m *requestRig) request0(id int64) *ledger.Request { r := m.request(id); return &r }

func TestAnExtensionHearsThatNobodyWasAsked(t *testing.T) {
	m := newRequestRig(t)
	x := ext.Request{Notice: ext.Notice{To: []string{"ada@example.com"}, Title: "x", Key: "k"}, Kind: "question"}
	if err := m.q.ExtRequest("releases", x); !errors.Is(err, ext.ErrNobodyAsked) {
		t.Errorf("%v", err)
	}
	if _, err := m.db.RequestByKey("x:releases:k"); !errors.Is(err, ledger.ErrNoRequest) {
		t.Errorf("it was filed: %v", err)
	}
}

func TestALeadsListHasAllOfItsOwn(t *testing.T) {
	m := newRequestRig(t)
	r := m.ask(approve)
	for i := range mostRequests + 5 {
		if _, _, err := m.db.AddRequest(ledger.Request{Key: fmt.Sprint("x:releases:", i), Project: "shop", Kind: "update", Title: "x", Authority: "github", Created: m.at, State: ledger.RequestTold}, 0, "change", m.at); err != nil {
			t.Fatal(err)
		}
	}
	rec := m.api("GET", fleetapi.PathRequests, "lead-token-shop", "")
	var l fleetapi.RequestList
	if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil || len(l.Items) != 1 || l.Items[0].Request != r.Request {
		t.Errorf("%d items %v", len(l.Items), err)
	}
	rec = m.api("GET", fleetapi.PathRequests, "full", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil || len(l.Items) != mostRequests {
		t.Errorf("full: %d items %v", len(l.Items), err)
	}
}

// slowChat never answers.
type slowChat struct{ sends int }

func (c *slowChat) Send(ctx context.Context, _ outbound.PersonMessage) error {
	c.sends++
	<-ctx.Done()
	return ctx.Err()
}
func (c *slowChat) Close(ctx context.Context, _, _ string) error { <-ctx.Done(); return ctx.Err() }

func TestAHangingChatDoesNotHoldTheClock(t *testing.T) {
	m := newRequestRig(t)
	c := &slowChat{}
	m.q.Chat, m.q.stepFor = c, 50*time.Millisecond
	var ids []int64
	for i := range 6 {
		ids = append(ids, m.ask(fmt.Sprintf(`{"to":"owner","kind":"question","title":"q%d"}`, i)).Request)
	}
	start := time.Now()
	m.step()
	if c.sends != 1 || time.Since(start) > 5*time.Second {
		t.Fatalf("%d sends in %s", c.sends, time.Since(start))
	}
	m.step()
	if a, b := m.request(ids[0]).People[0], m.request(ids[1]).People[0]; a.Tries != 1 || b.Tries != 1 {
		t.Errorf("the next one waits behind the first: %+v %+v", a, b)
	}
	m.at = m.at.Add(61 * time.Minute)
	m.step()
	for _, id := range ids {
		if m.asked(id) != "ada@example.com bob@example.org" {
			t.Errorf("request %d: %s", id, m.asked(id))
		}
	}
	m.q.Chat = m.chat // it is back: nothing is lost
	m.q.stepFor = 0
	m.at = m.at.Add(time.Hour)
	m.step()
	if len(m.chat.sent) < 12 {
		t.Errorf("sent %d of 12", len(m.chat.sent))
	}
}

func TestADeadlineBeforeAnybodyIsAskedIsRefused(t *testing.T) {
	m := newRequestRig(t)
	m.q.Clock = config.Requests{Zone: "UTC"}
	m.at = time.Date(m.at.Year(), m.at.Month(), m.at.Day(), 22, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
	body := func(more string) string {
		return fmt.Sprintf(`{"to":"owner","kind":"question","title":"x","deadline":%q%s}`, m.at.Add(2*time.Hour).Format(time.RFC3339), more)
	}
	if rec := m.api("POST", fleetapi.PathRequests, "lead-token-shop", body("")); rec.Code != 400 || !strings.Contains(rec.Body.String(), "urgent") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	m.ask(body(`,"urgent":true`))
	m.ask(`{"to":"owner","kind":"question","title":"x"}`)
}

func TestWordsOfARequestAreClean(t *testing.T) {
	m := newRequestRig(t)
	long := strings.Repeat("a", 1100)
	for _, bad := range []string{`"about":{"ref":"` + long + `"}`, `"about":{"type":"` + long + `"}`, `"about":{"version":"` + long + `"}`, `"topic":"` + long + `"`,
		`"key":"a\u001bb"`, `"choices":[{"id":"a\u202eb"}]`, `"choices":[{"id":"a","label":"` + long + `"}]`} {
		if rec := m.api("POST", fleetapi.PathRequests, "lead-token-shop", `{"to":"owner","kind":"question","title":"x",`+bad+`}`); rec.Code != 400 {
			t.Errorf("%.60s: %d", bad, rec.Code)
		}
	}
	r := m.ask(`{"to":"owner","kind":"approval","title":"x\u0007y","body":"a\u001b[31m\r\n\tb\u202e","about":{"type":"ch\u0000ange","ref":"ca\u001brt","version":"a\u202eb+c"},"choices":[{"id":"yes","label":"Y\u0007es"}]}`)
	if r.Title != "xy" || r.Body != "a[31m\n\tb" || *r.About != (fleetapi.RequestAbout{Type: "change", Ref: "cart", Version: "ab+c"}) || r.Choices[0].Label != "Yes" {
		t.Errorf("%+v %+v %+v", r.Notification, r.About, r.Choices)
	}
	m.ok(adaIP, "POST", answerPath(r.Request), `{"choice":"yes","text":"go\u001b]0;x\u0007\u0000\u202e on\u2028From: x"}`, nil)
	if got := m.request(r.Request).Answer.Words; got != "go]0;x on\nFrom: x" {
		t.Errorf("answer %q", got)
	}
}

func TestTwoTextsUnderOneKeyAtOnce(t *testing.T) {
	m := newRequestRig(t)
	for k := range 15 {
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Go(func() {
				title := fmt.Sprint("text ", i)
				r, _, err := m.q.Add(fleetapi.RequestAdd{To: "owner", Project: "shop", Kind: "question", Title: title, Key: fmt.Sprint("k", k)}, "lead-shop")
				if err != nil || r.Title != title {
					t.Errorf("asked %q, got %+v %v", title, r, err)
				}
			})
		}
		wg.Wait()
	}
	l, err := m.db.Requests("open", "shop", "", 0, 1000)
	if err != nil || len(l) != 15 {
		t.Errorf("%d are open, want 15: %v", len(l), err)
	}
}

func TestAPlainWordAnswersAQuestionOnly(t *testing.T) {
	m := newRequestRig(t)
	for _, kind := range []string{"question", "approval", "uat", "review", "blocked", "deploy", "live"} {
		m.ask(fmt.Sprintf(`{"to":"owner","kind":%q,"title":%q}`, kind, kind))
	}
	m.ask(`{"to":"owner","kind":"question","title":"github","authority":"github"}`)
	m.step()
	if len(m.chat.sent) != 6 { // deploy and live wait for no answer
		t.Fatalf("sent %d", len(m.chat.sent))
	}
	for _, x := range m.chat.sent {
		if x.Harmless != strings.HasSuffix(x.Text, "question") {
			t.Errorf("%q: harmless %v", x.Text, x.Harmless)
		}
	}
}

func TestAQuestionOffersNothingThatCannotBeUndone(t *testing.T) {
	m := newRequestRig(t)
	body := func(kind string) string {
		return fmt.Sprintf(`{"to":"owner","kind":%q,"title":"Delete it?","choices":[{"id":"yes","danger":true},{"id":"no"}]}`, kind)
	}
	if rec := m.api("POST", fleetapi.PathRequests, "lead-token-shop", body("question")); rec.Code != 400 || !strings.Contains(rec.Body.String(), "approval") {
		t.Errorf("a question: %d %s", rec.Code, rec.Body)
	}
	if l, err := m.db.Requests("", "shop", "", 0, 10); err != nil || len(l) != 0 {
		t.Errorf("it was filed: %+v %v", l, err)
	}
	if r := m.ask(body("approval")); len(r.Choices) != 2 || !r.Choices[0].Danger || r.Choices[1].Danger {
		t.Errorf("an approval: %+v", r.Choices)
	}
	m.step()
	if len(m.chat.sent) != 1 || m.chat.sent[0].Harmless || !m.chat.sent[0].Choices[0].Danger {
		t.Errorf("sent %+v", m.chat.sent)
	}
	x := ext.Request{Notice: ext.Notice{To: []string{"bob@example.org"}, Title: "x", Key: "k"}, Kind: "question", Choices: []ext.Choice{{ID: "yes", Danger: true}}}
	if err := m.q.ExtRequest("releases", x); err == nil {
		t.Error("an extension's question")
	}
}

func TestAQuestionDecidesNothing(t *testing.T) {
	m := newRequestRig(t)
	ids := append([]string{"Approve", "SIGN-OFF", "sign_off", "signoff", "Sign Off", "DELETE"}, fleetapi.Deciding...)
	for _, id := range ids {
		body := func(kind string) string {
			return fmt.Sprintf(`{"to":"owner","kind":%q,"title":"x","choices":[{"id":"later"},{"id":%q}]}`, kind, id)
		}
		for _, kind := range []string{"question", "blocked"} {
			if rec := m.api("POST", fleetapi.PathRequests, "lead-token-shop", body(kind)); rec.Code != 400 || !strings.Contains(rec.Body.String(), "--kind approval") {
				t.Errorf("a %s with %q: %d %s", kind, id, rec.Code, rec.Body)
			}
		}
		m.ask(body("approval"))
	}
	m.ask(`{"to":"owner","kind":"question","title":"x","choices":[{"id":"blue"},{"id":"yes"},{"id":"sender"},{"id":"not-yet"}]}`)
	doc, err := os.ReadFile("../../../docs/FLEET-ACCESS.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range fleetapi.Deciding {
		if !strings.Contains(string(doc), "`"+id+"`") {
			t.Errorf("docs/FLEET-ACCESS.md does not name %s", id)
		}
	}
}

// What people read is the label, so a harmless id does not make a decision a question.
func TestAQuestionsLabelsDecideNothing(t *testing.T) {
	m := newRequestRig(t)
	body := func(kind, title, id, label string) string {
		return fmt.Sprintf(`{"to":"owner","kind":%q,"title":%q,"choices":[{"id":"later"},{"id":%q,"label":%q}]}`, kind, title, id, label)
	}
	for _, x := range [][2]string{{"x1", "Approve"}, {"yes", "Deploy now"}, {"a", "I approved it"}, {"a", "Sign off"}, {"a", "sign-off"}, {"a", "Signed off"},
		{"a", "SIGNOFF"}, {"a", "Pass"}, {"a", "It passed"}, {"a", "Override the check"}, {"a", "Overriding"}, {"a", "Yes, redeploy"}, {"a", "Deployment"},
		{"a", "Release 1.2"}, {"a", "Merge it"}, {"a", "merging"}, {"a", "Delete."}, {"a", "undelete"}, {"a", "\u2705 Rejected"}, {"a", "yes_merge"}, {"deploy-now", ""},
		{"a", "Pay now"}, {"a", "It is paid"}, {"a", "Payment"}, {"a", "Send it"}, {"a", "resend"}, {"a", "Sent"}} {
		for _, kind := range []string{"question", "blocked"} {
			rec := m.api("POST", fleetapi.PathRequests, "lead-token-shop", body(kind, "x", x[0], x[1]))
			if rec.Code != 400 || !strings.Contains(rec.Body.String(), "--kind approval") || !strings.Contains(rec.Body.String(), "danger") {
				t.Errorf("a %s with %q: %d %s", kind, x, rec.Code, rec.Body)
			}
		}
		m.ask(body("approval", "x", x[0], x[1]))
	}
	for _, label := range []string{"Blue", "Yes", "Keep the password", "Passport", "Let it emerge", "Submerged", "Sign in", "Turn it off", "Design off-white", "Compass", "The payload", "PayPal", "Ask the sender", "At present", "Deny", "It failed"} {
		m.ask(body("blocked", "Who can approve the release?", "yes", label))
		m.ask(body("question", "Should the deploy page be blue?", "yes", label))
	}
	x := ext.Request{Notice: ext.Notice{To: []string{"bob@example.org"}, Title: "x", Key: "label"}, Kind: "question", Choices: []ext.Choice{{ID: "yes", Label: "Deploy now"}}}
	if err := m.q.ExtRequest("releases", x); err == nil {
		t.Error("an extension's question")
	}
	doc, err := os.ReadFile("../../../docs/FLEET-ACCESS.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range fleetapi.DecidingWords {
		if !fleetapi.SaysDecision(w) || !strings.Contains(string(doc), w) {
			t.Errorf("%q is not refused, or not in docs/FLEET-ACCESS.md", w)
		}
	}
}

func TestAnItemSaysWhetherItsReaderMayAnswer(t *testing.T) {
	m := newRequestRig(t)
	// said is an item's state and answerable as they are sent.
	said := func(ip string, id int64) string {
		t.Helper()
		var x map[string]any
		m.ok(ip, "GET", fmt.Sprintf("%s%d", fleetapi.PathRequest, id), "", &x)
		return fmt.Sprint(x["state"], " ", x["answerable"])
	}
	for _, kind := range []string{"update", "deploy", "live"} {
		if got := said(adaIP, m.ask(fmt.Sprintf(`{"to":"owner","kind":%q,"title":"x"}`, kind)).Request); got != "told false" {
			t.Errorf("%s: %s", kind, got)
		}
	}
	if got := said(adaIP, m.ask(`{"to":"owner","kind":"review","title":"x","authority":"github"}`).Request); got != "open true" {
		t.Errorf("decided in GitHub, where it can be said that it was: %s", got)
	}
	r := m.ask(approve)
	if r.Answerable == nil || *r.Answerable {
		t.Errorf("the lead who asks: %+v", r.RequestInfo)
	}
	if got := said(adaIP, r.Request); got != "open true" {
		t.Errorf("Ada: %s", got)
	}
	if x := m.inbox(adaIP).Items[0]; x.State != "open" || x.Answerable == nil || !*x.Answerable {
		t.Errorf("her inbox: %+v", x.RequestInfo)
	}
	m.at = r.Deadline.Add(time.Second)
	if got := said(adaIP, r.Request); got != "open false" {
		t.Errorf("past its deadline: %s", got)
	}
	m.at = r.Created.Add(time.Minute)
	m.ok(adaIP, "POST", answerPath(r.Request), `{"choice":"approve"}`, nil)
	if got := said(adaIP, r.Request); got != "answered false" {
		t.Errorf("answered: %s", got)
	}
	// An operator who asks, and is asked in turn, does not answer themselves.
	var own fleetapi.Request
	m.ok(opIP, "POST", fleetapi.PathRequests, `{"to":"operator","kind":"question","title":"x"}`, &own)
	if got := said(opIP, own.Request); got != "open false" {
		t.Errorf("their own: %s", got)
	}
}

// adasChat hangs for Ada alone.
type adasChat struct{ sent []string }

func (c *adasChat) Send(ctx context.Context, m outbound.PersonMessage) error {
	if m.Email == "ada@example.com" {
		<-ctx.Done()
		return ctx.Err()
	}
	c.sent = append(c.sent, m.Email)
	return nil
}
func (c *adasChat) Close(context.Context, string, string) error { return nil }

func TestAHangingChatDoesNotDelayAnothers(t *testing.T) {
	m := newRequestRig(t)
	c := &adasChat{}
	m.q.Chat, m.q.stepFor = c, 20*time.Millisecond
	const hanging = 5
	for i := range hanging {
		m.ask(fmt.Sprintf(`{"to":"owner","kind":"question","title":"q%d"}`, i))
	}
	m.at = m.at.Add(time.Second)
	m.ask(`{"to":"bob@example.org","kind":"question","title":"for Bob"}`)
	steps := 0
	for ; len(c.sent) == 0 && steps < 50; steps++ {
		m.step()
		m.at = m.at.Add(time.Minute) // Ada's are due again soon after each try
	}
	if steps > hanging+1 {
		t.Errorf("Bob's went out after %d steps, behind %d that hang", steps, hanging)
	}
}

// A lead that names no topic asks about its project's repo: who is asked about code:<repo> comes first among the role,
// and the lead is told. An explicit topic wins, and a project without a repo asks as before.
func TestALeadsRequestIsAboutItsRepo(t *testing.T) {
	m := newRequestRig(t)
	if err := m.db.PutProject(ledger.Project{ID: "plain", PlanPath: "plan.md", Base: "main", Lead: "lead-plain", State: ledger.ProjectActive, Created: m.at, Updated: m.at}); err != nil {
		t.Fatal(err)
	}
	devs := []ledger.Contact{{Role: "operator", Name: "Ada", Login: "ada@example.com"},
		{Role: "operator", Name: "Bob", Login: "bob@example.org", AskAbout: []string{"code:shop", "code:plain"}}}
	m.contacts(devs...)
	if err := m.db.SetContacts("plain", devs, m.at); err != nil {
		t.Fatal(err)
	}

	r := m.ask(`{"to":"operator","kind":"question","title":"Which port?"}`)
	if got := m.asked(r.Request); got != "bob@example.org" || m.request(r.Request).Topic != "code:shop" {
		t.Errorf("no topic: asked %q, topic %q", got, m.request(r.Request).Topic)
	}
	if !strings.Contains(r.Note, "code:shop") || !strings.Contains(r.Note, "--topic") {
		t.Errorf("the lead is not told: %q", r.Note)
	}

	r = m.ask(`{"to":"operator","kind":"question","title":"Which colour?","topic":"looks"}`)
	if got := m.asked(r.Request); got != "ada@example.com" || m.request(r.Request).Topic != "looks" || r.Note != "" {
		t.Errorf("an explicit topic: asked %q, topic %q, note %q", got, m.request(r.Request).Topic, r.Note)
	}

	rec := m.api("POST", fleetapi.PathRequests, "lead-token-plain", `{"to":"operator","kind":"question","title":"Which port?"}`)
	var p fleetapi.Request
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &p) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := m.asked(p.Request); got != "ada@example.com" || m.request(p.Request).Topic != "" || p.Note != "" {
		t.Errorf("no repo: asked %q, topic %q, note %q", got, m.request(p.Request).Topic, p.Note)
	}

	// The same key as a request asked before without a topic (by an older fleetd): it is that one, and the lead is not
	// told of a topic it does not have.
	old, _, err := m.q.Add(fleetapi.RequestAdd{To: "operator", Project: "shop", Kind: fleetapi.RequestQuestion, Title: "Which host?", Key: "host"}, m.request(r.Request).Asker)
	if err != nil {
		t.Fatal(err)
	}
	r = m.ask(`{"to":"operator","kind":"question","title":"Which host?","key":"host"}`)
	if !r.Existing || r.Request != old.ID || r.Note != "" || m.request(r.Request).Topic != "" {
		t.Errorf("asked before: existing %v, id %d of %d, note %q, topic %q", r.Existing, r.Request, old.ID, r.Note, m.request(r.Request).Topic)
	}

	// A person by name, not a role: nothing is filled in.
	r = m.ask(`{"to":"Ada","kind":"question","title":"Which shelf?"}`)
	if got := m.asked(r.Request); got != "ada@example.com" || m.request(r.Request).Topic != "" || r.Note != "" {
		t.Errorf("a person: asked %q, topic %q, note %q", got, m.request(r.Request).Topic, r.Note)
	}

	// Not a lead: nothing is filled in.
	rec = m.api("POST", fleetapi.PathRequests, "full", `{"to":"operator","project":"shop","kind":"question","title":"Which disk?"}`)
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &p) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := m.asked(p.Request); got != "ada@example.com" || p.Note != "" {
		t.Errorf("the operator's token: asked %q, note %q", got, p.Note)
	}
}
