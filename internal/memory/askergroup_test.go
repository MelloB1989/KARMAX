package memory

import (
	"testing"
	"time"
)

// A chat not known to be one person's has its related lines cut like a group,
// and yet nothing it says passes for a known group's.
func TestAnAskerNotKnownToBeSeveralIsNoKnownGroup(t *testing.T) {
	s := ChatSource("slack", "work", "C1", "U1", "m", time.Now())
	if !s.Asker().at.several() {
		t.Error("its related lines stay")
	}
	if back := s.Asker().Source(); back.several() || back.own(s).origin() == originKnown {
		t.Errorf("it became a known group: %+v", back)
	}
	s.Group = true
	if !s.Asker().Source().Group {
		t.Error("a group is no longer known as one")
	}
	s.Group, s.Direct = false, true
	if s.Asker().at.several() {
		t.Error("a direct chat is taken for several")
	}
}
