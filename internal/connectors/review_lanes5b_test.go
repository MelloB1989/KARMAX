package connectors

import (
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/connectors/google"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// A turn cut by a restart after a tool that acts is never run again. A tool
// that only looks must say so, or "what is on today", cut by a restart, is
// closed without an answer.
func TestConnectorToolsThatOnlyLookSaySo(t *testing.T) {
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := NewHost(db, nil, nil, zap.NewNop())
	h.registry["google"] = &google.Connector{}
	h.unconditional = map[string]bool{"google": true}
	look := map[string]bool{"google.mail.search": true, "google.mail.read": true, "google.calendar.list": true}
	seen := 0
	for _, tl := range h.Tools() {
		m := tl.Manifest()
		if !look[m.Name] {
			continue
		}
		seen++
		if !m.ReadOnly {
			t.Errorf("%s only looks, and counts as acting", m.Name)
		}
	}
	if seen != len(look) {
		t.Fatalf("the rig: %d of %d tools seen", seen, len(look))
	}
}
