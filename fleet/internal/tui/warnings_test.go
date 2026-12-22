package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestFleetdsWarningShowsAsABanner(t *testing.T) {
	t.Parallel()
	a, f := testApp(t, fleetapi.RoleAdmin, 120, 40, false)
	s, err := f.Watch(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	s.Fleetd.Warnings = []string{"leads run as fleetd's user and can act as the operator; set leads.user"}
	a.Update(SnapshotMsg{Snap: s})
	v := ansi.Strip(view(a))
	if !strings.Contains(v, "can act as the operator") || !strings.Contains(v, "agent-01") {
		t.Errorf("want the warning over the fleet:\n%s", v)
	}
	if n := strings.Count(v, "\n") + 1; n != 40 {
		t.Errorf("the view is %d lines, want 40", n)
	}
}
