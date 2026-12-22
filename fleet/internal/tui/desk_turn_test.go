package tui

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// A session whose turn ended while work it started runs on reads idle · background: not working, not asking, one "finished".
func TestABackgroundSessionIsIdleNotWorking(t *testing.T) {
	// Not parallel: runCmd gives a command 300ms: under parallel load it misses it.
	r := newRig(t, 160, 40)
	r.f.SetDeskStatus("notes", fleetapi.StatusWorking)
	r.send(FrameMsg{})
	r.f.SetDeskStatus("notes", "background")
	r.send(FrameMsg{})
	if r.d.unread["notes"] != fleetapi.NoteDone || len(r.d.notices) != 1 || r.d.notices[0].text != "finished its turn" {
		t.Fatalf("unread %v, notices %+v", r.d.unread, r.d.notices)
	}
	s, _ := r.d.session("notes")
	if g := statusGlyph(s, 3); g != "◌" {
		t.Fatalf("glyph %q", g)
	}
	if needs(s) != "" || glyphColor(r.c.Theme, paletteOf(r.c.Theme), s, false) == r.c.Theme.Amber {
		t.Fatalf("background reads as asking or busy: needs %q", needs(s))
	}
	r.press("alt+2")
	v := r.view()
	if !strings.Contains(v, "◌ idle · background") || strings.Contains(v, "2 working") {
		t.Fatalf("the desk does not say it:\n%s", v)
	}
	r.f.SetDeskStatus("notes", fleetapi.StatusIdle)
	r.send(FrameMsg{})
	if len(r.d.notices) != 1 {
		t.Fatalf("its work ending made news again: %+v", r.d.notices)
	}
	if v := r.view(); strings.Contains(v, "background") {
		t.Fatalf("idle still reads background:\n%s", v)
	}
}
