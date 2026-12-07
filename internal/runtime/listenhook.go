package runtime

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// A listen-only account's daemon tells KARMAX when a message arrives on it.
//
// Being told does one thing: the account's memory loop reads sooner than its
// next tick. The request is checked for the daemon's signature and then
// dropped unread, so nothing said on the account starts a turn, reaches an
// agent or is answered, and the loop reads the account as it always does,
// through the daemon's API. A conversation is read once it has gone quiet,
// not once per message.

const (
	// listenQuiet is how long an account must be silent before it is read,
	// and listenLatest the longest a message waits while the talk goes on.
	listenQuiet  = 2 * time.Minute
	listenLatest = 10 * time.Minute
	// listenHookGroup keeps each account's signing secret across restarts.
	listenHookGroup = "wa-listen-hook"
)

// listenHookEvents are what the daemon is asked to tell of: a message that
// arrived, and one the operator wrote on their own phone.
var listenHookEvents = []string{"incoming_message", "outgoing_message"}

// listenHook is one listen-only account's webhook: where its daemon posts,
// and what a post sets off.
type listenHook struct {
	account listenAccount
	// url is where the daemon posts; path is that address's route here.
	url, path string
	secret    string
	run       func()
	log       *zap.Logger

	quiet, latest time.Duration
	now           func() time.Time
	after         func(time.Duration, func()) func() bool

	mu    sync.Mutex
	first time.Time   // the first message not yet read for
	stop  func() bool // cancels the pending read
	stale bool        // the daemon's subscription signs with another secret
}

// newListenHook is the hook of one account. base is KARMAX's own webhook
// address as the daemon reaches it; run reads the account.
func newListenHook(a listenAccount, base, secret string, run func(), log *zap.Logger) *listenHook {
	path := "/listen/" + a.Name
	return &listenHook{account: a, url: strings.TrimRight(base, "/") + path, path: path, secret: secret, run: run, log: log,
		quiet: listenQuiet, latest: listenLatest, now: time.Now,
		after: func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }}
}

// ServeHTTP takes the daemon's word that something arrived. The body is read
// only to check who signed it.
func (h *listenHook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	if !signedBy(h.secret, body, r.Header.Get("X-WACLI-Signature")) {
		h.log.Warn("a listen-only account's webhook was not signed by its daemon", zap.String("account", h.account.Name))
		h.mu.Lock()
		h.stale = true
		h.mu.Unlock()
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	h.told()
	w.WriteHeader(http.StatusNoContent)
}

// told notes that a message arrived, and reads the account once it has been
// quiet for a while, or has kept talking for long enough.
func (h *listenHook) told() {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	if h.first.IsZero() {
		h.first = now
	}
	wait := h.quiet
	if left := h.latest - now.Sub(h.first); left < wait {
		wait = max(left, 0)
	}
	if h.stop != nil {
		h.stop()
	}
	h.stop = h.after(wait, func() {
		h.mu.Lock()
		h.first, h.stop = time.Time{}, nil
		h.mu.Unlock()
		h.run()
	})
}

// signedBy reports a body signed with the secret, as wacli signs: "sha256="
// and the hex HMAC of the body.
func signedBy(secret string, body []byte, signature string) bool {
	if secret == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal([]byte("sha256="+hex.EncodeToString(mac.Sum(nil))), []byte(strings.TrimSpace(signature)))
}

// ensure has the daemon hold the subscription: one webhook at this hook's
// address. One that is there is taken to be this hook's own, unless what it
// last posted was not signed with this hook's secret: then it is replaced.
func (h *listenHook) ensure(ctx context.Context) error {
	api := h.account.API
	var held struct {
		Webhooks []struct {
			ID  int64  `json:"id"`
			URL string `json:"url"`
		} `json:"webhooks"`
	}
	if err := listenCall(ctx, http.MethodGet, api+"/webhooks", nil, &held); err != nil {
		return err
	}
	var mine []int64
	for _, w := range held.Webhooks {
		if w.URL == h.url {
			mine = append(mine, w.ID)
		}
	}
	h.mu.Lock()
	stale := h.stale
	h.mu.Unlock()
	if len(mine) == 1 && !stale {
		return nil
	}
	body := map[string]any{"url": h.url, "secret": h.secret, "events": listenHookEvents, "scope": "all", "context_limit": 1}
	if err := listenCall(ctx, http.MethodPost, api+"/webhooks", body, nil); err != nil {
		return err
	}
	for _, id := range mine {
		if err := listenCall(ctx, http.MethodDelete, fmt.Sprintf("%s/webhooks/%d", api, id), nil, nil); err != nil {
			h.log.Warn("an earlier webhook of a listen-only account could not be removed", zap.String("account", h.account.Name), zap.Error(err))
		}
	}
	h.mu.Lock()
	h.stale = false
	h.mu.Unlock()
	h.log.Info("a listen-only account's daemon tells KARMAX when a message arrives", zap.String("account", h.account.Name), zap.String("route", h.path))
	return nil
}

// listenCall is one request to a daemon's API.
func listenCall(ctx context.Context, method, url string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("bridge %s %s: %s", method, req.URL.Path, resp.Status)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// listenSecret is an account's signing secret: made once and kept, so a
// restart of KARMAX does not leave the daemon signing with one it has
// forgotten.
func listenSecret(get func(group, key string) (string, bool, error), set func(group, key, value string, ttl time.Duration) error, name string) (string, error) {
	if v, ok, err := get(listenHookGroup, name); err != nil {
		return "", err
	} else if ok && v != "" {
		return v, nil
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	secret := hex.EncodeToString(raw)
	return secret, set(listenHookGroup, name, secret, 0)
}

// localWebhookBase is KARMAX's webhook server as a daemon on this machine
// reaches it.
func localWebhookBase(host string, port int) string {
	switch strings.TrimSpace(host) {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return fmt.Sprintf("http://%s:%d", host, port)
}
