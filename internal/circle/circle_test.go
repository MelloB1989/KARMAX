package circle

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

func TestEachTurnHasOneCircle(t *testing.T) {
	dm := memory.ChatSource("whatsapp", "acct", "colleague@example.com", "colleague@example.com", "m1", testTime)
	group := memory.ChatSource("whatsapp", "acct", "team-group", "colleague@example.com", "m2", testTime)
	direct := dm
	direct.Direct = true
	own := dm
	own.Operator = true
	for name, c := range map[string]struct {
		src      memory.Source
		audience string
		byOp     bool
		want     Kind
	}{
		"the operator's own chat":        {own, "dm", true, Operator},
		"a loop or a sweep":              {memory.Source{}, "", false, Operator},
		"KARMAX's own upkeep":            {memory.Internal("loop"), "", false, Operator},
		"the operator's own mail":        {memory.ChatSource("gmail", "acct", "thread-1", "someone", "x", testTime), "", false, Operator},
		"a colleague, directly":          {dm, "dm", false, Person},
		"a chat nobody described":        {dm, "", false, Group},
		"a chat known to be direct":      {direct, "", false, Person},
		"a group":                        {group, "group", false, Group},
		"a public channel":               {group, "public", false, Group},
		"the operator speaking in group": {group, "group", true, Group},
	} {
		got := Of(c.src, c.audience, c.byOp)
		if got.Kind != c.want {
			t.Errorf("%s: %s, want %s", name, got.Kind, c.want)
		}
		if got.Own() != (c.want == Operator) || (got.Key() == "") != got.Own() {
			t.Errorf("%s: own %v, key %q", name, got.Own(), got.Key())
		}
		if !got.Own() && (got.Source.Operator || got.Source.Conversation != c.src.Conversation) {
			t.Errorf("%s: the circle's source is %+v", name, got.Source)
		}
		if got.ByOperator != (c.byOp && !got.Own()) {
			t.Errorf("%s: by operator %v", name, got.ByOperator)
		}
	}
	a, b := Of(dm, "dm", false), Of(group, "group", false)
	if a.Same(b) || a.Same(TheOperator) || !a.Same(Of(dm, "dm", true)) {
		t.Error("two chats share a circle, or one chat has two")
	}
}

func TestATurnWithoutACircleIsRoutedByItsSource(t *testing.T) {
	if c := FromSource(context.Background()); c.Kind != Unknown {
		t.Errorf("a turn that says nothing is %s", c.Kind)
	}
	src := memory.ChatSource("whatsapp", "acct", "colleague@example.com", "colleague@example.com", "m1", testTime)
	if c := FromSource(memory.WithSource(context.Background(), src)); c.Kind != Group {
		t.Errorf("a loop answering a chat: %s", c.Kind)
	}
	g := Of(src, "group", false)
	if c := FromSource(With(memory.WithSource(context.Background(), src), g)); c.Kind != Group {
		t.Error("the circle set on the turn is not the one used")
	}
}

var testTime = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
