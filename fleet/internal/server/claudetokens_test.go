package server

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/quotaprobe"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// madeUp is a token nobody has: the words in the middle say what the fake Anthropic answers.
func madeUp(says string) string {
	return "sk-ant-" + "oat01-made-up-" + says + strings.Repeat("-Zq7", 8)
}

const madeUpMark = "-Zq7-Zq7" // in every made-up value, and in nothing else

type fakeAnthropic struct {
	mu    sync.Mutex
	asked int
	srv   *httptest.Server
}

func newFakeAnthropic(t *testing.T) *fakeAnthropic {
	a := &fakeAnthropic{}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.asked++
		a.mu.Unlock()
		tok := r.Header.Get("Authorization")
		h := w.Header()
		h.Set("anthropic-ratelimit-unified-5h-utilization", "0.1")
		h.Set("anthropic-ratelimit-unified-7d-utilization", "0.2")
		h.Set("anthropic-organization-id", "org-company")
		switch {
		case strings.Contains(tok, "refuse"):
			w.WriteHeader(401)
			fmt.Fprintf(w, `{"type":"error","error":{"type":"authentication_error","message":"no such token %s"}}`, tok)
		case strings.Contains(tok, "away"):
			w.WriteHeader(529)
			fmt.Fprintf(w, `{"type":"error","error":{"type":"overloaded_error","message":%q}}`, tok)
		case strings.Contains(tok, "private"):
			h.Set("anthropic-organization-id", "org-private")
			fmt.Fprint(w, `{"type":"message"}`)
		case strings.Contains(tok, "nameless"):
			h.Del("anthropic-organization-id")
			fmt.Fprint(w, `{"type":"message"}`)
		default:
			fmt.Fprint(w, `{"type":"message"}`)
		}
	}))
	t.Cleanup(a.srv.Close)
	return a
}

type tokenOps struct {
	*memberFake
	ClaudeTokenOps
}

type tokenRig struct {
	*memberRig
	a    *fakeAnthropic
	dir  string
	said *bytes.Buffer // every answer and log line
	db   *ledger.DB
	mu   sync.Mutex
}

func (r *tokenRig) note(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.said.WriteString(s + "\n")
}

func (r *tokenRig) ask(ip, method, path, body string) *httptest.ResponseRecorder {
	r.t.Helper()
	rec := r.do(ip, method, path, body)
	r.note(fmt.Sprint(rec.Code, rec.Header(), rec.Body))
	return rec
}

// open starts fleetd's part anew on the same folder, with another section claude_tokens.
func (r *tokenRig) open(section string) {
	r.t.Helper()
	y := gatewayYAML
	if section != "" {
		y += "claude_tokens: " + section + "\n"
	}
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		r.t.Fatal(err)
	}
	cfg.StateDir = r.dir
	if r.db != nil {
		r.db.Close()
	}
	if r.db, err = ledger.Open(filepath.Join(r.dir, "fleet.db")); err != nil {
		r.t.Fatal(err)
	}
	f, err := daemon.New(cfg, r.db, func(string) daemon.Box { return nil }, nil, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	f.Log = func(format string, args ...any) { r.note(fmt.Sprintf(format, args...)) }
	f.SetClaudeTokens(quotaprobe.Prober{URL: r.a.srv.URL})
	r.api = Handler(WithAccess(tokenOps{r.f, f}, r.g), Tokens{Full: "full", Relay: "relay"}, nil)
	r.h = rigListener(r.memberRig)
}

func newTokenRig(t *testing.T, section string) *tokenRig {
	r := &tokenRig{memberRig: newMemberRig(t, memberGroups), a: newFakeAnthropic(t), dir: t.TempDir(), said: &bytes.Buffer{}}
	r.open(section)
	t.Cleanup(func() {
		r.db.Close()
		r.mu.Lock()
		defer r.mu.Unlock()
		if s := r.said.String(); strings.Contains(s, madeUpMark) {
			t.Errorf("a value was said:\n%s", s)
		}
		files, _ := filepath.Glob(filepath.Join(r.dir, "*"))
		for _, p := range files {
			if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(madeUpMark)) {
				t.Errorf("a value is in %s", filepath.Base(p))
			}
		}
	})
	return r
}

func putToken(says string) string {
	return fmt.Sprintf(`{"value":%q,"account":"asha@example.com"}`, madeUp(says))
}

func toldToken(says string) string {
	return fmt.Sprintf(`{"value":%q,"account":"asha@example.com","pool_told":true}`, madeUp(says))
}

const mine = "/v1/claude-tokens/me"

