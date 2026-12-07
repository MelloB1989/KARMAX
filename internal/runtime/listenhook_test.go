package runtime

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
)

// fakeTimer stands in for time.AfterFunc: it records what was asked for and
// fires when the test says.
type fakeTimer struct {
	waits   []time.Duration
	pending func()
}

func (f *fakeTimer) after(d time.Duration, fn func()) func() bool {
	f.waits = append(f.waits, d)
	f.pending = fn
	return func() bool { f.pending = nil; return true }
}

func (f *fakeTimer) fire() {
	if fn := f.pending; fn != nil {
		f.pending = nil
		fn()
	}
}

func hookFor(api string, run func()) (*listenHook, *fakeTimer, *time.Time) {
	h := newListenHook(listenAccount{Name: "personal", API: api}, "http://127.0.0.1:9090/", "s3cret-for-tests", run, zap.NewNop())
	timer := &fakeTimer{}
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	h.after, h.now = timer.after, func() time.Time { return now }
	return h, timer, &now
}

func signFor(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// A burst of messages is read once, when the talk has gone quiet; one that
// never goes quiet is still read before long.
func TestAListenHookReadsTheAccountOnceItHasGoneQuiet(t *testing.T) {
	runs := 0
	h, timer, now := hookFor("", func() { runs++ })

	h.told()
	*now = now.Add(30 * time.Second)
	h.told()
	*now = now.Add(30 * time.Second)
	h.told()
	if runs != 0 {
		t.Fatalf("read %d times while the talk went on", runs)
	}
	if got := timer.waits[len(timer.waits)-1]; got != listenQuiet {
		t.Fatalf("waits %v after a message; want the quiet time %v", got, listenQuiet)
	}
	timer.fire()
	if runs != 1 {
		t.Fatalf("read %d times once it went quiet; want once", runs)
	}

	// Talk that does not stop: the wait shrinks to what is left of the longest.
	h.told()
	*now = now.Add(listenLatest - time.Minute)
	h.told()
	if got := timer.waits[len(timer.waits)-1]; got != time.Minute {
		t.Fatalf("waits %v when the first message is %v old; want the minute that is left", got, listenLatest-time.Minute)
	}
	*now = now.Add(2 * time.Minute)
	h.told()
	if got := timer.waits[len(timer.waits)-1]; got != 0 {
		t.Fatalf("waits %v past the longest wait; want none", got)
	}
	timer.fire()
	if runs != 2 {
		t.Fatalf("read %d times; want a second read", runs)
	}
}

// Only the account's own daemon sets a read off, and what it posts is not
// passed on: the hook has nowhere to pass it.
func TestAListenHookTakesOnlyWhatItsDaemonSigned(t *testing.T) {
	runs := 0
	h, timer, _ := hookFor("", func() { runs++ })
	body := []byte(`{"event":"incoming_message","payload":{"chat_jid":"15550100001@s.whatsapp.net","message_id":"M1"}}`)

	post := func(method, signature string) int {
		req := httptest.NewRequest(method, h.path, strings.NewReader(string(body)))
		if signature != "" {
			req.Header.Set("X-WACLI-Signature", signature)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for name, code := range map[string]int{
		"unsigned":            post(http.MethodPost, ""),
		"signed by another":   post(http.MethodPost, signFor("someone-else", body)),
		"signed, but a query": post(http.MethodGet, signFor(h.secret, body)),
	} {
		if code < 400 {
			t.Errorf("%s: answered %d; want a refusal", name, code)
		}
	}
	if timer.pending != nil || runs != 0 {
		t.Fatal("a request the daemon did not sign set a read off")
	}
	if code := post(http.MethodPost, signFor(h.secret, body)); code != http.StatusNoContent {
		t.Fatalf("the daemon's own post answered %d; want 204", code)
	}
	timer.fire()
	if runs != 1 {
		t.Fatalf("the daemon's own post read the account %d times; want once", runs)
	}
	if signedBy("", body, signFor("", body)) {
		t.Fatal("a hook with no secret took a signature")
	}
}

// The daemon is asked once to post here; a subscription that signs with a
// secret this hook does not hold is replaced; another consumer's is left alone.
func TestAListenHookIsRegisteredOnItsDaemonOnce(t *testing.T) {
	var mu sync.Mutex
	hooks := map[int]string{4: "http://127.0.0.1:7000/other"}
	next, posts, down := 5, 0, false
	var lastPost map[string]any
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case down:
			http.Error(w, "starting", http.StatusServiceUnavailable)
		case r.Method == http.MethodGet && r.URL.Path == "/webhooks":
			var list []map[string]any
			for id, url := range hooks {
				list = append(list, map[string]any{"id": id, "url": url})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"webhooks": list})
		case r.Method == http.MethodPost && r.URL.Path == "/webhooks":
			lastPost = map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&lastPost)
			hooks[next] = fmt.Sprint(lastPost["url"])
			next++
			posts++
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodDelete:
			var id int
			_, _ = fmt.Sscanf(r.URL.Path, "/webhooks/%d", &id)
			delete(hooks, id)
		default:
			http.NotFound(w, r)
		}
	}))
	defer daemon.Close()

	h, _, _ := hookFor(daemon.URL, func() {})
	down = true
	if err := h.ensure(context.Background()); err == nil {
		t.Fatal("a daemon that refused was taken as asked")
	}
	down = false
	for i := 0; i < 3; i++ {
		if err := h.ensure(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if posts != 1 {
		t.Fatalf("asked the daemon %d times; want once", posts)
	}
	if lastPost["url"] != "http://127.0.0.1:9090/listen/personal" || lastPost["secret"] != h.secret {
		t.Fatalf("asked for %v; want this hook's address and secret", lastPost)
	}
	if fmt.Sprint(lastPost["events"]) != "[incoming_message outgoing_message]" {
		t.Fatalf("asked to be told of %v; want messages in and out only", lastPost["events"])
	}

	// A post signed with another secret: the subscription is replaced.
	req := httptest.NewRequest(http.MethodPost, h.path, strings.NewReader("{}"))
	req.Header.Set("X-WACLI-Signature", signFor("an-older-secret", []byte("{}")))
	h.ServeHTTP(httptest.NewRecorder(), req)
	if err := h.ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if posts != 2 || len(hooks) != 2 || hooks[4] == "" || hooks[5] != "" || hooks[6] != h.url {
		t.Fatalf("after a wrongly signed post: asked %d times, daemon holds %v; want the old subscription replaced and the other consumer's kept", posts, hooks)
	}
}

func TestAListenSecretIsMadeOnceAndKept(t *testing.T) {
	kept := map[string]string{}
	get := func(g, k string) (string, bool, error) { v, ok := kept[g+"/"+k]; return v, ok, nil }
	set := func(g, k, v string, _ time.Duration) error { kept[g+"/"+k] = v; return nil }
	first, err := listenSecret(get, set, "personal")
	if err != nil || len(first) < 32 {
		t.Fatalf("secret %q, err %v", first, err)
	}
	again, _ := listenSecret(get, set, "personal")
	other, _ := listenSecret(get, set, "family")
	if again != first || other == first {
		t.Fatal("a secret must be kept per account and differ between accounts")
	}
	if got := localWebhookBase("0.0.0.0", 9090); got != "http://127.0.0.1:9090" {
		t.Fatalf("local base = %q", got)
	}
}
