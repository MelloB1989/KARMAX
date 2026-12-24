package karmahelper

import (
	"context"
	"errors"
	"testing"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/tools"
)

// Every way into a model here asks the gate before it does anything else: the
// provider below does not exist, so a call let through fails in another way.
func TestAModelCallWithoutACircleIsRefused(t *testing.T) {
	circle.SetGate(true, nil)
	t.Cleanup(func() { circle.SetGate(false, nil) })
	person := circle.With(context.Background(), circle.Circle{Kind: circle.Person, Conversation: "c"})
	whole := NewSession(SessionConfig{Kind: "t", Provider: "none", Model: "none"}, nil)
	if _, _, _, err := whole.Chat(context.Background(), "x"); !errors.Is(err, circle.ErrNoCircle) {
		t.Errorf("a session's call: %v", err)
	}
	if _, _, _, err := whole.Chat(person, "x"); !errors.Is(err, circle.ErrNotTheirs) {
		t.Errorf("a person in a session of the operator's: %v", err)
	}
	if _, err := AskDirect(context.Background(), SessionConfig{Kind: "t", Provider: "none"}, "x"); !errors.Is(err, circle.ErrNoCircle) {
		t.Errorf("a direct call: %v", err)
	}
	for name, c := range map[string]struct {
		cfg  SessionConfig
		tool tools.Tool
		want circle.Reach
	}{
		"cut, no tool":            {SessionConfig{Cut: true}, nil, circle.Cut},
		"cut, on Claude Code":     {SessionConfig{Cut: true, Provider: ProviderClaudeCode}, nil, circle.Whole},
		"cut, a tool that is not": {SessionConfig{Cut: true}, &fakeTool{name: "do.it"}, circle.Whole},
		"not cut":                 {SessionConfig{}, nil, circle.Whole},
	} {
		var extra []tools.Tool
		if c.tool != nil {
			extra = append(extra, c.tool)
		}
		if got := (&Session{cfg: c.cfg}).reach(extra); got != c.want {
			t.Errorf("%s: reach %v, want %v", name, got, c.want)
		}
	}
}
