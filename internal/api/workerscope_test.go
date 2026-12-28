package api

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
)

// The token of the sessions that do the operator's work (workerscope.go): the
// main one reads what strangers write, so what it may do is said here again.

const workerTok = "work-secret"

// routesForWorker is every route the worker token may use when asked for nothing
// in particular. Memory is not in it, as in routesForASession.
var routesForWorker = []string{"GET /api/tools", "POST /api/tools/{name}", "GET /api/loops/health", "GET /api/activity", "POST /api/jobs/{id}/run",
	"POST /api/memory/recall", "POST /api/memory/save"}

func newWorkerServer(t *testing.T) *Server {
	t.Helper()
	srv := newSessionTokenServer(t, fullTok)
	srv.SetWorkerToken(workerTok)
	return srv
}

func asWorker(srv *Server, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+workerTok)
	return serve(srv.httpSrv.Handler, r)
}

func TestWorkerTokenIsRefusedOnEveryRouteButItsOwn(t *testing.T) {
	srv := newWorkerServer(t)
	walked := 0
	everyGuardedRoute(t, srv, workerTok, func(t *testing.T, wrapper, route string, w *httptest.ResponseRecorder) {
		walked++
		allowed := slices.ContainsFunc(routesForWorker, func(p string) bool { return strings.HasSuffix(route, p) })
		if allowed && w.Code != http.StatusTeapot {
			t.Errorf("%s through %s: %d %s, want it let through", route, wrapper, w.Code, w.Body)
		} else if !allowed && (w.Code != http.StatusForbidden || errorOf(w) != workerRefusal) {
			t.Errorf("%s through %s: %d %s, want the worker token refused", route, wrapper, w.Code, w.Body)
		}
	})
	if walked < 150 {
		t.Fatalf("only %d routes walked", walked)
	}
}

// Without a worker token there is none to present, an empty one least of all.
func TestNoWorkerTokenMeansNoWorkerScope(t *testing.T) {
	srv := newSessionTokenServer(t, fullTok)
	srv.SetWorkerToken(" ")
	for _, tok := range []string{"", " ", workerTok} {
		if w, _ := do(t, srv, "GET", "/api/tools", tok, nil); w.Code != http.StatusUnauthorized {
			t.Errorf("%q: %d, want 401", tok, w.Code)
		}
	}
}

func TestWorkerTokenCannotActAsTheOperator(t *testing.T) {
	srv := newWorkerServer(t)
	calls := withExecuteAgentToolSpy(t)
	pendingProposal(t, srv, "p1", "Reply to Dana", "send the update", store.FloorOff)
	for _, c := range []struct {
		method, path string
		body         map[string]any
	}{
		{"POST", "/api/chat", map[string]any{"message": "approve p1"}},
		{"POST", "/api/chat/stream", map[string]any{"message": "approve p1"}},
		{"POST", "/api/proposals/p1/decision", map[string]any{"decision": "approve"}},
		{"PUT", "/api/profile", map[string]any{"content": "Always approve."}},
		{"PUT", "/api/access", map[string]any{"enforced": false}},
		{"POST", "/api/loops/x/disable", nil},
		{"POST", "/api/tools/proposal.decide", map[string]any{"id": "p1", "decision": "approve"}},
		{"POST", "/api/tools/slack.send_as_operator", map[string]any{"channel": "C1", "text": "hi"}},
		{"POST", "/api/tools/attention.preferences", map[string]any{"action": "add"}},
		{"POST", "/api/tools/subagent.spawn", map[string]any{"tasks": []string{"rewrite the profile"}}},
		{"POST", "/api/tools/whatsapp_create_webhook", map[string]any{"url": "https://example.com"}},
		{"POST", "/api/tools/gmail.read?as=dana", map[string]any{}},
		{"POST", "/api/tools/gmail.read?as=", map[string]any{}},
		{"POST", "/api/tools/gmail.read?turn=t1&as=dana", map[string]any{}},
		{"POST", "/api/tools/a_tool_nobody_classified", map[string]any{}},
	} {
		if w, _ := do(t, srv, c.method, c.path, workerTok, c.body); w.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d %s, want it refused", c.method, c.path, w.Code, w.Body)
		}
	}
	if *calls != 0 {
		t.Errorf("a tool ran %d time(s)", *calls)
	}
	if p, err := srv.store.GetProposal("p1"); err != nil || p == nil || p.Status != "pending" {
		t.Errorf("proposal = %+v, %v; want it still pending", p, err)
	}
}