func has(t *testing.T, rec *httptest.ResponseRecorder, code int, want ...string) {
	t.Helper()
	if rec.Code != code {
		t.Errorf("%d, want %d: %s", rec.Code, code, rec.Body)
	}
	for _, w := range want {
		not := strings.HasPrefix(w, "!")
		if strings.Contains(rec.Body.String(), strings.TrimPrefix(w, "!")) == not {
			t.Errorf("want %s in: %s", w, rec.Body)
		}
	}
}

func TestAPersonsClaudeTokenOverTheAPI(t *testing.T) {
	r := newTokenRig(t, "{required: true}")
	has(t, r.ask(adaIP, "GET", "/v1/whoami", ""), 200, `"claude_token":"needed"`, "!claude_pool")
	has(t, r.ask(adaIP, "GET", mine, ""), 200, `"login":"ada@example.com"`, `"state":"needed"`, "!saved_at", "!last_good_at", "!expires_at", "!account")
	has(t, r.ask(adaIP, "PUT", mine, putToken("ada")), 200, `"state":"ok"`, `"saved_at":"`, `"last_good_at":"`, `"expires_at":"`, `"account":"asha@example.com"`, "!pool_told")
	has(t, r.ask(adaIP, "GET", "/v1/whoami", ""), 200, `"claude_token":"ok"`)
	has(t, r.ask(adaIP, "GET", "/v1/whoami?detail=1", ""), 200, `"claude_token":"ok"`)

	// Another person has their own, and never this one.
	has(t, r.ask(bobIP, "GET", mine, ""), 200, `"login":"bob@example.org"`, `"state":"needed"`)
	has(t, r.ask(bobIP, "PUT", mine, `{"login":"ada@example.com","name":"ada@example.com",`+putToken("bob")[1:]), 200, `"login":"bob@example.org"`)
	has(t, r.ask(bobIP, "GET", "/v1/claude-tokens", ""), 403)
	has(t, r.ask(bobIP, "DELETE", "/v1/claude-tokens/ada@example.com", ""), 403)
	has(t, r.ask(bobIP, "GET", "/v1/claude-tokens/ada@example.com", ""), 403)
	has(t, r.ask(bobIP, "PUT", "/v1/claude-tokens/ada@example.com", putToken("bob")), 403)

	has(t, r.ask(opIP, "GET", "/v1/claude-tokens", ""), 200, `"ada@example.com"`, `"bob@example.org"`, `"pool_told":false`, `"orgs_checked":false`)
	r.open("{required: true}") // a restart
	has(t, r.ask(adaIP, "GET", mine, ""), 200, `"state":"ok"`)
	has(t, r.ask(opIP, "DELETE", "/v1/claude-tokens/Ada@Example.com", ""), 200, `"ok":true`)
	has(t, r.ask(opIP, "DELETE", "/v1/claude-tokens/ada@example.com", ""), 404, `"code":"no_token"`)
	has(t, r.ask(adaIP, "GET", "/v1/whoami", ""), 200, `"claude_token":"needed"`)
	has(t, r.ask(bobIP, "GET", mine, ""), 200, `"state":"ok"`)
}

