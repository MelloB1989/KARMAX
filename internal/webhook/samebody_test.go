package webhook

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

type sameBodyRig struct {
	t   *testing.T
	db  *store.Store
	s   *WebhookServer
	now time.Time
}

// newSameBodyRig serves /once, which opted in, and /each and /other-once.
func newSameBodyRig(t *testing.T) *sameBodyRig {
	db, err := store.New(t.TempDir()+"/k.db", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := &sameBodyRig{t: t, db: db, now: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)}
	r.restart()
	return r
}

// restart is a new server over the same database.
func (r *sameBodyRig) restart() {
	r.s = New("", bus.NewLog(r.db, store.DefaultWorkspace, zap.NewNop()), r.db, zap.NewNop())
	r.s.now = func() time.Time { return r.now }
	r.s.SameBodyOnce([]string{"/once", "/other-once"})
	for _, p := range []string{"/once", "/other-once", "/each"} {
		if err := r.s.AddRoute(WebhookRoute{Path: p, Method: "*"}); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *sameBodyRig) send(method, path, body string, header ...string) int {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	r.s.handleWebhook(w, req)
	return w.Code
}

func (r *sameBodyRig) want(n int) {
	r.t.Helper()
	got, err := r.db.LogEventsAfter(store.DefaultWorkspace, 0, []string{string(bus.EventWebhookFired)}, 100)
	if err != nil || len(got) != n {
		r.t.Errorf("%d events, %v, want %d", len(got), err, n)
	}
}

// On a route that did not opt in, two events with the same body are two.
func TestTheSameBodyTwiceIsTwoEventsByDefault(t *testing.T) {
	r := newSameBodyRig(t)
	r.send("POST", "/each", "{}")
	r.send("POST", "/each", "{}")
	r.want(2)
}

// On one that did, the same body within a minute is one event, counted from
// the first, and after a restart too.
func TestTheSameBodyWithinAMinuteIsOneEventWhereOptedIn(t *testing.T) {
	r := newSameBodyRig(t)
	r.send("POST", "/once", "{}")
	r.now = r.now.Add(40 * time.Second)
	if code := r.send("POST", "/once", "{}"); code != 200 {
		t.Errorf("the resend was answered %d", code)
	}
	r.restart()
	r.now = r.now.Add(19 * time.Second)
	r.send("POST", "/once", "{}")
	r.want(1)
	r.now = r.now.Add(time.Second)
	r.send("POST", "/once", "{}")
	r.want(2)
	r.now = r.now.Add(time.Second)
	r.send("POST", "/once", "{}")
	r.want(2)
}

// Another body, route, query, method or delivery id is another event.
func TestOnlyTheSameRequestIsTheSameEvent(t *testing.T) {
	r := newSameBodyRig(t)
	r.send("POST", "/once", `{"a":"x"}`)
	r.send("POST", "/once", `{"a":"X"}`)
	r.send("PUT", "/once", `{"a":"x"}`)
	r.send("POST", "/once?n=2", `{"a":"x"}`)
	r.send("POST", "/other-once", `{"a":"x"}`)
	r.send("POST", "/once", `{"a":"x"}`, "Webhook-Id", "d1")
	r.send("POST", "/once", `{"a":"x"}`, "Webhook-Id", "d2")
	r.want(7)
}

// Copies that arrive together are one event as well.
func TestTheSameBodyAtOnceIsOneEvent(t *testing.T) {
	r := newSameBodyRig(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { r.send("POST", "/once", "{}") })
	}
	wg.Wait()
	r.want(1)
}

// A first delivery that was named but never recorded does not swallow its
// resend.
func TestAResendOfAnUnrecordedWebhookIsRecorded(t *testing.T) {
	r := newSameBodyRig(t)
	if _, err := r.db.DB().Exec(`ALTER TABLE event_log RENAME TO event_log_away`); err != nil {
		t.Fatal(err)
	}
	if code := r.send("POST", "/once", "{}"); code != 500 {
		t.Fatalf("answered %d for an event it could not record", code)
	}
	if _, err := r.db.DB().Exec(`ALTER TABLE event_log_away RENAME TO event_log`); err != nil {
		t.Fatal(err)
	}
	r.send("POST", "/once", "{}")
	r.send("POST", "/once", "{}")
	r.want(1)
}

// What only a redelivery changes does not make another event.
func TestAResendThatChangesOnlyTheConnectionIsOneEvent(t *testing.T) {
	r := newSameBodyRig(t)
	r.send("POST", "/once", "{}", "X-Event-Key", "push")
	for name := range redeliveryHeaders {
		if http.CanonicalHeaderKey(name) != name {
			t.Errorf("%s is not how a request names it", name)
		}
		for _, v := range []string{"1", "2"} {
			r.send("POST", "/once", "{}", "X-Event-Key", "push", name, v)
		}
	}
	r.want(1)
}

// Any other difference is another event: a header nobody listed, one that is
// there or not, a second value, another host, or the same bytes split
// elsewhere.
func TestAnyOtherDifferenceIsAnotherEvent(t *testing.T) {
	r := newSameBodyRig(t)
	n := 0
	other := func(host string, h http.Header) {
		t.Helper()
		req := httptest.NewRequest("POST", "/once", strings.NewReader("{}"))
		req.Host, req.Header = host, h
		for range 2 {
			req.Body = io.NopCloser(strings.NewReader("{}"))
			r.s.handleWebhook(httptest.NewRecorder(), req)
		}
		n++
		r.want(n)
	}
	other("a.example.com", http.Header{})
	other("b.example.com", http.Header{})
	other("a.example.com", http.Header{"X-Unheard-Of": {""}})
	other("a.example.com", http.Header{"X-Unheard-Of": {"1"}})
	other("a.example.com", http.Header{"X-Unheard-Of": {"1", "2"}})
	other("a.example.com", http.Header{"X-Unheard-Of": {"2", "1"}})
	other("a.example.com", http.Header{"X-Unheard-Of": {"12"}})
	other("a.example.com", http.Header{"X-Unheard-Of": {"1", "3"}})
	other("a.example.com", http.Header{"X-Unheard-Of": {"12", ""}})
	other("a.example.com", http.Header{"X-Never-Seen": {"1"}})
	other("a.example.com", http.Header{"X-Unheard-Of": {"1"}, "X-Request-Id": {"r1"}})
	other("a.example.com", http.Header{"X-Unheard-Of": {"1"}, "X-Request-Id": {"r2"}})
	other("a.example.com", http.Header{"X-A": {"X-B"}, "X-C": {}})
	other("a.example.com", http.Header{"X-A": {}, "X-B": {"X-C"}})
}
