package karmahelper

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

func installExclusive(t *testing.T, p *ExclusivePolicy) {
	t.Helper()
	prev := exclusivePolicy()
	SetExclusive(p)
	t.Cleanup(func() { SetExclusive(prev) })
}

// A session configured for an API, in exclusive mode, runs on Claude Code
// with its kind intact, and the API is never asked.
func TestExclusiveMovesSessionsToClaudeCode(t *testing.T) {
	f := newClaudeFake(t)
	f.replies = append(f.replies, says("the API answered"))
	installExclusive(t, &ExclusivePolicy{APIKinds: map[string]bool{"voice": true}})
	var kinds []string
	installRunner(t, func(_ context.Context, turn ClaudeCodeTurn) (string, error) {
		kinds = append(kinds, turn.Kind)
		return "claude code answered", nil
	})

	cfg := f.cfg()
	cfg.Kind = "summary"
	cfg.FallbackModels = []FallbackModel{{Provider: "anthropic", Model: "x"}, {Provider: "bedrock", Model: "y"}}
	s := NewSession(cfg, nil)
	if !IsClaudeCode(s.cfg.Provider) || len(s.cfg.FallbackModels) != 0 || s.cfg.AnthropicAPIKey != "" {
		t.Fatalf("session not rerouted: %+v", s.cfg)
	}
	out, _, _, err := s.Chat(context.Background(), "summarise this")
	if err != nil || out != "claude code answered" {
		t.Fatalf("got %q, %v", out, err)
	}
	if len(kinds) != 1 || kinds[0] != "summary" {
		t.Fatalf("the kind picks the harness kind: %v", kinds)
	}
	if f.requests() != 0 {
		t.Fatalf("the API was called %d time(s)", f.requests())
	}
}

// The call path keeps its API; a kind allowed only sometimes is refused
// whenever Permit says no, before any request is sent.
func TestExclusivePermitGatesAPIKinds(t *testing.T) {
	f := newClaudeFake(t)
	f.replies = append(f.replies, says("Hello."), says("Fallback answered."))
	var open atomic.Bool
	installExclusive(t, &ExclusivePolicy{
		APIKinds: map[string]bool{"voice": true, "api-fallback": true, "extract": true},
		Permit: func(kind string) error {
			if kind == "voice" || open.Load() {
				return nil
			}
			return errors.New("the harness is not in a fallback period")
		},
	})

	voice := NewSession(f.cfg(), nil)
	if out, _, _, err := voice.Chat(context.Background(), "hi"); err != nil || out != "Hello." {
		t.Fatalf("voice: %q %v", out, err)
	}

	fcfg := f.cfg()
	fcfg.Kind = "api-fallback"
	fb := NewSession(fcfg, nil)
	if IsClaudeCode(fb.cfg.Provider) {
		t.Fatal("an API kind keeps its provider")
	}
	if _, _, _, err := fb.Chat(context.Background(), "hi"); !errors.Is(err, ErrAPIRefused) {
		t.Fatalf("refused outside a fallback period, got %v", err)
	}
	ecfg := f.cfg()
	ecfg.Kind = "extract"
	if _, err := AskDirect(context.Background(), ecfg, "read these chats"); !errors.Is(err, ErrAPIRefused) {
		t.Fatalf("AskDirect refused outside a fallback period, got %v", err)
	}
	if f.requests() != 1 {
		t.Fatalf("only the call reached the API, got %d requests", f.requests())
	}

	open.Store(true)
	if out, _, _, err := fb.Chat(context.Background(), "hi"); err != nil || out != "Fallback answered." {
		t.Fatalf("permitted fallback: %q %v", out, err)
	}
}

// A direct call by a kind that is not an API kind is refused outright.
func TestExclusiveAskDirectUnlistedKind(t *testing.T) {
	f := newClaudeFake(t)
	installExclusive(t, &ExclusivePolicy{APIKinds: map[string]bool{"voice": true}})
	cfg := f.cfg()
	cfg.Kind = "extract"
	if _, err := AskDirect(context.Background(), cfg, "x"); !errors.Is(err, ErrAPIRefused) {
		t.Fatalf("got %v", err)
	}
	if f.requests() != 0 {
		t.Fatal("the API was called")
	}
}
