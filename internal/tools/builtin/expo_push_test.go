package builtin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func TestExpoPushMarksUnregisteredTokensDead(t *testing.T) {
	db, err := store.New(filepath.Join(t.TempDir(), "push.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_ = db.RegisterPushToken("live", "ios")
	_ = db.RegisterPushToken("gone", "ios")

	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msgs []map[string]any
		_ = json.NewDecoder(r.Body).Decode(&msgs)
		var tickets []map[string]any
		for _, m := range msgs {
			if m["to"] == "gone" {
				tickets = append(tickets, map[string]any{"status": "error", "details": map[string]any{"error": "DeviceNotRegistered"}})
			} else {
				tickets = append(tickets, map[string]any{"status": "ok", "id": "x"})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": tickets})
	}))
	defer fake.Close()
	orig := expoPushURL
	expoPushURL = fake.URL
	t.Cleanup(func() { expoPushURL = orig })

	if n, _, err := SendExpoPush(db, "t", "b", "default", nil); err != nil || n != 2 {
		t.Fatalf("sent %d, %v", n, err)
	}
	live, _ := db.ListPushTokens()
	if len(live) != 1 || live[0].Token != "live" {
		t.Fatalf("live tokens after send = %+v, want only 'live'", live)
	}
}