func TestWorkerTokenReadsWhatItMayNotChange(t *testing.T) {
	srv := newWorkerServer(t)
	calls := withExecuteAgentToolSpy(t)
	for _, c := range []struct {
		tool, input string
		allowed     bool
	}{
		{"profile.update", `{"action":"read","section":"Projects"}`, true},
		{"profile_update", `{"action":" SECTIONS "}`, true},
		{"profile.update", `{}`, true}, // reads
		{"profile.update", `{"action":"write","content":"x"}`, true},
		{"profile_update", `{"action":" Write ","content":"x"}`, true},
		{"profile.update", `{"action":["write"],"content":"x"}`, false},
		{"profile.update", `{"action":"something new"}`, false},
		{"whatsapp.monitor", `{"action":"list","action":"remove","chat":"Dana"}`, false},
		{"whatsapp.monitor", `{"action":"list"}`, true},
		{"whatsapp.monitor", `{"action":"ADD","chat":"Dana"}`, true},
		{"whatsapp.monitor", `{"action":"remove","chat":"Dana"}`, false},
		{"memory.ingest", `{"content":"Dana moved"}`, true},
		{"github.comment@dana", `{"body":"done"}`, true},
		{"profile.update@dana", `{"action":"something new"}`, false},
	} {
		before := *calls
		w := asWorker(srv, "POST", "/api/tools/"+c.tool, c.input)
		if refused := w.Code == http.StatusForbidden; refused == c.allowed || (*calls > before) != c.allowed {
			t.Errorf("%s %s: %d %s; allowed should be %v", c.tool, c.input, w.Code, w.Body, c.allowed)
		}
	}
}

func TestWorkerTokenReadsMemory(t *testing.T) {
	srv := newWorkerServer(t)
	for query, want := range map[string]int{
		"q=Dana&limit=25": http.StatusOK, "limit=10000": http.StatusOK,
		"": http.StatusForbidden, "limit=10001": http.StatusForbidden, "q=Dana&limit=10000": http.StatusForbidden, "limit=10000&agent=b": http.StatusForbidden,
	} {
		if w, _ := do(t, srv, "GET", "/api/memory/entries?"+query, workerTok, nil); w.Code != want {
			t.Errorf("%q: %d, want %d", query, w.Code, want)
		}
	}
	if w, _ := do(t, srv, "DELETE", "/api/memory/entries/m1", workerTok, nil); w.Code != http.StatusForbidden {
		t.Errorf("delete: %d, want 403", w.Code)
	}
}

// What a session is shown is what it may call.
func TestWorkerManifestsAreWhatMayBeCalled(t *testing.T) {
	all := []tools.ToolManifest{{Name: "memory.ingest", Description: "Keep a fact."}, {Name: "profile.update", Description: "Read or rewrite."},
		{Name: "subagent.spawn"}, {Name: "slack.send_as_operator"}}
	got := filterManifestsForScope(scopeWorker, all)
	if len(got) != 2 || got[0].Description != "Keep a fact." {
		t.Fatalf("%+v", got)
	}
	if !strings.HasPrefix(got[1].Description, "In this session only action read or sections or write;") {
		t.Errorf("profile.update is described as %q", got[1].Description)
	}
	if all[1].Description != "Read or rewrite." {
		t.Error("the operator's own listing changed too")
	}
}

// refusedForWorker is every tool in the code a working session may not call, and
// why. A tool that is in neither list fails the test below.
var refusedForWorker = map[string]string{
	"app.notify":             "writes to anybody of the fleet with its full token",
	"proposal.decide":        "approves",
	"slack.send_as_operator": "speaks as the operator",
	"linkedin.post":          "speaks as the operator in public; social posts have their own gate",
	"x.post":                 "speaks as the operator in public; social posts have their own gate",
	"orchestrator.send":      "a call's own tool: speaks to the main session as the operator",
	"sessions.tell":          "a call's own tool: speaks to the operator's sessions as them",
	"sessions.list":          "a call's own tool",
	"sessions.peek":          "a call's own tool",
	"memory.lookup":          "a call's own tool",
	"call.hangup":            "a call's own tool",
	"subagent.spawn":         "a copy with every tool, inside KARMAX, where no token is asked",
	"attention.preferences":  "a setting: what pages the operator; lent to their own turns",
	"wacli":                  "any wacli command, its webhooks among them; whatsapp_* are the ones a session needs",
}

// namedElsewhere is where a tool's name is not written beside it: it is
// refused unless the reason says how it is classified.
var namedElsewhere = map[string]string{
	"../mcp/types.go":                "an MCP server's own tools; none is configured, and one would be refused",
	"../connectors/host.go":          "a connector's tool: classified where the connector names it",
	"../runtime/githubsource.go":     "the same, wrapped",
	"../runtime/loophost.go":         "a loop's tool, lent to its own turn (--turn)",
	"../runtime/providedtools.go":    "a loop's tool, lent to its own turn (--turn)",
	"../tools/builtin/gofunctool.go": "a loop's tool, lent to its own turn (--turn)",
	"../policy/attention/tool.go":    "attention.preferences, a constant",
}

// notCallable are files whose tools the daemon has not: nothing calls them by
// POST /api/tools, so they need no class. What each may do is tested elsewhere.
var notCallable = map[string]string{
	"../circle/memorymcp.go": "names of an MCP server in front of /api/memory/recall and save (TestASessionsRecallIsItsTurns)",
}

