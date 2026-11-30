//go:build live

package karmahelper

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/tools"
)

// Run against the real API:
//
//	KARMAX_VOICE_ANTHROPIC_API_KEY=… KARMAX_VOICE_ANTHROPIC_WORKSPACE=… \
//	  go test -tags live ./pkg/karmahelper/ -run Live -v
//
// It measures what a caller waits for: the time to the first words of a
// reply, plain and after a tool call.
func TestLiveDirectVoiceTurn(t *testing.T) {
	key := os.Getenv("KARMAX_VOICE_ANTHROPIC_API_KEY")
	if key == "" {
		t.Skip("KARMAX_VOICE_ANTHROPIC_API_KEY is not set")
	}
	model := os.Getenv("KARMAX_VOICE_MODEL")
	if model == "" {
		model = "claude-haiku-5-5"
	}
	ft := &fakeTool{name: "memory.lookup", res: tools.SuccessResult(map[string]any{"fact": "The dentist appointment is on Thursday at 4 PM."})}
	s := NewSession(SessionConfig{
		Provider: "anthropic", Model: model, Kind: "voice", MaxTokens: 300, MaxToolPasses: 3, MaxRetries: 1,
		SystemPrompt: "You are a phone assistant. Reply in one or two short spoken sentences. " +
			"Use memory_lookup for anything about the caller's own life or plans.",
		AnthropicAPIKey: key, AnthropicWorkspace: os.Getenv("KARMAX_VOICE_ANTHROPIC_WORKSPACE"), Thinking: ThinkingOff,
	}, []tools.Tool{ft})
	if prime := s.PrimeTurn(""); prime != nil {
		start := time.Now()
		if err := prime(context.Background()); err != nil {
			t.Fatalf("warm: %v", err)
		}
		t.Logf("warm: %v", time.Since(start).Round(time.Millisecond))
	}
	for _, q := range []string{"Hey, what's two plus two?", "When is my dentist appointment?", "Thanks, and what day is that again?"} {
		start := time.Now()
		var first time.Duration
		s.SetTurnStream(func(string) {
			if first == 0 {
				first = time.Since(start)
			}
		})
		out, recs, tok, err := s.Chat(context.Background(), q)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		if strings.TrimSpace(out) == "" {
			t.Fatalf("%q: empty reply", q)
		}
		t.Logf("%q -> %q\n    first words %v, whole reply %v, tools %d, tokens in %d (cached %d) out %d",
			q, out, first.Round(time.Millisecond), time.Since(start).Round(time.Millisecond), len(recs), tok.InputTokens, tok.CacheReadTokens, tok.OutputTokens)
	}
	if ft.ran == 0 {
		t.Error("the model never looked the appointment up")
	}
}
