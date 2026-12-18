package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/harnessgate"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

func TestApplyExclusiveRouting(t *testing.T) {
	cfg := &config.KarmaxConfig{Agents: []config.AgentDefConfig{{
		ID: "a", Provider: "anthropic", Model: "claude-sonnet",
		MemoryModel:    config.AgentModelConfig{Provider: "anthropic", Model: "claude-haiku"},
		SummaryModel:   config.AgentModelConfig{Provider: "bedrock", Model: "claude-haiku"},
		FallbackModels: []config.FallbackModelConfig{{Provider: "anthropic", Model: "x"}, {Provider: "claude-code", Model: "sonnet"}},
	}}}
	applyExclusiveRouting(cfg)
	a := cfg.Agents[0]
	if !karmahelper.IsClaudeCode(a.Provider) || !karmahelper.IsClaudeCode(a.MemoryModel.Provider) || !karmahelper.IsClaudeCode(a.SummaryModel.Provider) {
		t.Fatalf("not moved to Claude Code: %+v", a)
	}
	if len(a.FallbackModels) != 1 || !karmahelper.IsClaudeCode(a.FallbackModels[0].Provider) {
		t.Fatalf("API fallbacks kept: %+v", a.FallbackModels)
	}
	// The call keeps the memory model it would have used.
	if a.VoiceModel.Provider != "anthropic" || a.VoiceModel.Model != "claude-haiku" {
		t.Fatalf("voice model: %+v", a.VoiceModel)
	}
	if a.Model != "claude-sonnet" {
		t.Fatal("the configured model name is kept, for the API fallback")
	}
}

func TestHarnessEnvironStripsEveryModelKey(t *testing.T) {
	env := []string{
		"PATH=/bin", "HOME=/h", "ANTHROPIC_API_KEY=a", "KARMAX_FALLBACK_ANTHROPIC_API_KEY=f",
		"KARMAX_VOICE_ANTHROPIC_API_KEY=v", "KARMAX_MEMORY_ANTHROPIC_API_KEY=m",
		"KARMAX_VOICE_BEDROCK_API_KEY=b", "KARMAX_VOICE_ANTHROPIC_WORKSPACE=w", "GH_TOKEN=g",
	}
	got := strings.Join(stripModelCredentials(env), " ")
	for _, gone := range []string{"ANTHROPIC_API_KEY=", "FALLBACK_ANTHROPIC", "VOICE_ANTHROPIC_API_KEY", "MEMORY_ANTHROPIC", "BEDROCK_API_KEY"} {
		if strings.Contains(got, gone) {
			t.Errorf("%s reached the session env: %s", gone, got)
		}
	}
	for _, kept := range []string{"PATH=/bin", "HOME=/h", "GH_TOKEN=g", "KARMAX_VOICE_ANTHROPIC_WORKSPACE=w"} {
		if !strings.Contains(got, kept) {
			t.Errorf("%s was stripped", kept)
		}
	}
}

func TestExclusiveModeLine(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	hc := config.HarnessConfig{Enabled: true, Exclusive: true, APIFallbackAfter: "30m"}
	line, fb := ExclusiveModeLine(hc, env(map[string]string{config.APIFallbackKeyEnv: "k"}))
	if line != "brain: Claude Code only (exclusive); API: voice only" || !strings.Contains(fb, "30m") {
		t.Fatalf("%q / %q", line, fb)
	}
	if _, fb := ExclusiveModeLine(hc, env(nil)); !strings.Contains(fb, "never") {
		t.Fatalf("no key: %q", fb)
	}
}

// fakeChat stands in for gchat.send: it records, and never reaches Google.
type fakeChat struct {
	mu   sync.Mutex
	sent []map[string]any
}

func (f *fakeChat) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: "gchat.send", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (f *fakeChat) Execute(_ context.Context, in map[string]any) (tools.ToolResult, error) {
	f.mu.Lock()
	f.sent = append(f.sent, in)
	f.mu.Unlock()
	return tools.ToolResult{Output: "ok"}, nil
}
func (f *fakeChat) texts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.sent {
		out = append(out, m["space"].(string)+" | "+m["text"].(string))
	}
	return out
}