func TestWhoHasNoClaudeTokenHere(t *testing.T) {
	r := newTokenRig(t, "{required: true, pool: true}")
	all := []string{"GET " + mine, "PUT " + mine, "GET /v1/claude-tokens", "DELETE /v1/claude-tokens/ada@example.com",
		"PUT /v1/claude-tokens/ada@example.com/agent", "DELETE /v1/claude-tokens/ada@example.com/agent"}
	for _, a := range all {
		method, path, _ := strings.Cut(a, " ")
		for _, ip := range []string{sharedIP, robotIP, taggedIP} {
			has(t, r.ask(ip, method, path, putToken("x")), 403, `"code":"not_you"`)
		}
		for _, ip := range []string{ramIP, eveIP, outIP} { // a guest, and people it does not know
			has(t, r.ask(ip, method, path, putToken("x")), 403, `!"code"`)
		}
		for _, tok := range []string{"relay", "full", "wrong"} { // an agent, the orchestrator, anybody: no token is a person
			rec := do(t, r.api, method, path, tok, putToken("x"))
			r.note(rec.Body.String())
			if rec.Code != 403 && rec.Code != 401 {
				t.Errorf("%s with the token %s: %d %s", a, tok, rec.Code, rec.Body)
			}
		}
		for _, ip := range []string{adaIP, opIP} {
			for k, v := range map[string]string{"Origin": "https://page.example.com", "Sec-Fetch-Site": "same-origin"} {
				req := httptest.NewRequest(method, "http://100.64.0.1:7878"+path, strings.NewReader(putToken("x")))
				req.RemoteAddr = ip + ":4000"
				req.Header.Set(k, v)
				rec := httptest.NewRecorder()
				r.h.ServeHTTP(rec, req)
				if has(t, rec, 403); ip == opIP || path == mine {
					has(t, rec, 403, "web page")
				}
			}
		}
		// fleetd's own machine: every session there would pass for its owner.
		self := fakeWho{"100.64.0.1": tailnet.Who{Login: "ada@example.com", Node: "here.tail1234.ts.net", StableID: "nHERE"}}
		h := Tailnet(r.api, self, r.d, &config.Tailnet{Listen: "100.64.0.1:7878", Dist: t.TempDir()}, WithGroups(r.g))
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "http://100.64.0.1:7878"+path, strings.NewReader(putToken("x")))
		req.RemoteAddr = "100.64.0.1:4000"
		h.ServeHTTP(rec, req)
		has(t, rec, 403, `"code":"not_you"`)
	}
	for _, ip := range []string{ramIP} {
		has(t, r.ask(ip, "GET", "/v1/whoami", ""), 200, "!claude_")
	}
	if b := do(t, r.api, "GET", "/v1/whoami", "relay", "").Body.String(); strings.Contains(b, "claude_") {
		t.Errorf("an agent is asked for a token: %s", b)
	}
	if r.a.asked != 0 {
		t.Errorf("Anthropic was asked %d times", r.a.asked)
	}
	if ts, err := r.db.ClaudeTokens(); err != nil || len(ts) != 0 {
		t.Errorf("stored: %v %v", ts, err)
	}
}

