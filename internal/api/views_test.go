package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/views"
	"github.com/MelloB1989/karmax/internal/work"
)

func viewTools(s *views.Store) []tools.Tool {
	return []tools.Tool{&builtin.ViewsListTool{Store: s}, &builtin.ViewsGetTool{Store: s}, &builtin.ViewsSaveTool{Store: s}, &builtin.ViewsRemoveTool{Store: s}}
}

// newViewServer is a server with every token, views, and the real view tools
// behind POST /api/tools.
func newViewServer(t *testing.T) (*Server, *views.Store) {
	t.Helper()
	srv := newSessionTokenServer(t, fullTok)
	srv.SetWorkerToken(workerTok)
	store, err := views.Open(filepath.Join(t.TempDir(), "views"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	srv.SetViews(store)
	was := executeAgentTool
	t.Cleanup(func() { executeAgentTool = was })
	executeAgentTool = func(ctx context.Context, _ *agent.Agent, name string, input map[string]any) (tools.ToolResult, error) {
		for _, tool := range viewTools(store) {
			if tools.CanonicalName(tool.Manifest().Name) == tools.CanonicalName(name) {
				return tool.Execute(ctx, input)
			}
		}
		t.Errorf("the tool %s ran", name)
		return tools.ToolResult{}, nil
	}
	return srv, store
}

func aView(id string) map[string]any {
	return map[string]any{"id": id, "title": "The day", "icon": "sun", "html": "<p>Good morning</p>"}
}

func TestAPhoneReadsViews(t *testing.T) {
	srv, store := newViewServer(t)
	_, cred, _ := pair(t, srv)
	if _, err := store.Save(views.Draft{ID: "day", Title: "The day", Icon: "sun", HTML: "<p>Hi</p>", CSS: "p{order:1}"}, "ada"); err != nil {
		t.Fatal(err)
	}
	w, out := do(t, srv, "GET", "/api/views", cred, nil)
	rev, _ := store.List()
	list, _ := out["views"].([]any)
	if w.Code != http.StatusOK || out["rev"] != rev || out["design"] != views.DesignHash || len(list) != 1 {
		t.Fatalf("the list: %d %v", w.Code, out)
	}
	about, _ := list[0].(map[string]any)
	for _, field := range []string{"id", "title", "icon", "version", "updated_at", "updated_by", "note", "bytes"} {
		if _, ok := about[field]; !ok {
			t.Errorf("the list does not say %s", field)
		}
	}
	if _, ok := about["html"]; ok {
		t.Error("the list carries the page")
	}
	if w, out := do(t, srv, "GET", "/api/views/day", cred, nil); w.Code != http.StatusOK || out["html"] != "<p>Hi</p>" || out["css"] != "p{order:1}" || out["updated_by"] != "ada" {
		t.Errorf("the view: %d %v", w.Code, out)
	}
	if w, _ := do(t, srv, "GET", "/api/views/night", cred, nil); w.Code != http.StatusNotFound {
		t.Errorf("a view that is not there: %d", w.Code)
	}
	if w, _ := do(t, srv, "GET", "/api/views/design.css", cred, nil); w.Code != http.StatusOK || w.Body.String() != views.Design || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/css") {
		t.Errorf("the stylesheet: %d %s", w.Code, w.Header())
	}
	for _, wait := range []string{"26", "-1", "x", "1s"} {
		if w, _ := do(t, srv, "GET", "/api/views?since=x&wait="+wait, cred, nil); w.Code != http.StatusBadRequest {
			t.Errorf("wait=%s: %d", wait, w.Code)
		}
	}
}

// A paired phone shows views and makes none, by any way there is.
func TestAPhoneCannotWriteViews(t *testing.T) {
	srv, store := newViewServer(t)
	_, cred, _ := pair(t, srv)
	if _, err := store.Save(views.Draft{ID: "day", Title: "The day", Icon: "sun", HTML: "<p>Hi</p>"}, "ada"); err != nil {
		t.Fatal(err)
	}
	was, _ := store.List()
	for _, name := range []string{"views.save", "views_save", "views.remove", "views.list", "views.get"} {
		if w, _ := do(t, srv, "POST", "/api/tools/"+name, cred, aView("day")); w.Code != http.StatusForbidden {
			t.Errorf("%s by a phone: %d", name, w.Code)
		}
	}
	var routes []string
	for _, p := range registeredPatterns(t, srv.httpSrv.Handler) {
		if strings.Contains(p, "/api/views") {
			routes = append(routes, p)
		}
	}
	if want := []string{"GET /api/views", "GET /api/views/design.css", "GET /api/views/{id}"}; !slices.Equal(routes, want) {
		t.Errorf("the routes of views are %v, want %v", routes, want)
	}
	if now, _ := store.List(); now != was {
		t.Error("a phone changed the views")
	}
}

func TestNobodyReadsViewsWithoutARight(t *testing.T) {
	srv, _ := newViewServer(t)
	for _, path := range []string{"/api/views", "/api/views/day", "/api/views/design.css"} {
		for cred, want := range map[string]int{"": http.StatusUnauthorized, "wrong": http.StatusUnauthorized, sessionTok: http.StatusForbidden, workerTok: http.StatusForbidden} {
			if w, _ := do(t, srv, "GET", path, cred, nil); w.Code != want {
				t.Errorf("GET %s with %q: %d, want %d", path, cred, w.Code, want)
			}
		}
	}
}

// Any session may show a page. One that KARMAX started has the narrow token: it
// lists and saves, and neither reads a view back nor removes one.
func TestWhichSessionMayCallWhichViewTool(t *testing.T) {
	for cred, may := range map[string]map[string]bool{
		sessionTok: {"views.save": true, "views.list": true, "views.get": false, "views.remove": false},
		workerTok:  {"views.save": true, "views.list": true, "views.get": true, "views.remove": true},
		fullTok:    {"views.save": true, "views.list": true, "views.get": true, "views.remove": true},
	} {
		srv, _ := newViewServer(t)
		for _, name := range []string{"views.save", "views.list", "views.get", "views.remove"} {
			for _, written := range []string{name, tools.CanonicalName(name)} {
				if written != name && name == "views.remove" {
					continue // it is gone by now
				}
				w, out := do(t, srv, "POST", "/api/tools/"+written, cred, aView("day"))
				if ok := w.Code == http.StatusOK && out["ok"] == true; ok != may[name] || !ok && w.Code != http.StatusForbidden {
					t.Errorf("%s with %s: %d %v, want it allowed: %v", written, cred, w.Code, out, may[name])
				}
			}
		}
	}
	// And the narrow token has gained these two alone.
	want := []string{"browser", tools.CanonicalName("views.list"), tools.CanonicalName("views.save")}
	var got []string
	for name := range browserScopedTools {
		got = append(got, name)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("a session KARMAX started may run %v, want %v", got, want)
	}
}

// Who changed a view is what the server knows, whatever the caller says.
func TestWhoSavedAViewIsNotClaimed(t *testing.T) {
	srv, store := newViewServer(t)
	claims := aView("day")
	for _, field := range []string{"updated_by", "by", "caller", "session", "who"} {
		claims[field] = "Ada"
	}
	i := 0
	for cred, want := range map[string]string{
		sessionTok: "a session KARMAX started", workerTok: "a working session", fullTok: "with the operator's key",
	} {
		i++ // a view of its own for each
		claims["id"] = fmt.Sprint("day", i)
		if w, out := do(t, srv, "POST", "/api/tools/views.save", cred, claims); w.Code != http.StatusOK || out["ok"] != true {
			t.Fatalf("saving: %d %v", w.Code, out)
		}
		if p, err := store.Get(fmt.Sprint("day", i)); err != nil || p.UpdatedBy != want {
			t.Errorf("saved by %q, %v; want %q", p.UpdatedBy, err, want)
		}
	}
	claims["id"] = "day"
	if w, _ := do(t, srv, "POST", "/api/tools/views.save?as=Ada", fullTok, claims); w.Code != http.StatusOK {
		t.Fatalf("saving with ?as=: %d", w.Code)
	}
	if p, _ := store.Get("day"); p.UpdatedBy != "with the operator's key" {
		t.Errorf("?as= made it %q", p.UpdatedBy)
	}
	ctx := context.WithValue(context.WithValue(t.Context(), scopeCtxKey{}, scopeWorker), sessionCtxKey{}, apiSession{by: work.Actor{Session: "box-a-7"}})
	if got := callerName(ctx); got != "session box-a-7" {
		t.Errorf("a session its token proves is called %q", got)
	}
}

// The narrow token makes a few views and changes only what was saved with it;
// the others change every view.
func TestTheNarrowTokenChangesOnlyItsOwnViews(t *testing.T) {
	srv, store := newViewServer(t)
	saves := func(cred string, in map[string]any) bool {
		_, out := do(t, srv, "POST", "/api/tools/views.save", cred, in)
		return out["ok"] == true
	}
	for id, cred := range map[string]string{"plan": fullTok, "table": workerTok} {
		if !saves(cred, aView(id)) {
			t.Fatalf("%s was not saved", id)
		}
		was, _ := store.Get(id)
		if saves(sessionTok, aView(id)) || saves(sessionTok, map[string]any{"id": id, "restore": 1}) {
			t.Errorf("the narrow token changed %s", id)
		}
		if now, _ := store.Get(id); now != was {
			t.Errorf("%s is now %+v", id, now)
		}
	}
	for i := range views.MaxNarrow {
		if id := fmt.Sprint("mine", i); !saves(sessionTok, aView(id)) || !saves(sessionTok, aView(id)) {
			t.Errorf("the narrow token could not save and change %s", id)
		}
	}
	if saves(sessionTok, aView("more")) {
		t.Error("the narrow token has more than its share")
	}
	if !saves(workerTok, aView("more")) || !saves(fullTok, aView("mine0")) || !saves(workerTok, aView("plan")) {
		t.Error("the other tokens are held to the narrow one's limits")
	}
}

// waiting starts a request that waits, and returns once the server holds it.
func waiting(t *testing.T, srv *Server, url string, held int) chan map[string]any {
	t.Helper()
	answer := make(chan map[string]any, 1)
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+fullTok)
	go func() {
		defer close(answer)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		answer <- out
	}()
	for deadline := time.Now().Add(10 * time.Second); len(srv.viewWaits) < held; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the server does not hold the request")
		}
	}
	return answer
}

