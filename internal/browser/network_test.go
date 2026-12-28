package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/coder/websocket"
)

// browserTestDir is a folder for a real browser's profile, removed when the
// test ends. Stop the browser in a Cleanup registered after this call, so that
// it runs before the removal.
func browserTestDir(t *testing.T) string {
	t.Helper()
	// Not t.TempDir: Chrome's helpers can still be writing the profile after Stop, which fails its strict cleanup.
	dir, err := os.MkdirTemp("", "karmax-browser-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 50 && os.RemoveAll(dir) != nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir
}

// stopAndWait stops the browser s launched and waits for its process to end:
// Stop returns before that, and Chrome writes its profile again on the way out.
func stopAndWait(s *Session) {
	s.mu.Lock()
	exited := s.exited
	s.mu.Unlock()
	_ = s.Stop(context.Background())
	if exited == nil {
		return
	}
	select {
	case <-exited:
	case <-time.After(30 * time.Second):
	}
}

// firstTab waits for the one about:blank tab a fresh launch starts with.
func firstTab(t *testing.T, s *Session) Tab {
	t.Helper()
	var tabs []Tab
	waitFor(t, 30*time.Second, func() bool {
		tabs, _ = s.Tabs(context.Background())
		return len(tabs) == 1
	})
	return tabs[0]
}

// testBrowser launches a headless Chromium for a network-capture test, or
// skips when none is on the machine — hermetic and offline either way, but
// this needs a real browser process, not the fake DevTools HTTP servers the
// rest of the package tests against.
func testBrowser(t *testing.T) *Session {
	t.Helper()
	if hostpaths.Browser() == "" {
		t.Skip("no Chrome, Chromium or Edge on this machine")
	}
	s := NewHeadless(browserTestDir(t))
	t.Cleanup(func() { stopAndWait(s) })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return s
}

// newCaptureTestServer serves a page that sets a cookie, then — after a
// delay long enough for capture to have attached to the tab — fires a fetch
// to a small JSON endpoint and an XHR to one whose body is over the 1MB cap.
func newCaptureTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "test123", Path: "/"})
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><script>
setTimeout(function(){
  fetch('/api/data');
  var x = new XMLHttpRequest();
  x.open('GET', '/api/big');
  x.send();
}, 1500);
</script>`)
	})
	mux.HandleFunc("/api/data", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"ok":true,"cookie":%q}`, r.Header.Get("Cookie"))
	})
	mux.HandleFunc("/api/big", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(bytes.Repeat([]byte("x"), 2<<20)) // 2MB, over the 1MB cap
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// waitFor polls cond until it is true or timeout elapses, failing the test
// otherwise. Capture is asynchronous (a poll loop attaches, a goroutine
// fetches each body), so assertions poll rather than sleep a fixed amount.
func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("condition never became true")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestNetworkCaptureAndReplay(t *testing.T) {
	s := testBrowser(t)
	srv := newCaptureTestServer(t)
	ctx := context.Background()

	tabID := firstTab(t, s).ID

	// Wait for capture to actually attach before navigating: this test's
	// whole point is that requests fired after attach are captured, so
	// navigating before Network.enable has landed would test nothing.
	var conn *cdpConn
	waitFor(t, 5*time.Second, func() bool {
		s.netMu.Lock()
		tc, ok := s.attached[tabID]
		s.netMu.Unlock()
		if ok {
			conn = tc.conn
		}
		return ok
	})

	if err := conn.call(ctx, "Page.navigate", map[string]any{"url": srv.URL}, nil); err != nil {
		t.Fatalf("Page.navigate: %v", err)
	}

	var dataReq CapturedRequest
	waitFor(t, 6*time.Second, func() bool {
		for _, r := range s.Requests(RequestFilter{URLContains: "/api/data"}) {
			// Status lands at responseReceived; the body arrives later, off
			// its own goroutine (see fetchResponseBody) — wait for both.
			if r.Status == 200 && (r.ResponseBody != "" || r.BodyOmitted) {
				dataReq = r
				return true
			}
		}
		return false
	})

	t.Run("captures method, type, status and body", func(t *testing.T) {
		if dataReq.Method != "GET" {
			t.Errorf("method = %q, want GET", dataReq.Method)
		}
		if dataReq.ResourceType != "fetch" {
			t.Errorf("resource type = %q, want fetch", dataReq.ResourceType)
		}
		if dataReq.Status != 200 {
			t.Errorf("status = %d, want 200", dataReq.Status)
		}
		if !strings.Contains(dataReq.ResponseBody, `"ok":true`) {
			t.Errorf("response body = %q, want it to contain the JSON payload", dataReq.ResponseBody)
		}
		if dataReq.RequestHeaders["Cookie"] == "" {
			t.Errorf("request headers = %v, want a Cookie header (set by the page's own response)", dataReq.RequestHeaders)
		}
	})

	t.Run("RequestByID returns headers and the JSON body", func(t *testing.T) {
		got, ok := s.RequestByID(dataReq.ID)
		if !ok {
			t.Fatal("RequestByID: not found")
		}
		if got.ResponseBody != dataReq.ResponseBody {
			t.Errorf("body = %q, want %q", got.ResponseBody, dataReq.ResponseBody)
		}
		if got.MimeType != "application/json" {
			t.Errorf("mime type = %q, want application/json", got.MimeType)
		}
		if len(got.ResponseHeaders) == 0 {
			t.Error("expected response headers to be captured")
		}
	})

	t.Run("a body over the 1MB cap is flagged not buffered", func(t *testing.T) {
		var bigReq CapturedRequest
		waitFor(t, 6*time.Second, func() bool {
			for _, r := range s.Requests(RequestFilter{URLContains: "/api/big"}) {
				if r.Status == 200 && r.CompletedAt.Unix() > 0 {
					bigReq = r
					return true
				}
			}
			return false
		})
		if !bigReq.BodyOmitted || bigReq.BodyOmittedReason != "too large" {
			t.Errorf("omitted=%v reason=%q, want omitted with reason \"too large\"", bigReq.BodyOmitted, bigReq.BodyOmittedReason)
		}
		if bigReq.ResponseBody != "" {
			t.Error("a body over the cap must not be buffered")
		}
		if bigReq.BodyBytes <= maxCapturedBodyBytes {
			t.Errorf("body_bytes = %d, want it to reflect the real (over-cap) size", bigReq.BodyBytes)
		}
	})

	t.Run("FetchInTab replay reaches the endpoint with the cookie present", func(t *testing.T) {
		res, err := s.FetchInTab(ctx, tabID, FetchSpec{URL: srv.URL + "/api/data", Method: "GET"})
		if err != nil {
			t.Fatalf("FetchInTab: %v", err)
		}
		if res.Status != 200 {
			t.Fatalf("status = %d, want 200", res.Status)
		}
		var body struct {
			OK     bool   `json:"ok"`
			Cookie string `json:"cookie"`
		}
		if err := json.Unmarshal([]byte(res.Body), &body); err != nil {
			t.Fatalf("decoding replayed body %q: %v", res.Body, err)
		}
		if !strings.Contains(body.Cookie, "test123") {
			t.Errorf("server saw cookie %q, want it to contain the sid the page was given — this process never sent it itself", body.Cookie)
		}
	})
}

// TestNetworkCaptureAttachesToAlreadyRunningBrowser reproduces the live
// topology this package actually ships into: the browser is already running
// before whatever asks for network capture even exists — a daemon restart
// finding the operator's Chrome still up, not a process that just launched
// it. sessionA stands in for the run that launched the browser (a previous
// karmax process, or the daemon before its last restart) and is never asked
// to Start() or Open() again. sessionB is a brand-new Session value — same
// profile dir, same port — that calls exactly what the runtime calls at
// boot (browser.Shared) and nothing else: no Start(), no Open(). A second,
// throwaway CDP client is attached to the same tab first, to mimic a
// DevTools window already being open on it — capture must not assume it is
// the only debugger attached to the target.
func TestNetworkCaptureAttachesToAlreadyRunningBrowser(t *testing.T) {
	if hostpaths.Browser() == "" {
		t.Skip("no Chrome, Chromium or Edge on this machine")
	}
	dir := browserTestDir(t)
	ctx := context.Background()

	sessionA := NewHeadless(dir)
	startCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := sessionA.Start(startCtx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { stopAndWait(sessionA) })

	tab := firstTab(t, sessionA)
	tabID, wsURL := tab.ID, tab.WebSocketDebuggerURL

	devtools, err := dialCDP(ctx, wsURL)
	if err != nil {
		t.Fatalf("dial pretend-devtools client: %v", err)
	}
	defer devtools.Close()

	// The daemon-restart reconnect: a fresh Session value, pointed at the
	// same profile dir, obtained the exact way internal/runtime obtains
	// the one it hands to the "browser" tool.
	sessionB := Shared(dir)
	t.Cleanup(sessionB.stopNetworkCapture)

	srv := newCaptureTestServer(t)

	var conn *cdpConn
	waitFor(t, 5*time.Second, func() bool {
		sessionB.netMu.Lock()
		tc, ok := sessionB.attached[tabID]
		sessionB.netMu.Unlock()
		if ok {
			conn = tc.conn
		}
		return ok
	})

	if err := conn.call(ctx, "Page.navigate", map[string]any{"url": srv.URL}, nil); err != nil {
		t.Fatalf("Page.navigate: %v", err)
	}

	var dataReq CapturedRequest
	waitFor(t, 6*time.Second, func() bool {
		for _, r := range sessionB.Requests(RequestFilter{URLContains: "/api/data"}) {
			if r.Status == 200 && (r.ResponseBody != "" || r.BodyOmitted) {
				dataReq = r
				return true
			}
		}
		return false
	})

	if dataReq.Method != "GET" {
		t.Errorf("method = %q, want GET", dataReq.Method)
	}
	if dataReq.ResourceType != "fetch" {
		t.Errorf("resource type = %q, want fetch", dataReq.ResourceType)
	}
	if dataReq.Status != 200 {
		t.Errorf("status = %d, want 200", dataReq.Status)
	}
	if !strings.Contains(dataReq.ResponseBody, `"ok":true`) {
		t.Errorf("response body = %q, want it to contain the JSON payload", dataReq.ResponseBody)
	}

	got, ok := sessionB.RequestByID(dataReq.ID)
	if !ok {
		t.Fatal("RequestByID: not found")
	}
	if got.ResponseBody != dataReq.ResponseBody {
		t.Errorf("RequestByID body = %q, want %q", got.ResponseBody, dataReq.ResponseBody)
	}
}

// newLoadTimeFetchServer serves a page whose own inline script fires
// fetch('/api/data') unconditionally at parse time — no setTimeout, no
// user action, nothing waiting for capture to be ready. That immediacy is
// the point: this is the traffic a poll-then-attach discovery loop (up to
// networkDiscoveryInterval behind) has no chance of ever attaching in time
// for, and it is exactly the "discover the site's own API" traffic the
// whole feature exists to catch.
func newLoadTimeFetchServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><script>fetch('/api/data');</script>`)
	})
	mux.HandleFunc("/api/data", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestNetworkCaptureOnFirstOpen reproduces, against a real headless Chrome,
// the failure live capture actually had: a page's own load-time requests —
// fired during its very first navigation, before network capture ever had
// a chance to attach — were silently dropped.
//
// Unlike every test above, this drives the engine's own entry point —
// Session.Open, called exactly once — with no manual Page.navigate after
// waiting out an attach, and no injected Eval/FetchInTab to stand in for
// what the page does on its own. That distinction is the whole bug:
// TestNetworkCaptureAndReplay passes because it deliberately waits for
// capture to attach before navigating, which live traffic never does for
// a tab Open just created.
func TestNetworkCaptureOnFirstOpen(t *testing.T) {
	s := testBrowser(t)
	srv := newLoadTimeFetchServer(t)
	ctx := context.Background()

	tab, err := s.Open(ctx, srv.URL)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	var docReq, dataReq CapturedRequest
	waitFor(t, 6*time.Second, func() bool {
		for _, r := range s.Requests(RequestFilter{TabID: tab.ID}) {
			switch {
			case r.ResourceType == "document" && strings.Contains(r.URL, srv.URL):
				docReq = r
			case strings.Contains(r.URL, "/api/data"):
				dataReq = r
			}
		}
		return docReq.URL != "" && dataReq.Status == 200
	})

	if docReq.URL == "" {
		t.Errorf("no document request captured for Open's own first navigation to %s — requests: %+v",
			srv.URL, s.Requests(RequestFilter{TabID: tab.ID}))
	}
	if dataReq.Status != 200 {
		t.Errorf("no load-time fetch('/api/data') captured (status=%d) — the page's own on-load request was missed",
			dataReq.Status)
	}
}

// newStaleListingDevTools fakes a DevTools endpoint whose /json/list answer
// predates a tab: the listing is taken when the request arrives (no tabs
// yet), listed is closed, and the answer is held back until release is
// closed. The tab's own socket acknowledges every command, so an attach to it
// succeeds in the meantime.
func newStaleListingDevTools(t *testing.T, listed, release chan struct{}) (port int, tabWS string) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"Browser": "fake/1.0"})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		close(listed)
		<-release
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("/devtools/page/new", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var req cdpEnvelope
			if json.Unmarshal(data, &req) != nil {
				continue
			}
			b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{}})
			if conn.Write(r.Context(), websocket.MessageText, b) != nil {
				return
			}
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().(*net.TCPAddr).Port,
		"ws" + strings.TrimPrefix(srv.URL, "http") + "/devtools/page/new"
}

// TestSyncKeepsATabAttachedAfterItsListing pins the order that lost a first
// open's requests on a busy machine: the discovery loop asks for the tab
// list, Open creates a tab and attaches to it, and only then does the loop
// act on its now outdated list. The new tab is missing from that list because
// it is newer, not because it closed, so its capture must stay up.
func TestSyncKeepsATabAttachedAfterItsListing(t *testing.T) {
	listed, release := make(chan struct{}), make(chan struct{})
	port, tabWS := newStaleListingDevTools(t, listed, release)

	s := New(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.port = port
	s.mu.Unlock()
	s.netMu.Lock()
	s.netCtx = ctx
	s.attached = map[string]*tabCapture{}
	s.netMu.Unlock()
	t.Cleanup(func() {
		s.detachAllTabs()
		cancel()
		s.netWG.Wait()
	})

	synced := make(chan struct{})
	go func() {
		defer close(synced)
		s.syncNetworkTargets(ctx)
	}()
	<-listed
	tc, err := s.attachTabIfNeeded(ctx, "new", tabWS)
	close(release)
	<-synced
	if err != nil {
		t.Fatalf("attach: %v", err)
	}

	s.netMu.Lock()
	kept := s.attached["new"] == tc
	s.netMu.Unlock()
	if !kept {
		t.Fatal("the sync detached a tab that was attached after its listing was taken")
	}
	if err := tc.conn.call(ctx, "Page.navigate", map[string]any{"url": "about:blank"}, nil); err != nil {
		t.Fatalf("the tab's capture connection no longer works: %v", err)
	}
}