func exclusiveRuntime(t *testing.T, hc config.HarnessConfig, key string) (*KarmaxRuntime, *fakeChat, *time.Time) {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	reg := tools.NewRegistry()
	chat := &fakeChat{}
	reg.Register(chat)
	cfg := &config.KarmaxConfig{Harness: hc}
	rt := &KarmaxRuntime{cfg: cfg, store: db, log: zap.NewNop(), tools: reg, bus: bus.NewLog(db, "test", zap.NewNop())}
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	x := &exclusiveMode{hc: hc, getenv: func(k string) string {
		if k == config.APIFallbackKeyEnv {
			return key
		}
		return ""
	}}
	x.gate = harnessgate.New(harnessgate.Config{FallbackAfter: hc.FallbackAfter(), AlertAfter: hc.AlertAfterDuration(),
		HaveFallback: key != "", Now: func() time.Time { return now }, Notify: x.notify, Location: time.UTC})
	x.setAlert(rt.harnessAlert)
	rt.exclusive = x
	return rt, chat, &now
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Each change of state reaches the Chat space once, signed; repeats do not.
func TestHarnessAlertsReachTheSpaceOncePerTransition(t *testing.T) {
	hc := config.HarnessConfig{Enabled: true, Exclusive: true, APIFallbackAfter: "30m", AlertAfter: "10m",
		AlertSpace: "spaces/TEST", AlertSignature: "Assistant (AI)"}
	rt, chat, now := exclusiveRuntime(t, hc, "k")
	g := rt.exclusive.gate

	g.Failed("the account refused: rejected", time.Time{})
	*now = now.Add(11 * time.Minute)
	g.Tick()
	g.Tick()
	waitFor(t, func() bool { return len(chat.texts()) == 1 })
	*now = now.Add(20 * time.Minute)
	g.Failed("the account refused: rejected", time.Time{})
	g.Failed("the account refused: rejected", time.Time{})
	waitFor(t, func() bool { return len(chat.texts()) == 2 })
	g.ServedByAPI()
	rt.observeHarness(nil) // a harness call succeeded
	rt.observeHarness(nil)
	waitFor(t, func() bool { return len(chat.texts()) == 3 })
	time.Sleep(100 * time.Millisecond)

	got := chat.texts()
	if len(got) != 3 {
		t.Fatalf("want 3 messages, got %d: %v", len(got), got)
	}
	for i, want := range []string{"unavailable since 09:00", "API fallback", "back after 31m"} {
		if !strings.HasPrefix(got[i], "spaces/TEST | Assistant (AI): ") || !strings.Contains(got[i], want) {
			t.Errorf("message %d: %q, want it to contain %q", i, got[i], want)
		}
	}
	if !strings.Contains(got[2], "API meanwhile: 1") {
		t.Errorf("recovery should count API turns: %q", got[2])
	}
}

// Busy or slow turns are not outages; a refusal is.
func TestObserveHarnessClassifies(t *testing.T) {
	rt, _, _ := exclusiveRuntime(t, config.HarnessConfig{Enabled: true, Exclusive: true}, "")
	rt.observeHarness(harness.ErrSessionBusy)
	rt.observeHarness(harness.ErrTurnTimedOut)
	if rt.exclusive.gate.Status().Down {
		t.Fatal("a busy or slow turn started an outage")
	}
	rt.observeHarness(harness.ErrBreakerOpen{Reason: "quota"})
	if !rt.exclusive.gate.Status().Down {
		t.Fatal("a refusal did not start an outage")
	}
}

// Extraction in exclusive mode: the harness, and the API only in a declared
// fallback period, with the fallback key — never the call key.
func TestExclusiveExtraction(t *testing.T) {
	api := newExtractAPI(t, `[{"op":"add","fact":"from the API"}]`)
	hc := config.HarnessConfig{Enabled: true, Exclusive: true, APIFallbackAfter: "30m"}
	rt, _, now := exclusiveRuntime(t, hc, "k-fallback")
	x := rt.exclusive
	x.apiBase = api.srv.URL
	karmahelper.SetExclusive(nil)
	x.install()
	t.Cleanup(func() { karmahelper.SetExclusive(nil) })

	down := func(context.Context, string, string) (string, error) { return "", errors.New("harness down") }
	ex := x.extract(down, "claude-test", zap.NewNop())

	if _, err := ex(context.Background(), "gchat-memory", "batch"); err == nil {
		t.Fatal("outside a fallback period the harness's failure stands")
	}
	if n, _, _ := api.asked(); n != 0 {
		t.Fatalf("the API was called %d time(s) outside a fallback period", n)
	}

	x.gate.Failed("down", time.Time{})
	*now = now.Add(31 * time.Minute)
	x.gate.Failed("down", time.Time{})
	out, err := ex(context.Background(), "gchat-memory", "batch")
	if err != nil || !strings.Contains(out, "from the API") {
		t.Fatalf("in a fallback period: %q %v", out, err)
	}
	if _, _, head := api.asked(); head.Get("Authorization") != "Bearer k-fallback" {
		t.Errorf("extraction used %q, not the fallback key", head.Get("Authorization"))
	}
}

// A parked turn whose time has come goes back to its agent's journal as
// running; one older than a day is abandoned.
func TestRedeliverParkedTurnsAbandonsOldOnes(t *testing.T) {
	rt, _, _ := exclusiveRuntime(t, config.HarnessConfig{Enabled: true, Exclusive: true}, "")
	old := bus.Event{ID: "e-old", Kind: bus.EventCommsMessage, AgentID: "nobody", Timestamp: time.Now().Add(-25 * time.Hour)}
	raw, _ := json.Marshal(old)
	if _, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t1", AgentID: "nobody", EventID: old.ID, EventKind: string(old.Kind), EventJSON: string(raw), Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	_ = rt.store.ParkAgentTurn(old.ID, time.Now().Add(-time.Minute), "waiting")
	rt.agents = nil
	rt.redeliverParkedTurns(time.Now())
	if n, _ := rt.store.CountWaitingTurns(); n != 0 {
		t.Fatalf("an over-age parked turn is still waiting")
	}
}
