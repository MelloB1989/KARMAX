package sources_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// A spike of an issue already spiked once, after its seen mark lapsed, is its own event.
func TestASecondSpikeOfOneIssueIsAnEventOfItsOwn(t *testing.T) {
	for _, flag := range []string{"", "1"} {
		t.Setenv("KARMAX_COMMS_DURABLE_ACK", flag)
		s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		b := bus.NewLog(s, store.DefaultWorkspace, zap.NewNop())
		for i := 0; i < 2; i++ { // two spikes, the seen mark expired between them
			if err := b.Publish(sources.Event{Source: "posthog", Account: "p", Key: "spike:1:42", Type: "error.spike", Title: "spike", Recurs: true, At: time.Unix(int64(1000+i*7200), 0)}.BusEvent("agent")); err != nil {
				t.Fatal(err)
			}
		}
		evs, _ := s.RecentLogEvents(store.DefaultWorkspace, string(bus.EventWebhookFired), 10)
		if len(evs) != 2 {
			t.Errorf("flag=%q: %d events for two spikes, want 2", flag, len(evs))
		}
	}
}
