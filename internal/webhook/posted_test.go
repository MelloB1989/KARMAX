package webhook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// With people told apart a body's fields are under one name of their own; off,
// they are at the top as before.
func TestABodysFieldsAreKeptApart(t *testing.T) {
	for _, on := range []bool{true, false} {
		circle.SetGate(on, nil)
		t.Cleanup(func() { circle.SetGate(false, nil) })
		db, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		ep, err := db.SaveWebhookEndpoint(store.WebhookEndpoint{Name: "Form", Slug: "form", EventKind: "form.sent", AgentID: "nexus", Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		b := bus.NewLog(db, "", zap.NewNop())
		seen := make(chan bus.Event, 1)
		ctx, stop := context.WithCancel(t.Context())
		b.Consume(ctx, "t", []bus.EventKind{"form.sent"}, func(_ context.Context, e bus.Event) error { seen <- e; return nil })
		mux := http.NewServeMux()
		NewCustomDispatcher(db, b, zap.NewNop()).Mount(func(p string, h http.HandlerFunc) { mux.HandleFunc(p, h) })
		r := httptest.NewRequest(http.MethodPost, CustomPrefix+ep.Slug, strings.NewReader(`{"memory_source":"x","source":"gmail"}`))
		mux.ServeHTTP(httptest.NewRecorder(), r)
		select {
		case e := <-seen:
			_, top := e.Payload["memory_source"]
			_, src := e.Payload["source"]
			posted, _ := e.Payload[bus.PayloadPosted].(map[string]any)
			if top == on || src == on || (posted["source"] == "gmail") != on {
				t.Errorf("on %v: %v", on, e.Payload)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no event")
		}
		stop()
	}
}
