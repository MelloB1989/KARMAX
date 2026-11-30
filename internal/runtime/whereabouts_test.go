package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// What the operator's own phone reports is what the agent is told: its latest
// point, with its label, and nothing before it has said anything.
func TestThePhonesLocationReachesTheAgent(t *testing.T) {
	if whereabouts(nil) != nil {
		t.Fatal("an instance with no store has a location source")
	}
	s := testStore(t)
	src := whereabouts(s)
	if _, ok, err := src.LatestLocation(context.Background()); ok || err != nil {
		t.Fatalf("a location before any phone reported one: %v %v", ok, err)
	}
	at := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	for i, l := range []store.Location{
		{Lat: 51.5, Lon: -0.12, AccuracyM: 30, Label: "office", At: at.Add(-time.Hour), Device: "operator"},
		{Lat: 51.6, Lon: -0.13, AccuracyM: 12, Label: "home", At: at, Device: "operator"},
		// A later point from a device that is not the operator's own never moves it.
		{Lat: 1, Lon: 1, Label: "elsewhere", At: at.Add(time.Minute), Device: "someone-elses-phone"},
	} {
		if err := s.SaveLocation(context.Background(), l); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
	}
	got, ok, err := src.LatestLocation(context.Background())
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if got.Label != "home" || got.Device != "operator" || got.Lat != 51.6 || got.AccuracyM != 12 || !got.At.Equal(at) {
		t.Fatalf("latest = %+v", got)
	}
}
