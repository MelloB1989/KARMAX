package slack

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources"
)

// A lost post is found in the channel's history; other words of the
// operator's leave it untold, and never count as proof it did not arrive.
func TestALostPostIsLookedUp(t *testing.T) {
	f := newFakeSlack(t)
	w := northwind(f)
	var got []sources.Event
	s := newTestSource(f, newKV(), &got)
	ws := []Workspace{{Integration: "slack-main", UserToken: "xoxp-northwind"}}
	if _, err := s.Tick(context.Background(), ws); err != nil {
		t.Fatal(err)
	}
	tm, err := s.teamFor(context.Background(), ws, "")
	if err != nil {
		t.Fatal(err)
	}
	w.history["C0ENG"] = []map[string]any{{"type": "message", "user": tm.self, "text": "approved,  go ahead", "ts": ts(1, 1)}}
	if ok, err := s.said(tm, "C0ENG", "approved, go ahead")(context.Background(), clock.Add(-time.Hour)); !ok || err != nil {
		t.Errorf("posted: found %v, %v", ok, err)
	}
	if ok, err := s.said(tm, "C0ENG", "something else")(context.Background(), clock.Add(-time.Hour)); ok || !errors.Is(err, comms.ErrCannotTell) {
		t.Errorf("other words: found %v, %v; want ErrCannotTell", ok, err)
	}
}
