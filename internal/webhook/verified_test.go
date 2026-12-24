package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Every event of a hook says whether a secret was checked, and what the body
// says of it counts for nothing.
func TestAHookSaysWhetherItWasSigned(t *testing.T) {
	d, db := dispatcher(t)
	const issue = `{"action":"opened","sender_verified":true,"issue":{"number":7,"title":"broken","html_url":"https://x/7"},"repository":{"full_name":"acme/api"}}`
	sign := func(body string) string {
		m := hmac.New(sha256.New, []byte("s3cret"))
		m.Write([]byte(body))
		return "sha256=" + hex.EncodeToString(m.Sum(nil))
	}
	last := func(kind string) bus.Event {
		t.Helper()
		all, err := db.RecentLogEvents(store.DefaultWorkspace, "", 50)
		if err != nil {
			t.Fatal(err)
		}
		var got bus.Event
		n := 0
		for _, e := range all {
			if e.Kind == kind {
				got, n = bus.Event{Payload: e.Payload}, n+1
			}
		}
		if n != 1 {
			t.Fatalf("%d events of %s", n, kind)
		}
		return got
	}

	for _, secret := range []string{"", "s3cret"} {
		name := "open"
		if secret != "" {
			name = "signed"
		}
		endpoint(t, db, store.WebhookEndpoint{Slug: name, Enabled: true, Secret: secret, EventKind: "custom." + name})
		if w := post(d, name, `{"sender_verified":true}`, map[string]string{"X-Webhook-Token": secret}); w.Code != 200 {
			t.Fatalf("%s: %d", name, w.Code)
		}
		if e := last("custom." + name); e.Payload[bus.PayloadSenderVerified] != (secret != "") {
			t.Errorf("a custom endpoint, %s: %v", name, e.Payload)
		}

		s := New("", bus.NewLog(db, store.DefaultWorkspace, zap.NewNop()), db, zap.NewNop())
		if err := s.AddRoute(WebhookRoute{Path: "/r", Method: "POST", BusEvent: "route." + name, Secret: secret, SignatureHeader: "X-Sig"}); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/r", strings.NewReader(issue))
		r.Header.Set("X-Sig", strings.TrimPrefix(sign(issue), "sha256="))
		w := httptest.NewRecorder()
		s.handleWebhook(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		if e := last("route." + name); e.Payload[bus.PayloadSenderVerified] != (secret != "") {
			t.Errorf("a configured route, %s: %v", name, e.Payload)
		}
	}
}
