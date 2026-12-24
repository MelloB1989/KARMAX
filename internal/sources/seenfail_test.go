package sources_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Published, then the seen mark fails: the next polls publish nothing new.
func TestAFailedSeenMarkDoesNotRepublish(t *testing.T) {
	for _, flag := range []string{"", "1"} {
		t.Setenv("KARMAX_COMMS_DURABLE_ACK", flag)
		s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		b := bus.NewLog(s, store.DefaultWorkspace, zap.NewNop())
		seen := sources.Seen{Group: "g", Get: func(string, string) (string, bool, error) { return "", false, nil },
			Set: func(string, string, string, time.Duration) error { return errors.New("locked") }}
		e := sources.Event{Source: "gchat", Account: "a", Key: "m1", Type: "dm", Title: "hi"}
		for i := 0; i < 3; i++ {
			_, _ = seen.Offer(e.Key, func() error { return b.Publish(e.BusEvent("agent")) })
		}
		evs, _ := s.RecentLogEvents(store.DefaultWorkspace, string(bus.EventWebhookFired), 10)
		if len(evs) != 1 {
			t.Errorf("flag=%q: %d events for one message, want 1", flag, len(evs))
		}
	}
}