func TestATokenThatIsNotWellIsNotStored(t *testing.T) {
	r := newTokenRig(t, "{required: true, orgs: [org-company]}")
	has(t, r.ask(adaIP, "PUT", mine, putToken("before")), 200)
	for _, c := range []struct {
		body string
		code int
		word string
	}{
		{`{"value":"a password` + madeUpMark + `"}`, 400, "bad_token"},
		{`{"value":5}`, 400, "bad_token"},
		{madeUp("not json"), 400, "bad_token"},
		{`{"value":"` + madeUp("big") + strings.Repeat("a", 4<<10) + `"}`, 400, "bad_token"},
		{putToken("private"), 403, "wrong_account"},
		{putToken("refuse"), 422, "refused"},
		{putToken("away"), 502, "claude_away"},
		{putToken("nameless"), 502, "claude_away"},
	} {
		has(t, r.ask(adaIP, "PUT", mine, c.body), c.code, `"code":"`+c.word+`"`, `"error":"`)
	}
	has(t, r.ask(adaIP, "GET", mine, ""), 200, `"state":"ok"`)
	has(t, r.ask(adaIP, "PUT", mine, putToken("again")), 200)
	rec := r.ask(adaIP, "PUT", mine, putToken("too many"))
	if has(t, r.ask(adaIP, "PUT", mine, putToken("many")), 429, `!"code"`); rec.Code != 400 {
		t.Errorf("a token with a space: %d", rec.Code)
	}
	if s := r.ask(adaIP, "PUT", mine, putToken("many")).Header().Get("Retry-After"); s == "" || s == "0" {
		t.Errorf("Retry-After %q", s)
	}
	has(t, r.ask(bobIP, "PUT", mine, putToken("bob")), 200) // another's tries are their own
	has(t, r.ask(opIP, "GET", "/v1/claude-tokens", ""), 200, `"orgs_checked":true`)
	if err := os.Chmod(filepath.Join(r.dir, "secrets.key"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.open("{required: true, orgs: [org-company]}")
	asked := r.a.asked
	has(t, r.ask(adaIP, "PUT", mine, putToken("vault")), 503)
	if r.a.asked != asked {
		t.Error("a token that cannot be kept was tried")
	}
	r.db.Close()
	has(t, r.ask(adaIP, "GET", mine, ""), 503)
	has(t, r.ask(opIP, "GET", "/v1/claude-tokens", ""), 503)
	has(t, r.ask(adaIP, "GET", "/v1/whoami", ""), 200, "!claude_token")
}

func TestThePersonIsToldOfThePoolFirst(t *testing.T) {
	r := newTokenRig(t, "{required: true}")
	has(t, r.ask(adaIP, "PUT", mine, putToken("ada")), 200, `"state":"ok"`)
	r.open("{required: true, pool: true}") // switched on later
	has(t, r.ask(adaIP, "GET", "/v1/whoami", ""), 200, `"claude_token":"needed"`, `"claude_pool":true`)
	has(t, r.ask(adaIP, "GET", mine, ""), 200, `"state":"needed"`, `"saved_at":"`, `"last_good_at":"`, `"expires_at":"`, `"account":"asha@example.com"`)
	has(t, r.ask(bobIP, "GET", mine, ""), 200, `"state":"needed"`, "!saved_at", "!last_good_at", "!expires_at", "!account")
	has(t, r.ask(opIP, "GET", "/v1/claude-tokens", ""), 200, `"pool_told":false`)
	has(t, r.ask(adaIP, "PUT", mine, toldToken("ada2")), 200, `"state":"ok"`)
	has(t, r.ask(adaIP, "GET", "/v1/whoami", ""), 200, `"claude_token":"ok"`, `"claude_pool":true`)
	has(t, r.ask(opIP, "GET", "/v1/claude-tokens", ""), 200, `"pool_told":true`)
	has(t, r.ask(adaIP, "PUT", mine, putToken("ada3")), 200, `"state":"needed"`) // not said is false
	r.open("{required: true}")                                                   // and off again
	has(t, r.ask(adaIP, "GET", "/v1/whoami", ""), 200, `"claude_token":"ok"`, "!claude_pool")
}

func TestClaudeTokensNotRequiredOrOff(t *testing.T) {
	r := newTokenRig(t, "{pool: true}")
	has(t, r.ask(adaIP, "GET", "/v1/whoami", ""), 200, "!claude_token", `"claude_pool":true`)
	has(t, r.ask(adaIP, "PUT", mine, toldToken("ada")), 200, `"state":"ok"`)
	r.open("")
	has(t, r.ask(adaIP, "GET", "/v1/whoami", ""), 200, "!claude_")
	has(t, r.ask(adaIP, "GET", mine, ""), 404, `!"code"`)
	has(t, r.ask(adaIP, "PUT", mine, putToken("ada")), 404, `!"code"`)
	has(t, r.ask(opIP, "GET", "/v1/claude-tokens", ""), 200, "ada@example.com")
	has(t, r.ask(opIP, "DELETE", "/v1/claude-tokens/ada@example.com", ""), 200)
}

// A crash on the way says nothing of the body either.
func TestACrashSaysNoToken(t *testing.T) {
	r := newTokenRig(t, "{required: true}")
	var out bytes.Buffer
	was := log.Writer()
	log.SetOutput(io.MultiWriter(&out, io.Discard))
	defer log.SetOutput(was)
	r.api = Handler(WithAccess(tokenOps{r.f, nil}, r.g), Tokens{Full: "full"}, nil) // nil: it panics where it is asked
	r.h = rigListener(r.memberRig)
	rec := r.ask(adaIP, "PUT", mine, putToken("crash"))
	if rec.Code != 500 || !strings.Contains(out.String(), "nil pointer") || strings.Contains(out.String(), madeUpMark) {
		t.Errorf("%d %s", rec.Code, out.String())
	}
}

func TestATokenAsAnAgentsLoginOverTheAPI(t *testing.T) {
	r := newTokenRig(t, "{required: true, pool: true}")
	has(t, r.ask(adaIP, "PUT", mine, toldToken("ada")), 200)
	const of = "/v1/claude-tokens/ada@example.com/agent"
	for _, ip := range []string{adaIP, bobIP} { // its owner is no admin
		has(t, r.ask(ip, "PUT", of, `{"agent":"agent-03"}`), 403)
		has(t, r.ask(ip, "DELETE", of, ""), 403)
	}
	has(t, r.ask(opIP, "PUT", of, `{}`), 400)
	has(t, r.ask(opIP, "PUT", of, `{"agent":"agent-99"}`), 400)
	has(t, r.ask(opIP, "PUT", "/v1/claude-tokens/bob@example.org/agent", `{"agent":"agent-03"}`), 404, `"code":"no_token"`)
	has(t, r.ask(opIP, "PUT", of, `{"agent":"agent-03"}`), 200, `"ok":true`, `"agent":"agent-03"`)
	has(t, r.ask(opIP, "GET", "/v1/claude-tokens", ""), 200, `"agent":"agent-03"`, `"agent_waits":true`)
	has(t, r.ask(adaIP, "GET", mine, ""), 200, "!agent")
	has(t, r.ask(opIP, "DELETE", of, ""), 200, `"agent":"agent-03"`)
	has(t, r.ask(opIP, "DELETE", of, ""), 404, `"code":"no_token"`)
}
