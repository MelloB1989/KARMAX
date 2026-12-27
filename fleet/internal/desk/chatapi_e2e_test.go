package desk_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/server"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

type noOps struct{ server.Ops }

type noTags struct{}

func (noTags) ResolveDevice(tailnet.Who, time.Time) (fleetapi.Device, error) {
	return fleetapi.Device{}, nil
}
func (noTags) Knocked(tailnet.Who, time.Time) error { return nil }
func (noTags) RightsChanged() <-chan struct{}       { return nil }

type people map[string]string // address → login

func (p people) WhoIs(_ context.Context, addr string) (tailnet.Who, error) {
	login := p[strings.Split(addr, ":")[0]]
	if login == "" {
		return tailnet.Who{}, tailnet.ErrNotPeer
	}
	return tailnet.Who{Login: login, Node: "laptop.tail1234.ts.net", StableID: "n" + login}, nil
}

// web is a desk behind the chat API, asked by several people.
type web struct {
	t   *testing.T
	ctx context.Context
	url string
}

func serve(t *testing.T, d *desk.Manager, file string, who people) *web {
	h := server.Tailnet(server.Handler(server.WithDesk(noOps{}, d), server.Tokens{Full: "full"}, nil), who,
		noTags{}, &config.Tailnet{Listen: "100.64.0.1:7878", Dist: t.TempDir()}, server.WithGroups(&server.Groups{Path: file, Log: t.Logf}))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr, r.Host = r.Header.Get("X-As")+":40000", "100.64.0.1:7878"
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { cancel(); srv.Close() })
	return &web{t, ctx, srv.URL + fleetapi.PathChat}
}

func (w *web) do(ip, method, path, body string) *http.Response {
	w.t.Helper()
	req, _ := http.NewRequestWithContext(w.ctx, method, w.url+path, strings.NewReader(body))
	req.Header.Set("X-As", ip)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	return res
}

func (w *web) want(ip, method, path, body string, code int) string {
	w.t.Helper()
	res := w.do(ip, method, path, body)
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != code {
		w.t.Fatalf("%s %s: %d %s, want %d", method, path, res.StatusCode, b, code)
	}
	return string(b)
}

// stream reads on to the next event of that name with part in it.
func (w *web) stream(ip string) func(event, part string) string {
	w.t.Helper()
	res := w.do(ip, "GET", "/lead-shop/stream", "")
	if res.StatusCode != 200 {
		w.t.Fatalf("stream: %d", res.StatusCode)
	}
	w.t.Cleanup(func() { res.Body.Close() })
	in := bufio.NewReader(res.Body)
	return func(event, part string) string {
		w.t.Helper()
		name := ""
		for {
			line, err := in.ReadString('\n')
			if err != nil {
				w.t.Fatalf("no %s with %q: %v", event, part, err)
			}
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				name = strings.TrimSpace(v)
			} else if v, ok := strings.CutPrefix(line, "data: "); ok && name == event && strings.Contains(v, part) {
				return v
			}
		}
	}
}

