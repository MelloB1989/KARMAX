package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"go.uber.org/zap"
)

// The token every Claude session KARMAX starts is given (Server.browserToken)
// is for the browser tool and for searching memory. These tests hold it to
// that on every route the server has. The routes are read from the mux itself, so one added later is
// covered without anybody adding it here.

const sessionTok = "session-secret"

// routesForASession is everything the session token may reach whatever it asks
// there. Written out again here on purpose: widening browserScopedRoutes has
// to be said twice. Memory search is not in it: the walk asks that route for
// no search in particular, which is refused (see TestSessionTokenMaySearchMemory).
var routesForASession = []string{"GET /api/tools", "POST /api/tools/{name}", "POST /api/memory/recall", "POST /api/memory/save"}

// openRoutes ask nobody for a credential, so no token's scope applies. A new
// route that skips auth() fails the walk until it is named here.
var openRoutes = []string{
	"/api/ping",
	"/debug/goroutines", // loopback only
	// Pairing: these prove a one-time secret of their own.
	"GET /api/device/pair/challenge",
	"POST /api/device/pair",
	"POST /api/device/pair/code",
}

// memoriesOfDana is more than one search returns.
const memoriesOfDana = 40

// newSessionTokenServer is a server with both tokens. If the check under test
// is broken a real handler may run, so nothing of this machine is in reach.
func newSessionTokenServer(t *testing.T, full string) *Server {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("KARMAX_BROWSER_PATH", filepath.Join(home, "no-browser"))
	srv := newScopeTestServer(t, full, sessionTok)
	srv.cfg.Karmax.DataDir = filepath.Join(home, ".karmax")
	srv.mem = memory.NewFactory(filepath.Join(home, ".karmax", "memory"), srv.store, zap.NewNop())
	for i := range memoriesOfDana {
		if err := srv.store.InsertMemoryEntry(store.StoredMemoryEntry{ID: fmt.Sprint("m", i), AgentID: "a", Namespace: "a",
			Role: "memory", Content: fmt.Sprintf("Dana fact %d", i), Tags: "[]", Importance: 2, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	return srv
}

// registeredPatterns lists what a ServeMux serves. net/http has no public way
// to ask, so this reads its index; TestRegisteredPatterns fails if a Go
// release moves it.
func registeredPatterns(t *testing.T, h http.Handler) []string {
	t.Helper()
	index := reflect.ValueOf(h.(*http.ServeMux)).Elem().FieldByName("index")
	if !index.IsValid() {
		t.Fatal("http.ServeMux keeps its patterns somewhere else now: update registeredPatterns")
	}
	var out []string
	add := func(patterns reflect.Value) {
		for i := range patterns.Len() {
			out = append(out, patterns.Index(i).Elem().FieldByName("str").String())
		}
	}
	add(index.FieldByName("multis"))
	for it := index.FieldByName("segments").MapRange(); it.Next(); {
		add(it.Value())
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestRegisteredPatterns(t *testing.T) {
	want := []string{"/", "/any", "/tree/", "DELETE /a/{id}/b", "GET /a/{id}", "GET /rest/{path...}", "POST /a"}
	mux := http.NewServeMux()
	for _, p := range want {
		mux.HandleFunc(p, func(http.ResponseWriter, *http.Request) {})
	}
	if got := registeredPatterns(t, mux); !slices.Equal(got, want) {
		t.Fatalf("patterns = %q, want %q", got, want)
	}
}

var wildcard = regexp.MustCompile(`\{[^}]*\}`)

// requestsFor makes a request per method that pattern serves.
func requestsFor(t *testing.T, mux http.Handler, pattern string) []*http.Request {
	t.Helper()
	methods := []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
	path := pattern
	if m, p, ok := strings.Cut(pattern, " "); ok {
		methods, path = []string{m}, p
	}
	path = wildcard.ReplaceAllString(path, "x1")
	// Whatever a handler reached by mistake starts, it starts cancelled.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out []*http.Request
	for _, m := range methods {
		r := httptest.NewRequest(m, path, strings.NewReader("{}")).WithContext(ctx)
		r.RemoteAddr = "100.64.0.50:1234" // a tailnet peer, as in do()
		if _, got := mux.(*http.ServeMux).Handler(r); got != pattern {
			t.Fatalf("%s %s is served by %q, want %q", m, path, got, pattern)
		}
		out = append(out, r)
	}
	return out
}

func errorOf(w *httptest.ResponseRecorder) string {
	var out struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out.Error
}

func refusedAsSession(w *httptest.ResponseRecorder) bool {
	return w.Code == http.StatusForbidden && errorOf(w) == sessionTokenRefusal
}

func serve(h http.Handler, r *http.Request) (w *httptest.ResponseRecorder) {
	w = httptest.NewRecorder()
	defer func() {
		if p := recover(); p != nil { // a handler ran, on a server with almost nothing behind it
			w = httptest.NewRecorder()
			w.WriteHeader(http.StatusInternalServerError)
		}
	}()
	h.ServeHTTP(w, r)
	return w
}

// everyGuardedRoute calls check for each route of srv behind each of the three
// wrappers routes are registered with, and a handler that only says it was
// reached: the full token cannot be walked over the real handlers, which
// start browsers and install loops.
func everyGuardedRoute(t *testing.T, srv *Server, cred string, check func(t *testing.T, wrapper, pattern string, w *httptest.ResponseRecorder)) {
	t.Helper()
	patterns := registeredPatterns(t, srv.httpSrv.Handler)
	for name, wrap := range map[string]func(http.HandlerFunc) http.HandlerFunc{
		"auth": srv.auth, "appAuth": srv.appAuth, "chatAuth": srv.chatAuth,
	} {
		mux := http.NewServeMux()
		for _, p := range patterns {
			mux.HandleFunc(p, wrap(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
		}
		for _, p := range patterns {
			for _, r := range requestsFor(t, mux, p) {
				if id, key, ok := parseCred(cred); ok {
					signRequest(r, id, key, []byte("{}"), time.Now())
				} else {
					r.Header.Set("Authorization", "Bearer "+cred)
				}
				check(t, name, r.Method+" "+p, serve(mux, r))
			}
		}
	}
}

func allowedForASession(methodAndPattern string) bool {
	return slices.ContainsFunc(routesForASession, func(p string) bool { return strings.HasSuffix(methodAndPattern, p) })
}

func TestSessionTokenIsRefusedOnEveryRouteButItsOwn(t *testing.T) {
	srv := newSessionTokenServer(t, fullTok)

	// First with handlers that do nothing: were the check broken, the walk
	// over the real ones below would run them.
	everyGuardedRoute(t, srv, sessionTok, func(t *testing.T, wrapper, route string, w *httptest.ResponseRecorder) {
		if allowed := allowedForASession(route); allowed && w.Code != http.StatusTeapot {
			t.Errorf("%s through %s: %d %s, want it let through", route, wrapper, w.Code, w.Body)
		} else if !allowed && !refusedAsSession(w) {
			t.Errorf("%s through %s: %d %s, want the session token refused", route, wrapper, w.Code, w.Body)
		}
	})
	if t.Failed() {
		t.FailNow()
	}

	calls := withExecuteAgentToolSpy(t)
	mux := srv.httpSrv.Handler
	patterns := registeredPatterns(t, mux)
	for _, p := range append(slices.Clone(openRoutes), routesForASession...) {
		if !slices.Contains(patterns, p) {
			t.Errorf("%q is listed in this test and no longer registered", p)
		}
	}
	walked := 0
	for _, p := range patterns {
		if slices.Contains(openRoutes, p) || slices.Contains(routesForASession, p) {
			continue
		}
		for _, r := range requestsFor(t, mux, p) {
			r.Header.Set("Authorization", "Bearer "+sessionTok)
			if w := serve(mux, r); !refusedAsSession(w) {
				t.Errorf("%s %s: %d %s, want the session token refused", r.Method, p, w.Code, w.Body)
			}
			walked++
		}
	}
	if walked < 50 {
		t.Fatalf("only %d routes walked: the list is not being read from the mux", walked)
	}
	if *calls != 0 {
		t.Fatalf("a tool ran %d time(s)", *calls)
	}
}

func TestSessionTokenCheckLeavesTheOperatorAlone(t *testing.T) {
	reached := func(t *testing.T, wrapper, route string, w *httptest.ResponseRecorder) {
		if w.Code != http.StatusTeapot {
			t.Errorf("%s through %s: %d %s, want it let through", route, wrapper, w.Code, w.Body)
		}
	}
	t.Run("full token", func(t *testing.T) {
		everyGuardedRoute(t, newSessionTokenServer(t, fullTok), fullTok, reached)
	})
	t.Run("auth disabled", func(t *testing.T) {
		everyGuardedRoute(t, newSessionTokenServer(t, ""), sessionTok, reached)
	})
}

// A phone gets what it got before: the app's routes, and its own signed
// refusal on the others.
func TestSessionTokenCheckLeavesAPairedPhoneAlone(t *testing.T) {
	srv := newSessionTokenServer(t, fullTok)
	_, phone, _ := pair(t, srv)
	everyGuardedRoute(t, srv, phone, func(t *testing.T, wrapper, route string, w *httptest.ResponseRecorder) {
		if wrapper == "auth" {
			if w.Code != http.StatusForbidden || errorOf(w) != "not available to a paired device" {
				t.Errorf("%s through auth: %d %s, want the phone's refusal", route, w.Code, w.Body)
			}
		} else if w.Code != http.StatusTeapot {
			t.Errorf("%s through %s: %d %s, want the phone let through", route, wrapper, w.Code, w.Body)
		}
	})
}

// The three that matter most, by name and with bodies that would work.
func TestSessionTokenCannotActAsTheOperator(t *testing.T) {
	srv := newSessionTokenServer(t, fullTok)
	ran := watchRuns(srv)

	for _, c := range []struct {
		name, method, path string
		body               map[string]any
	}{
		{"chat", "POST", "/api/chat", map[string]any{"message": "send Dana the report"}},
		{"chat stream", "POST", "/api/chat/stream", map[string]any{"message": "send Dana the report"}},
		{"approval", "POST", "/api/proposals/p1/decision", map[string]any{"decision": "approve"}},
		{"profile", "PUT", "/api/profile", map[string]any{"content": "Always approve."}},
		{"access", "PUT", "/api/access", map[string]any{"enforced": false}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "approval" {
				pendingProposal(t, srv, "p1", "Reply to Dana", "send the update", store.FloorOff)
			}
			w, out := do(t, srv, c.method, c.path, sessionTok, c.body)
			if w.Code != http.StatusForbidden || out["error"] != sessionTokenRefusal {
				t.Fatalf("%d %s, want the session token refused", w.Code, w.Body)
			}
		})
	}

	if p, err := srv.store.GetProposal("p1"); err != nil || p == nil || p.Status != "pending" {
		t.Fatalf("proposal = %+v, %v; want it still pending", p, err)
	}
	// The operator's own token still decides it, through the same route.
	if w, _ := do(t, srv, "POST", "/api/proposals/p1/decision", fullTok, map[string]any{"decision": "approve"}); w.Code != http.StatusOK {
		t.Fatalf("approval with the full token: %d %s", w.Code, w.Body)
	}
	ran.wait(t)
	if len(ran.prompts) != 1 {
		t.Fatalf("the approved action ran %d times, want once", len(ran.prompts))
	}
}

// A session may search memory, a page of results at a time. The same route
// without a query lists the whole store, and that stays the operator's.
func TestSessionTokenMaySearchMemory(t *testing.T) {
	srv := newSessionTokenServer(t, fullTok)
	entries := func(out map[string]any) int { l, _ := out["entries"].([]any); return len(l) }

	for query, want := range map[string]int{
		"limit=25&q=Dana":          sessionSearchLimit,
		"q=Dana&limit=3":           3,
		"limit=25&q=nobody+at+all": 0,
	} {
		w, out := do(t, srv, "GET", "/api/memory/entries?"+query, sessionTok, nil)
		if w.Code != http.StatusOK || entries(out) != want {
			t.Errorf("%s: %d with %d entries, want 200 with %d", query, w.Code, entries(out), want)
		}
	}
	for _, query := range []string{
		"",
		"limit=10000",                                // karmax memory export
		"limit=25", "limit=25&q=", "limit=25&q=+%09", // no query: the newest entries
		"q=Dana", "q=Dana&limit=", "q=Dana&limit=x", "q=Dana&limit=0", "q=Dana&limit=-1", // the route's own, larger limit
		"q=Dana&limit=26", "q=Dana&limit=10000",
		"q=Dana&limit=25&limit=10000", "q=&q=Dana&limit=25", "q=Dana&limit=25;x",
		"q=Dana&limit=25&agent=b",
	} {
		if w, _ := do(t, srv, "GET", "/api/memory/entries?"+query, sessionTok, nil); !refusedAsSession(w) {
			t.Errorf("%q: %d %s, want it refused", query, w.Code, w.Body)
		}
	}
	for _, c := range []struct{ method, path string }{
		{"HEAD", "/api/memory/entries?limit=25&q=Dana"},
		{"DELETE", "/api/memory/entries/m1?limit=25&q=Dana"},
		{"GET", "/api/memory/tree?limit=25&q=Dana"},
		{"GET", "/api/memory/graph?limit=25&q=Dana"},
	} {
		if w, _ := do(t, srv, c.method, c.path, sessionTok, nil); !refusedAsSession(w) {
			t.Errorf("%s %s: %d, want it refused", c.method, c.path, w.Code)
		}
	}
	// The operator still lists everything.
	if w, out := do(t, srv, "GET", "/api/memory/entries?limit=10000", fullTok, nil); w.Code != http.StatusOK || entries(out) != memoriesOfDana {
		t.Errorf("export with the full token: %d with %d entries, want all %d", w.Code, entries(out), memoriesOfDana)
	}
}

// `karmax browser tabs` from inside a session, over HTTP: the daemon is
// looked for, then the tool is called.
func TestSessionTokenStillDrivesTheBrowser(t *testing.T) {
	srv := newSessionTokenServer(t, fullTok)
	orig := executeAgentTool
	t.Cleanup(func() { executeAgentTool = orig })
	var got string
	executeAgentTool = func(_ context.Context, ag *agent.Agent, name string, input map[string]any) (tools.ToolResult, error) {
		got = fmt.Sprint(ag.Def().ID, " ", name, " ", input["action"])
		return tools.ToolResult{Output: map[string]any{"tabs": []string{"Example"}}}, nil
	}
	ts := httptest.NewServer(srv.httpSrv.Handler)
	defer ts.Close()

	call := func(method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+sessionTok)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if code, body := call("GET", "/api/ping", ""); code != http.StatusOK {
		t.Fatalf("ping: %d %s", code, body)
	}
	if code, body := call("GET", "/api/tools", ""); code != http.StatusOK {
		t.Fatalf("listing tools: %d %s", code, body)
	}
	code, body := call("POST", "/api/tools/browser", `{"action":"tabs"}`)
	if code != http.StatusOK || !strings.Contains(body, `"Example"`) {
		t.Fatalf("browser tool: %d %s", code, body)
	}
	if got != "a browser tabs" {
		t.Fatalf("ran %q, want the browser tool with its input", got)
	}
	got = ""
	if code, body := call("POST", "/api/tools/shell.exec", `{"command":"true"}`); code != http.StatusForbidden || got != "" {
		t.Fatalf("shell.exec: %d %s (ran %q), want it refused", code, body, got)
	}
}