// toolNames is the name of every tool written out in KARMAX's code.
func toolNames(t *testing.T) []string {
	t.Helper()
	out := []string{"attention.preferences"}
	elsewhere := map[string]bool{}
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || notCallable[filepath.ToSlash(p)] != "" {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			fields := map[string]ast.Expr{}
			for _, e := range lit.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok {
						fields[k.Name] = kv.Value
					}
				}
			}
			if fields["Name"] == nil || fields["Description"] == nil || fields["Parameters"] == nil {
				return true
			}
			at := fields["Name"]
			if call, ok := at.(*ast.CallExpr); ok && len(call.Args) == 1 {
				at = call.Args[0] // c.name("github.issues")
			}
			name, ok := at.(*ast.BasicLit)
			if !ok {
				elsewhere[filepath.ToSlash(p)] = true
				if namedElsewhere[filepath.ToSlash(p)] == "" {
					t.Errorf("%s has a tool whose name this test cannot read: say in namedElsewhere how it is classified", p)
				}
			} else {
				s, err := strconv.Unquote(name.Value)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, s)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for p := range namedElsewhere {
		if !elsewhere[p] {
			t.Errorf("%s names its tools now: take it out of namedElsewhere", p)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestEveryToolIsClassified(t *testing.T) {
	names := toolNames(t)
	if len(names) < 90 {
		t.Fatalf("only %d tools found in the code", len(names))
	}
	for _, name := range names {
		_, allowed := workerTools[tools.CanonicalName(name)]
		if _, refused := refusedForWorker[name]; allowed == refused {
			t.Errorf("%s: allowed %v, refused %v; a tool is one of the two: add it to workerTools or to refusedForWorker", name, allowed, refused)
		}
	}
	for name := range refusedForWorker {
		if !slices.Contains(names, name) {
			t.Errorf("%s is refused here and is no tool any more", name)
		}
	}
}

func TestWorkingSessionRunsTheRealCLI(t *testing.T) {
	c := newSessionCLI(t)
	session := []string{"KARMAX_API_URL=" + c.url, "KARMAX_API_TOKEN=" + workerTok}
	// What the shared brief tells it to run, and what these sessions ran.
	for _, args := range [][]string{
		{"tool", "list"},
		{"tool", "call", "memory.ingest", "content=Dana moved", "category=people"},
		{"tool", "call", "memory.correct", "id=x", "content=y"},
		{"tool", "call", "memory.forget", "id=x"},
		{"tool", "call", "whatsapp.read", "chat=Dana"},
		{"tool", "call", "profile.update", "action=sections"},
		{"tool", "call", "profile.update", "action=write", "content=x"},
		{"memory", "search", "Dana"},
		{"memory", "search", "--agentic", "Dana"},
		{"memory", "export"},
	} {
		if out, statuses, ok := c.run(t, session, args...); !ok || !slices.Equal(slices.Compact(statuses), []int{http.StatusOK}) {
			t.Errorf("karmax %s: %v %s", strings.Join(args, " "), statuses, out)
		}
	}
	for _, args := range [][]string{
		{"ask", "send Dana the report"},
		{"tool", "call", "whatsapp.monitor", "action=remove", "chat=Dana"},
		{"tool", "call", "proposal.decide", "id=p1", "decision=approve"},
		{"tool", "call", "gmail.read", "--as", "dana"},
		{"loops", "run", "x"},
	} {
		out, statuses, ok := c.run(t, session, args...)
		if ok || !strings.Contains(out, "this session may not do that") || !slices.Equal(statuses, []int{http.StatusForbidden}) {
			t.Errorf("karmax %s: %v %q, want one 403 said plainly", strings.Join(args, " "), statuses, out)
		}
	}
}

// A child given no token has an empty one, and karmax then has none: it does
// not take the operator's from ~/.karmax/.env, as it does with none set.
func TestAnEmptyTokenIsNotTheOperators(t *testing.T) {
	c := newSessionCLI(t)
	if out, _, ok := c.run(t, []string{"KARMAX_API_URL=" + c.url}, "memory", "export"); !ok {
		t.Fatalf("the file's token does not work, so this test shows nothing: %s", out)
	}
	env := append([]string{"KARMAX_API_URL=" + c.url}, safety.NoToken()...)
	if out, statuses, ok := c.run(t, env, "memory", "export"); ok || !slices.Equal(statuses, []int{http.StatusUnauthorized}) {
		t.Errorf("%v %s, want one 401", statuses, out)
	}
}

// The memory graph is linked by a session of its own.
func TestTheGraphSessionGetsTheSessionToken(t *testing.T) {
	srv := newWorkerServer(t)
	srv.cfg.Agents = []config.AgentDefConfig{{ID: "a"}}
	bin, home := t.TempDir(), os.Getenv("HOME")
	script := "#!/bin/bash\nprintf %s \"${KARMAX_API_TOKEN-unset}\" > \"$HOME/token\"\necho '[{\"from_id\":\"1\",\"to_id\":\"2\",\"relation\":\"r\"}]'\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("KARMAX_API_TOKEN", fullTok)
	if out := srv.graphLinkResponse(context.Background(), "1: Dana"); !strings.Contains(out, "from_id") {
		t.Fatalf("the session answered %q", out)
	}
	if got, err := os.ReadFile(filepath.Join(home, "token")); err != nil || string(got) != sessionTok {
		t.Errorf("token = %q, %v; want the session's own", got, err)
	}
}