// The whole way, on a tmux of its own with a fake claude: ada lists, streams
// and writes to a project's lead, which asks; bob, another person, answers;
// and both see it.
func TestTwoPeopleAndALead(t *testing.T) {
	t.Parallel()
	d := desk.ChatDesk(t, fleetapi.ChatQuestion{ID: "toolu_1", Questions: []fleetapi.ChatQuestionPart{{Header: "Colour", Text: "Which colour do you want?",
		Options: []fleetapi.ChatOption{{Label: "Red", About: "warm"}, {Label: "Blue", About: "cold"}}}}})
	const ada, bob = "100.64.0.21", "100.64.0.22"
	file := filepath.Join(t.TempDir(), custom.File)
	if err := os.WriteFile(file, []byte(`groups:
  writers:
    logins: [ada@example.com]
    allow:
      - {api: desk.view, sessions: ["lead-*"]}
      - {api: desk.send, sessions: ["lead-*"]}
  deciders:
    logins: [bob@example.com]
    allow:
      - {api: desk.view, projects: [shop]}
      - {api: desk.answer, projects: [shop]}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	w := serve(t, d, file, people{ada: "ada@example.com", bob: "bob@example.com"})
	want, stream := w.want, w.stream
	list := func(ip string) fleetapi.ChatSession {
		t.Helper()
		var l fleetapi.ChatList
		if err := json.Unmarshal([]byte(want(ip, "GET", "", "", 200)), &l); err != nil || len(l.Sessions) != 1 {
			t.Fatalf("%v %+v", err, l)
		}
		return l.Sessions[0]
	}

	if s := list(ada); s.ID != "lead-shop" || s.Kind != "lead" || s.Project != "shop" || s.Question || strings.Join(s.Can, " ") != "send" {
		t.Errorf("ada's list: %+v", s)
	}
	want(ada, "GET", "/private/stream", "", 404)
	adas, bobs := stream(ada), stream(bob)
	adas("status", "")
	want(bob, "POST", "/lead-shop/messages", `{"text":"hi"}`, 403)
	want(ada, "POST", "/lead-shop/messages", `{"text":"paint the shop"}`, 200)
	adas("message", `"by":{"name":"ada@example.com","email":"ada@example.com"}`)
	bobs("message", "One thing first.")
	adas("question", `"label":"Blue"`)
	bobs("question", `"id":"toolu_1"`)
	for end := time.Now().Add(5 * time.Second); list(bob).Last == nil && time.Now().Before(end); { // a list may be 2 s old
		time.Sleep(100 * time.Millisecond)
	}
	if s := list(bob); !s.Question || s.Status != fleetapi.ChatAsking || strings.Join(s.Can, " ") != "answer" || s.Last == nil || s.Last.Text != "One thing first." {
		t.Errorf("bob's list: %+v", s)
	}
	const blue = `{"question":"toolu_1","answers":[{"choices":["Blue"]}]}`
	want(ada, "POST", "/lead-shop/answer", blue, 403)
	want(bob, "POST", "/lead-shop/answer", blue, 200)
	for _, s := range []func(string, string) string{adas, bobs} {
		if got := s("question", "toolu_1"); !strings.Contains(got, `"answered":true`) {
			t.Errorf("its end: %s", got)
		}
	}
	want(bob, "POST", "/lead-shop/answer", blue, 409)
}

// A switch over the API, in the /model dialog of a session on a real tmux: it
// is in the open stream of who may switch, and nobody's default is saved.
func TestASwitchInTheStream(t *testing.T) {
	t.Parallel()
	d, saved := desk.SwitchDesk(t)
	settings := filepath.Join(d.ClaudeDir, "settings.json")
	const before = `{"model":"opus"}`
	if err := os.WriteFile(settings, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	const ada, bob = "100.64.0.21", "100.64.0.22"
	file := filepath.Join(t.TempDir(), custom.File)
	if err := os.WriteFile(file, []byte(`groups:
  switchers:
    logins: [ada@example.com]
    allow:
      - {api: desk.view, sessions: ["lead-*"]}
      - {api: desk.send, sessions: ["lead-*"], models: [sonnet, haiku], efforts: [low, high]}
  readers:
    logins: [bob@example.com]
    allow:
      - {api: desk.view, sessions: ["lead-*"]}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	w := serve(t, d, file, people{ada: "ada@example.com", bob: "bob@example.com"})
	adas, bobs := w.stream(ada), w.do(bob, "GET", "/lead-shop/stream", "")
	defer bobs.Body.Close()
	if first := adas("settings", ""); !strings.Contains(first, `"may":{"models":[{"id":"sonnet"`) || strings.Contains(first, `"id":"opus"`) {
		t.Errorf("at the start: %s", first)
	}
	w.want(bob, "POST", "/lead-shop/settings", `{"model":"haiku"}`, 403)
	w.want(ada, "POST", "/lead-shop/settings", `{"model":"opus"}`, 403)
	w.want(ada, "POST", "/lead-shop/settings", `{"model":"haiku","effort":"max"}`, 403)
	for _, x := range []struct{ body, model, effort string }{
		{`{"model":"haiku","effort":"high"}`, "haiku", "high"},
		{`{"effort":"low"}`, "haiku", "low"},
		{`{"model":"sonnet"}`, "sonnet", ""},
	} {
		w.want(ada, "POST", "/lead-shop/settings", x.body, 200)
		at := time.Now()
		got := adas("settings", `{"model":{"id":"`+x.model+`"`)
		for x.effort != "" && !strings.Contains(got, `"effort":"`+x.effort) { // left out when it is not known
			got = adas("settings", "")
		}
		if took := time.Since(at); took > 3*time.Second {
			t.Errorf("%s: in the stream after %s", x.body, took)
		}
		var one fleetapi.ChatSession
		if err := json.Unmarshal([]byte(w.want(bob, "GET", "/lead-shop", "", 200)), &one); err != nil || one.Settings == nil || one.Settings.Model == nil ||
			one.Settings.Model.ID != x.model || one.Settings.May != nil || x.effort != "" && one.Settings.Effort != x.effort {
			t.Errorf("%s, as bob sees it: %v %+v", x.body, err, one.Settings)
		}
	}
	// Once the session is gone the reader's stream ends, and it never spoke of settings.
	if err := d.End(w.ctx, "lead-shop"); err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(bobs.Body); err != nil || !strings.Contains(string(b), "event: status") || strings.Contains(string(b), "event: settings") {
		t.Errorf("the reader's stream: %v %s", err, b)
	}
	if b, err := os.ReadFile(saved); err == nil {
		t.Errorf("a default was saved: %q", b)
	}
	if b, _ := os.ReadFile(settings); string(b) != before {
		t.Errorf("settings.json is now %s", b)
	}
}
