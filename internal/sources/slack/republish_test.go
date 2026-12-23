package slack

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/sources"
)

// A message whose publish fails is not marked seen, so the next tick
// publishes it rather than losing it.
func TestAFailedPublishIsPublishedOnTheNextTick(t *testing.T) {
	f := newFakeSlack(t)
	northwind(f)
	kv := newKV()
	var got []sources.Event
	down := true
	s := New(Config{}, kv, func(e sources.Event) error {
		if down {
			return errors.New("bus down")
		}
		got = append(got, e)
		return nil
	})
	s.API = f.srv.URL
	s.Now = func() time.Time { return clock }
	ws := []Workspace{{Integration: "slack-main", UserToken: "xoxp-northwind", BotToken: "xoxb-northwind"}}
	_, _ = s.Tick(context.Background(), ws)
	down = false
	s.Now = func() time.Time { return clock.Add(time.Hour) }
	if _, err := s.Tick(context.Background(), ws); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("published %d events after the failure, want 3: %+v", len(got), got)
	}
}
