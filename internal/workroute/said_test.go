package workroute

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tracker"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// From the webhook to the record: with KARMAX_MEMORY_LIVE the event keeps its
// tracker's word and whether it was proved; without it, nothing is added.
func TestWhatATrackerSaidReachesTheRecordOnlyWhenSwitchedOn(t *testing.T) {
	const body = `{"webhookEvent":"jira:issue_updated","timestamp":1796119200000,"issue":{"key":"OPS-44","fields":{"summary":"Slow login","project":{"key":"OPS"},"status":{"name":"Done"}}}}`
	for name, c := range map[string]struct{ live, secret, want string }{
		"off":           {"", "s", `[{"kind":"task","key":"jira/OPS-44"}]`},
		"on":            {"1", "s", `[{"kind":"task","key":"jira/OPS-44","said":{"at":1796119200,"checked":true}}]`},
		"on, no secret": {"1", "", `[{"kind":"task","key":"jira/OPS-44","said":{"at":1796119200,"checked":false}}]`},
	} {
		t.Setenv("KARMAX_MEMORY_LIVE", c.live)
		db, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		ctx, stop := context.WithCancel(t.Context())
		b := bus.NewLog(db, "", zap.NewNop())
		got := make(chan bus.Event, 1)
		b.Consume(ctx, "said", []bus.EventKind{tracker.EventKind}, func(_ context.Context, e bus.Event) error {
			got <- e
			return nil
		})
		tracker.New(tracker.Config{Source: tracker.Jira, Secret: c.secret, AgentID: "a"}, b, zap.NewNop()).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/hooks/jira?token="+c.secret, strings.NewReader(body)))
		var evt bus.Event
		select {
		case evt = <-got:
		case <-time.After(20 * time.Second):
			t.Fatal("no event")
		}
		stop()
		if raw, _ := json.Marshal(evt.Payload); strings.Contains(string(raw), "tracker_state") != (c.live != "") {
			t.Errorf("%s: the event is %s", name, raw)
		}
		ev, skip := FromBus(evt)
		if skip != "" {
			t.Fatal(skip)
		}
		p, err := work.New(db, work.Options{Mode: work.On}).Create(t.Context(), ev.Event, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.WorkTx(func(tx *store.WorkTx) error {
			rows, err := tx.Events(p.Item.ID, "", 1)
			if err == nil && (len(rows) != 1 || rows[0].Refs != c.want) {
				t.Errorf("%s: %+v", name, rows)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}
