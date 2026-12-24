package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// dialogBox is a box whose pane shows a dialog while up is set.
type dialogBox struct {
	Box
	up    bool
	typed []string
}

func (b *dialogBox) Prompt(_ context.Context, text string) error {
	if b.up {
		return agent.ErrDialog
	}
	b.typed = append(b.typed, text)
	return nil
}

// What a dialog kept out is typed once it is gone, once, and only into the session it was for.
func TestAPromptADialogKeptOutIsTypedLater(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	b := &dialogBox{Box: boxes["agent-03"], up: true}
	st := reconcile.State{SessionID: "s1"}
	acts := []reconcile.Action{{Kind: reconcile.Prompt, Text: "continue"}, {Kind: reconcile.Compact}}
	for range 3 {
		var ok bool
		if ok, st.Untyped = f.execute(context.Background(), "agent-03", b, st, st, acts, t0); !ok || !slices.Equal(st.Untyped, []string{"continue", "/compact"}) {
			t.Fatalf("ok %v, untyped %q", ok, st.Untyped)
		}
		st.UntypedFor = "s1"
		st, acts = retype(st, nil)
	}
	b.up = false
	if _, left := f.execute(context.Background(), "agent-03", b, st, st, acts, t0.Add(time.Minute)); len(left) != 0 || !slices.Equal(b.typed, []string{"continue", "/compact"}) {
		t.Errorf("typed %q, left %q", b.typed, left)
	}
	if st, acts = retype(st, nil); len(acts) != 0 {
		t.Errorf("typed again: %+v", acts)
	}
	st.Untyped, st.UntypedFor, st.SessionID = []string{"continue"}, "s1", "s2"
	if st, acts = retype(st, nil); len(acts) != 0 || st.Untyped != nil {
		t.Errorf("an old session's prompt goes to the new one: %+v", acts)
	}
}

func TestAnOperatorsPromptToADialogIsAConflict(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	box := f.box
	f.box = func(name string) Box {
		if name == "agent-03" {
			return &dialogBox{Box: boxes[name], up: true}
		}
		return box(name)
	}
	if err := f.Prompt(context.Background(), "agent-03", "continue"); !errors.Is(err, ErrConflict) || !errors.Is(err, agent.ErrDialog) {
		t.Errorf("err = %v", err)
	}
}
