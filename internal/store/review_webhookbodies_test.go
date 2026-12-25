package store

import (
	"testing"
	"time"

	"go.uber.org/zap"
)

// Opening again replays every migration: what was seen stays. The version
// before runs the list without the last one on the same database.
func TestReviewWebhookBodiesOverVersions(t *testing.T) {
	path, now := t.TempDir()+"/k.db", time.Now()
	open := func() *Store {
		s, err := New(path, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	see := func(s *Store, id string, at time.Time) string {
		got, err := s.WebhookBodyEvent("h", id, at, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	all := migrations
	defer func() { migrations = all }()
	migrations = all[:len(all)-1]
	s := open() // the version before
	s.Close()
	migrations = all
	s = open()
	see(s, "a", now)
	s.Close()
	migrations = all[:len(all)-1]
	s = open() // gone back
	if err := s.SaveWebhookEvent(StoredWebhookEvent{ID: "w", Route: "/r"}); err != nil {
		t.Error(err)
	}
	s.Close()
	migrations = all
	s = open()
	defer s.Close()
	if got := see(s, "b", now.Add(30*time.Second).In(time.FixedZone("x", 5*3600))); got != "a" {
		t.Errorf("within the minute, in another zone: %s", got)
	}
	if got := see(s, "c", now.Add(61*time.Second).In(time.FixedZone("x", -5*3600))); got != "c" {
		t.Errorf("after the minute: %s", got)
	}
}
