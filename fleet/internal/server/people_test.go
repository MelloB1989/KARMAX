package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

const setupGroups = `groups:
  developers:
    logins: [Ada@example.com, asha@example.com, bela@example.com]
    allow:
      - {api: agents.chat, profiles: [helpdesk], open: 2}
      - {api: files.get, files: [tool]}
  staff:
    domain: example.org
    allow: [{api: agents.chat, profiles: [helpdesk]}]
  lookers:
    logins: [ram@example.com]
    allow: [{api: tasks.view}, {api: people.setup}]
profiles:
  helpdesk: {agents: [agent-07]}
files:
  tool: {dir: tool-files, path: /tool}
`

type peopleOps struct {
	*memberFake
	AgentChatOps
	ClaudeTokenOps
	PeopleOps
}

// newSetupRig is fleetd's part of who is set up, with a real ledger.
func newSetupRig(t *testing.T, yaml, tokens string) (*memberRig, *ledger.DB) {
	t.Helper()
	m, man := newAgentChatRig(t)
	dir := filepath.Join(filepath.Dir(m.file), "tool-files")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"install.sh", "app.tgz"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("made up"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m.write(yaml)
	y := gatewayYAML
	if tokens != "" {
		y += "claude_tokens: " + tokens + "\n"
	}
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	cfg.StateDir = t.TempDir()
	db := openLedger(t, filepath.Join(cfg.StateDir, "fleet.db"))
	f, err := daemon.New(cfg, db, func(string) daemon.Box { return nil }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Log = func(string, ...any) {}
	m.api = Handler(WithAccess(peopleOps{m.f, chatOps{m.f, man}, f, f}, m.g), Tokens{Full: "full", Relay: "relay", Console: "console",
		Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
	m.h = rigListener(m, WithSeen(f.PersonSeen))
	return m, db
}

func (m *memberRig) as(ip, method, path, client string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://100.64.0.1:7878"+path, nil)
	r.RemoteAddr = ip + ":40000"
	if client != "" {
		r.Header.Set(fleetapi.ClientHeader, client)
	}
	rec := httptest.NewRecorder()
	m.h.ServeHTTP(rec, r)
	return rec
}

func (m *memberRig) setup() (out fleetapi.PeopleSetup, by map[string]fleetapi.PersonSetup) {
	m.t.Helper()
	rec := do(m.t, m.api, "GET", fleetapi.PathPeopleSetup, "full", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
		m.t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	by = map[string]fleetapi.PersonSetup{}
	for _, p := range out.People {
		by[p.Login] = p
	}
	return out, by
}

func TestWhoIsSetUp(t *testing.T) {
	t.Parallel()
	m, db := newSetupRig(t, setupGroups, "{required: true}")
	m.g.Tailnet = func(context.Context) ([]tailnet.Who, error) {
		return []tailnet.Who{{Login: "Bob@example.org"}, {Login: "zoe@example.org"}, {Login: "carol@example.org", Shared: true}, {Login: "eve@evil-example.org"}}, nil
	}
	now := time.Now()
	for login, tok := range map[string]ledger.ClaudeToken{
		"ada@example.com":  {Expires: now.Add(300 * 24 * time.Hour)},
		"asha@example.com": {Expires: now.Add(-time.Hour)},
		"bob@example.org":  {Expires: now.Add(300 * 24 * time.Hour), Refused: now},
	} {
		tok.Login, tok.Account, tok.Saved = login, "secret-account", now
		if err := db.PutClaudeToken(tok, []byte("sealed-value")); err != nil {
			t.Fatal(err)
		}
	}
	if rec := m.as(adaIP, "GET", "/tool", "tool/1.4.0"); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, ask := range []string{"HEAD /tool/app.tgz", "GET /tool/none"} { // no fetch
		method, path, _ := strings.Cut(ask, " ")
		m.as(adaIP, method, path, "")
	}
	m.chat(adaIP, `{"profile":"helpdesk"}`)
	ended := m.chat(adaIP, `{"profile":"helpdesk"}`)
	m.do(adaIP, "DELETE", chats+"/"+ended.ID, "")
	m.as(bobIP, "GET", "/v1/whoami", "") // an older client

	out, by := m.setup()
	var order []string
	for _, p := range out.People {
		order = append(order, p.Login)
	}
	if want := []string{"asha@example.com", "bela@example.com", "zoe@example.org", "bob@example.org", "ada@example.com"}; !slices.Equal(order, want) {
		t.Errorf("order %v, want %v", order, want)
	}
	ada := by["ada@example.com"]
	if ada.Client != "tool/1.4.0" || ada.LastFile != "tool/install.sh" || now.Sub(ada.LastFetch) > time.Minute || ada.LastSeen.Before(ada.LastFetch) ||
		ada.Token != "ok" || ada.ChatsOpen != 1 || len(ada.Missing) != 0 || !slices.Equal(ada.Groups, []string{"developers"}) {
		t.Errorf("ada %+v", ada)
	}
	for login, want := range map[string]struct {
		token   string
		missing []string
	}{
		"asha@example.com": {"ended", []string{"visit", "client", "token"}},
		"bela@example.com": {"needed", []string{"visit", "client", "token"}},
		"zoe@example.org":  {"needed", []string{"visit", "client", "token"}},
		"bob@example.org":  {"refused", []string{"client", "token"}},
	} {
		if p := by[login]; p.Token != want.token || !slices.Equal(p.Missing, want.missing) {
			t.Errorf("%s: %+v", login, p)
		}
	}
	if want := (fleetapi.PeopleTotals{People: 5, SetUp: 1, NoVisit: 3, NoClient: 4, NoToken: 4}); out.Totals != want {
		t.Errorf("totals %+v", out.Totals)
	}
	if b := do(t, m.api, "GET", fleetapi.PathPeopleSetup, "full", "").Body.String(); strings.Contains(b, "sealed") || strings.Contains(b, "secret-account") {
		t.Errorf("it says more of a token than its state: %s", b)
	}
	m.g.Tailnet = func(context.Context) ([]tailnet.Who, error) { return nil, errors.New("away") }
	if out, by := m.setup(); out.Warning == "" || by["bob@example.org"].Login == "" || by["zoe@example.org"].Login != "" {
		t.Errorf("without tailscaled: %+v", out)
	}
}

func TestWhoMaySeeWhoIsSetUp(t *testing.T) {
	t.Parallel()
	m, _ := newSetupRig(t, setupGroups, "")
	m.codes(opIP, map[string]int{"GET /v1/people/setup": 200})
	m.codes(ramIP, map[string]int{"GET /v1/people/setup": 200}) // people.setup
	for _, ip := range []string{adaIP, bobIP, sharedIP, eveIP, outIP, friendIP, robotIP, evilIP} {
		m.codes(ip, map[string]int{"GET /v1/people/setup": 403})
	}
	for token, code := range map[string]int{"full": 200, "relay": 403, "console": 403, "lead-token": 403, "": 401} {
		if rec := do(t, m.api, "GET", "/v1/people/setup", token, ""); rec.Code != code {
			t.Errorf("token %q: %d, want %d: %s", token, rec.Code, code, rec.Body)
		}
	}
}

// An admin's device leaves its trace too, a refused one none; without tokens or groups nobody lacks any.
func TestWhoLeavesATrace(t *testing.T) {
	t.Parallel()
	m, _ := newSetupRig(t, strings.Replace(setupGroups, "bela@example.com", "op@example.com, stranger@other.org", 1), "")
	m.as(opIP, "GET", "/tool/app.tgz", "tool/2")
	m.as(evilIP, "GET", "/v1/tasks", "tool/3") // op's login, on a device that is no admin's: refused
	m.write(strings.Replace(setupGroups, "bela@example.com", "op@example.com", 1))
	m.as(outIP, "GET", "/v1/whoami", "tool/4")
	m.write(strings.Replace(setupGroups, "bela@example.com", "op@example.com, stranger@other.org", 1))
	_, by := m.setup()
	if p := by["op@example.com"]; p.LastFile != "tool/app.tgz" || p.Client != "tool/2" || p.Token != "" || len(p.Missing) != 0 {
		t.Errorf("op %+v", p)
	}
	if p := by["stranger@other.org"]; !p.LastSeen.IsZero() || p.Client != "" {
		t.Errorf("who was refused: %+v", p)
	}
	m.write("groups: {}\n")
	if out, _ := m.setup(); len(out.People) != 0 || out.Totals != (fleetapi.PeopleTotals{}) {
		t.Errorf("without groups: %+v", out)
	}
	m.codes(opIP, map[string]int{"GET /v1/tasks": 200, "GET /v1/people/setup": 200})
}

func TestAClientsWord(t *testing.T) {
	t.Parallel()
	for header, want := range map[string]string{
		"": "", "/": "", "/1.0": "", "tool": "tool", "tool/": "tool", "tool/1.4.0": "tool/1.4.0", "tool/1.4.0-rc.1+x/y": "tool/1.4.0-rc.1+xy",
		"to\x1b[31mol é/1\n2": "to31mol/12", strings.Repeat("a", 9000) + "/" + strings.Repeat("1", 9000): strings.Repeat("a", 32) + "/" + strings.Repeat("1", 32),
	} {
		if got := clientOf(header); got != want {
			t.Errorf("%.40q: %q, want %q", header, got, want)
		}
	}
}

// A person who came from a device shared from another tailnet, let in by another group's logins, is not of the domain's group.
func TestASharedVisitIsOfNoDomain(t *testing.T) {
	t.Parallel()
	m, _ := newSetupRig(t, strings.Replace(setupGroups, "\nprofiles:", "\n  viewers:\n    logins: [carol@example.org]\n    allow: [{api: tasks.view}]\nprofiles:", 1), "")
	m.g.Tailnet = func(context.Context) ([]tailnet.Who, error) {
		return []tailnet.Who{{Login: "carol@example.org", Node: "carol.tail9999.ts.net", StableID: "nCAROL", Shared: true}}, nil
	}
	m.codes(sharedIP, map[string]int{"GET /v1/tasks": 200, "POST /v1/chat": 403})
	if _, by := m.setup(); by["carol@example.org"].Login != "" {
		t.Errorf("listed after a visit from a shared device: %+v", by["carol@example.org"])
	}
}

// A setup card is a card and a reason of fixed lists, for the signed-in person alone; only the last one is kept, and
// what is refused is neither kept nor said back.
func TestASetupCardIsOfFixedWords(t *testing.T) {
	t.Parallel()
	m, db := newSetupRig(t, setupGroups, "")
	post := func(ip, body string) *httptest.ResponseRecorder {
		t.Helper()
		return m.do(ip, "POST", fleetapi.PathSetupCard, body)
	}
	if rec := post(adaIP, `{"card":"github","reason":"wrong_account"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"login":"ada@example.com"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := post(bobIP, `{"card":"tools","reason":"missing"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := post(adaIP, `{"card":"claude"}`); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, body := range []string{
		`{"card":"` + secretWords + `"}`,
		`{"card":"github","reason":"` + secretWords + `"}`,
		`{"card":"github","reason":"missing","token":"` + secretWords + `"}`,
		`{"card":"github","account":"ram@example.com"}`,
		`{"card":"/home/op/` + secretWords + `"}`,
		`{"card":"GitHub"}`,
		`{"card":""}`,
		`{}`,
		`{"card":"github"} {"card":"done"}`,
		`not json ` + secretWords,
		`{"card":"github","reason":"` + strings.Repeat("x", 2000) + `"}`,
	} {
		if rec := post(adaIP, body); rec.Code != 400 || strings.Contains(rec.Body.String(), secretWords) || strings.Contains(rec.Body.String(), "example") {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	for _, ip := range []string{sharedIP, eveIP, robotIP, outIP, friendIP} {
		if rec := post(ip, `{"card":"done"}`); rec.Code != 403 {
			t.Errorf("%s: %d %s", ip, rec.Code, rec.Body)
		}
	}
	for token, code := range map[string]int{"full": 403, "relay": 403, "console": 403, "lead-token": 403, "": 401} {
		if rec := do(t, m.api, "POST", fleetapi.PathSetupCard, token, `{"card":"done"}`); rec.Code != code {
			t.Errorf("token %q: %d, want %d: %s", token, rec.Code, code, rec.Body)
		}
	}

	cards, err := db.SetupCards()
	if err != nil || len(cards) != 2 || cards[0].Login != "ada@example.com" || cards[0].Card != "claude" || cards[0].Reason != "" ||
		cards[1].Login != "bob@example.org" || cards[1].Card != "tools" || cards[1].Reason != "missing" || time.Since(cards[1].At) > time.Minute {
		t.Errorf("kept %+v %v", cards, err)
	}
	var got fleetapi.SetupCards
	if rec := do(t, m.api, "GET", fleetapi.PathSetupCard, "full", ""); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Cards) != 2 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if _, by := m.setup(); by["ada@example.com"].Card == nil || by["ada@example.com"].Card.Card != "claude" || by["bela@example.com"].Card != nil {
		t.Errorf("people/setup: %+v", by)
	}
	m.codes(opIP, map[string]int{"GET /v1/setup/card": 200})
	m.codes(ramIP, map[string]int{"GET /v1/setup/card": 200}) // people.setup
	for _, ip := range []string{adaIP, bobIP, sharedIP, eveIP, outIP, friendIP, robotIP, evilIP} {
		m.codes(ip, map[string]int{"GET /v1/setup/card": 403})
	}
	for token, code := range map[string]int{"full": 200, "relay": 403, "console": 403, "lead-token": 403, "": 401} {
		if rec := do(t, m.api, "GET", fleetapi.PathSetupCard, token, ""); rec.Code != code {
			t.Errorf("GET, token %q: %d, want %d: %s", token, rec.Code, code, rec.Body)
		}
	}

	// An admin's device too, and then too many of one person's.
	n := 0
	for ; n < 3*setupCardsPerMinute; n++ {
		rec := post(opIP, `{"card":"memory","reason":"waiting_browser"}`)
		if rec.Code == 429 {
			if rec.Header().Get("Retry-After") == "" {
				t.Errorf("429 without Retry-After")
			}
			break
		}
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	if n != setupCardsPerMinute {
		t.Errorf("refused after %d, want %d", n, setupCardsPerMinute)
	}
	if rec := post(bobIP, `{"card":"done"}`); rec.Code != 200 {
		t.Errorf("another person: %d %s", rec.Code, rec.Body)
	}

	// A member of a group that may not chat (tasks.view, people.setup) sends a card too, and who left the groups keeps
	// their row: the list has everybody who ever sent one.
	m.write(strings.Replace(strings.Replace(setupGroups, "Ada@example.com, ", "", 1), "[ram@example.com]", "[ram@example.com, ada@example.com]", 1))
	m.g.now()
	if rec := post(adaIP, `{"card":"google","reason":"left"}`); rec.Code != 200 {
		t.Fatalf("a member who may not chat: %d %s", rec.Code, rec.Body)
	}
	if err := db.SetSetupCard(ledger.SetupCard{Login: "gone@example.net", Card: "tools", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	got = fleetapi.SetupCards{}
	if rec := do(t, m.api, "GET", fleetapi.PathSetupCard, "full", ""); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var logins []string
	for _, c := range got.Cards {
		logins = append(logins, c.Login)
	}
	if want := []string{"ada@example.com", "bob@example.org", "gone@example.net", "op@example.com"}; !slices.Equal(logins, want) || got.Cards[0].Card != "google" {
		t.Errorf("shown %+v, want %v, ada's at google", got.Cards, want)
	}
}

// A body is one JSON object and nothing after it.
func TestASetupCardIsOneObject(t *testing.T) {
	t.Parallel()
	m, _ := newSetupRig(t, setupGroups, "")
	for _, body := range []string{`{"card":"done"}}`, `{"card":"done"}] JUNK`, `{"card":"done"} x`, `{"card":"done"}{}`, `{"card":"done"} null`} {
		if rec := m.do(adaIP, "POST", fleetapi.PathSetupCard, body); rec.Code != 400 {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	for _, body := range []string{`{"card":"done"}`, ` {"card":"done"} ` + "\n", `{"Card":"done"}`, `{"card":"tools","card":"done"}`} {
		if rec := m.do(adaIP, "POST", fleetapi.PathSetupCard, body); rec.Code != 200 {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}
