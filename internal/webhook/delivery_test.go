package webhook

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// A webhook sent again under its delivery id is one event. Two under two ids,
// two bodies under one id, and two that carry no id are two.
func TestAResentWebhookIsOneEvent(t *testing.T) {
	for name, tc := range map[string]struct {
		header     string
		ids, bodys [2]string
		want       int
	}{
		"resent":          {"X-GitHub-Delivery", [2]string{"d1", "d1"}, [2]string{"{}", "{}"}, 1},
		"another":         {"X-GitHub-Delivery", [2]string{"d1", "d2"}, [2]string{"{}", "{}"}, 2},
		"one id, two say": {"Webhook-Id", [2]string{"d1", "d1"}, [2]string{`{"n":1}`, `{"n":2}`}, 2},
		"no id":           {"X-Other", [2]string{"d1", "d1"}, [2]string{"{}", "{}"}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			db, err := store.New(t.TempDir()+"/k.db", zap.NewNop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			s := New("", bus.NewLog(db, store.DefaultWorkspace, zap.NewNop()), db, zap.NewNop())
			if err := s.AddRoute(WebhookRoute{Path: "/r", Method: "POST"}); err != nil {
				t.Fatal(err)
			}
			for i := range 2 {
				r := httptest.NewRequest("POST", "/r", strings.NewReader(tc.bodys[i]))
				r.Header.Set(tc.header, tc.ids[i])
				w := httptest.NewRecorder()
				s.handleWebhook(w, r)
				if w.Code != 200 {
					t.Fatalf("answered %d", w.Code)
				}
				time.Sleep(time.Millisecond)
			}
			got, err := db.LogEventsAfter(store.DefaultWorkspace, 0, []string{string(bus.EventWebhookFired)}, 10)
			if err != nil || len(got) != tc.want {
				t.Errorf("%d events, %v, want %d", len(got), err, tc.want)
			}
		})
	}
}
