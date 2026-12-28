package circle

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// A session's token says the source of its circle, and the reads made with it
// ask as that source. A group's must still say that it is a group.
func TestReview19AGroupsCircleSaysItIsAGroup(t *testing.T) {
	src := memory.ChatSource("slack", "work", "C1", "U1", "m", time.Now())
	src.Group = true
	c := ofChat(src, "group", false)
	if c.Kind != Group {
		t.Fatalf("circle = %+v", c)
	}
	if !c.Source.Group {
		t.Errorf("the circle of a group has the source of no group: %+v", c.Source)
	}
}
