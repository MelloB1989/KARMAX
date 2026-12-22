package server

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
)

// The real daemon wrapped as fleetd's main wraps it: the warning that leads
// can act as the operator reaches the status and the TUI's snapshot.
func TestTheLeadUserWarningShowsThroughFleetdsWrappers(t *testing.T) {
	for _, user := range []string{"", "fleet-lead"} {
		cfg, err := config.Parse([]byte(gatewayYAML))
		if err != nil {
			t.Fatal(err)
		}
		cfg.StateDir = t.TempDir()
		cfg.Leads.User = user
		db, err := ledger.Open(filepath.Join(cfg.StateDir, "fleet.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		f, err := daemon.New(cfg, db, func(string) daemon.Box { return &homeBox{home: t.TempDir()} }, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		var ops Ops = WithDesk(f, &fakeDesk{})
		ops = WithSkills(ops, &skills.Registry{Dirs: []string{t.TempDir()}})
		ops = WithKarmaxNotes(ops, filepath.Join(cfg.StateDir, "notes.md"))
		ops = WithFiles(ops, nil, nil)
		h := Handler(ops, Tokens{Full: "full", Relay: "relay"}, nil)
		want := user == ""

		rec := do(t, h, "GET", "/v1/status", "full", "")
		var st struct{ Warnings []string }
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &st) != nil {
			t.Fatalf("status: %d %s", rec.Code, rec.Body)
		}
		if got := slices.Contains(st.Warnings, daemon.LeadUserWarning); got != want {
			t.Errorf("leads.user %q: status warnings %v", user, st.Warnings)
		}
		if s := f.Snapshot(time.Now(), true, nil, fleetapi.Me{}); slices.Contains(s.Fleetd.Warnings, daemon.LeadUserWarning) != want {
			t.Errorf("leads.user %q: snapshot warnings %v", user, s.Fleetd.Warnings)
		}
	}
}