func TestWaitingForAViewToChange(t *testing.T) {
	srv, store := newViewServer(t)
	ts := httptest.NewUnstartedServer(srv.httpSrv.Handler)
	ts.Start()
	defer ts.Close()
	rev, _ := store.List()
	url := ts.URL + "/api/views?wait=25&since="
	answer := waiting(t, srv, url+rev, 1)
	select {
	case out := <-answer:
		t.Fatalf("it did not wait: %v", out)
	default:
	}
	if _, err := store.Save(views.Draft{ID: "day", Title: "The day", Icon: "sun", HTML: "<p>Hi</p>"}, "ada"); err != nil {
		t.Fatal(err)
	}
	out := <-answer
	now, _ := store.List()
	if list, _ := out["views"].([]any); out["rev"] != now || len(list) != 1 {
		t.Errorf("after a change it said %v", out)
	}
	// Another revision than the caller's is answered at once.
	if w, out := do(t, srv, "GET", "/api/views?wait=25&since="+rev, fullTok, nil); w.Code != http.StatusOK || out["rev"] != now {
		t.Errorf("an old revision: %d %v", w.Code, out)
	}

	// No more than so many wait, and a server that stops holds nobody.
	var held []chan map[string]any
	for i := range maxViewWaits {
		held = append(held, waiting(t, srv, url+now, i+1))
	}
	if w, _ := do(t, srv, "GET", "/api/views?wait=25&since="+now, fullTok, nil); w.Code != http.StatusTooManyRequests {
		t.Errorf("one more: %d", w.Code)
	}
	start := time.Now()
	srv.Stop()
	for _, h := range held {
		if out := <-h; out["rev"] != now {
			t.Errorf("when the server stopped it said %v", out)
		}
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("stopping took %s", took)
	}
}
