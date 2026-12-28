package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestTheTabsShowASignedOutAccount(t *testing.T) {
	t.Parallel()
	a, f := testApp(t, fleetapi.RoleAdmin, 160, 50, false)
	s, err := f.Watch(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	since := testNow.Add(-time.Hour)
	for i := range s.Workers {
		s.Workers[i].SignedOut, s.Workers[i].FiveHour, s.Workers[i].SevenDay = since, 88, 94
	}
	for i := range s.Quota {
		s.Quota[i].SignedOut, s.Quota[i].FiveHour, s.Quota[i].SevenDay = since, 88, 94
	}
	for i := range s.Quota { // as fleetd sends it
		s.Quota[i].RunOut = time.Time{}
	}
	a.Update(SnapshotMsg{Snap: s})
	for name, want := range map[string]string{"Fleet": "signed out " + since.Local().Format("2 Jan 15:04"), "Quota": "needs a login"} {
		for i, tab := range a.tabs {
			if tab.Title() == name {
				a.active = i
			}
		}
		v := ansi.Strip(view(a))
		if !strings.Contains(v, "signed out") || !strings.Contains(v, want) || strings.Contains(v, "88%") || strings.Contains(v, "94%") {
			t.Errorf("%s:\n%s", name, v)
		}
	}
}
