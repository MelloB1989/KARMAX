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
	h := server.Tailnet(server.Handler(server.WithDesk(noOps{}, d), server.Tokens{Full: "full"}, nil), people{ada: "ada@example.com", bob: "bob@example.com"},
		noTags{}, &config.Tailnet{Listen: "100.64.0.1:7878", Dist: t.TempDir()}, server.WithGroups(&server.Groups{Path: file, Log: t.Logf}))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr, r.Host = r.Header.Get("X-As")+":40000", "100.64.0.1:7878"
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { cancel(); srv.Close() })
	do := func(ip, method, path, body string) *http.Response {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, method, srv.URL+fleetapi.PathChat+path, strings.NewReader(body))
		req.Header.Set("X-As", ip)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	want := func(ip, method, path, body string, code int) string {
		t.Helper()
		res := do(ip, method, path, body)
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != code {
			t.Fatalf("%s %s: %d %s, want %d", method, path, res.StatusCode, b, code)
		}
		return string(b)
	}
	list := func(ip string) fleetapi.ChatSession {
		t.Helper()
		var l fleetapi.ChatList
		if err := json.Unmarshal([]byte(want(ip, "GET", "", "", 200)), &l); err != nil || len(l.Sessions) != 1 {
			t.Fatalf("%v %+v", err, l)
		}
		return l.Sessions[0]
	}
	stream := func(ip string) func(event, in string) string {
		t.Helper()
		res := do(ip, "GET", "/lead-shop/stream", "")
		if res.StatusCode != 200 {
			t.Fatalf("stream: %d", res.StatusCode)
		}
		in := bufio.NewReader(res.Body)
		return func(event, part string) string {
			t.Helper()
			name := ""
			for {
				line, err := in.ReadString('\n')
				if err != nil {
					t.Fatalf("no %s with %q: %v", event, part, err)
				}
				if v, ok := strings.CutPrefix(line, "event: "); ok {
					name = strings.TrimSpace(v)
				} else if v, ok := strings.CutPrefix(line, "data: "); ok && name == event && strings.Contains(v, part) {
					return v
				}
			}
		}
	}

	if s := list(ada); s.ID != "lead-shop" || s.Kind != "lead" || s.Project != "shop" || s.Question || strings.Join(s.Can, " ") != "send" {
		t.Errorf("ada's list: %+v", s)
	}
	want(ada, "GET", "/private/stream", "", 404)
	adas, bobs := stream(ada), stream(bob)
	adas("status", "")
	want(bob, "POST", "/lead-shop/messages", `{"text":"hi"}`, 403)
	want(ada, "POST", "/lead-shop/messages", `{"text":"paint the shop"}`, 200)
	adas("message", "[ada@example.com] paint the shop")
	bobs("message", "One thing first.")
	adas("question", `"label":"Blue"`)
	bobs("question", `"id":"toolu_1"`)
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
