package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/harnessgate"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// Exclusive mode (harness.exclusive): Claude Code is the only brain.
//
//   - Every model session except a phone call's runs on Claude Code, whatever
//     provider it was configured with (applyExclusiveRouting, and
//     karmahelper's policy as the backstop for sessions built elsewhere).
//   - An agent turn Claude Code cannot take is parked and redelivered
//     (agent_turns status waiting, retry_at), not handed to a metered API.
//   - Only once the harness has been unavailable for harness.api_fallback_after
//     without a break may agent turns — and chat-memory extraction — use the
//     API, with KARMAX_FALLBACK_ANTHROPIC_API_KEY and no other key.
//   - The operators hear about it once per change of state: the app
//     notification, and a Google Chat space when harness.alert_space is set.

const (
	// apiFallbackKind labels the agent's metered fallback session; exclusive
	// mode lets it call the API only during a declared fallback period.
	apiFallbackKind = "api-fallback"
	// extractKind is chat-memory extraction's direct API call.
	extractKind = "extract"
	// voiceKind is a phone call's session: always allowed its API.
	voiceKind = "voice"
	// parkedMaxAge: a parked turn older than this is given up on and the
	// operator told, rather than answered a day late.
	parkedMaxAge = 24 * time.Hour
)

// ExclusiveModeLine is the one-line statement of the brain policy, for the
// startup log and `karmax doctor`.
func ExclusiveModeLine(hc config.HarnessConfig, getenv func(string) string) (line, fallback string) {
	if !hc.Exclusive {
		return "brain: harness with metered API fallback (harness.exclusive is off)", ""
	}
	line = "brain: Claude Code only (exclusive); API: voice only"
	switch after := hc.FallbackAfter(); {
	case after <= 0:
		fallback = "API fallback: never (harness.api_fallback_after unset)"
	case strings.TrimSpace(getenv(config.APIFallbackKeyEnv)) == "":
		fallback = fmt.Sprintf("API fallback: after %s of harness outage, but %s is empty, so never", shortDur(after), config.APIFallbackKeyEnv)
	default:
		fallback = fmt.Sprintf("API fallback: agent turns after %s of unbroken harness outage (%s)", shortDur(after), config.APIFallbackKeyEnv)
	}
	return line, fallback
}

// exclusiveMode is the runtime's half of exclusive mode.
type exclusiveMode struct {
	hc     config.HarnessConfig
	gate   *harnessgate.Gate
	getenv func(string) string

	mu    sync.Mutex
	alert func(harnessgate.Notice)

	// apiBase is another API endpoint, for tests.
	apiBase string
}

// newExclusiveMode is nil unless harness.exclusive is on.
func newExclusiveMode(cfg *config.KarmaxConfig, getenv func(string) string) *exclusiveMode {
	if !cfg.Harness.Exclusive {
		return nil
	}
	x := &exclusiveMode{hc: cfg.Harness, getenv: getenv}
	x.gate = harnessgate.New(harnessgate.Config{
		FallbackAfter: cfg.Harness.FallbackAfter(),
		AlertAfter:    cfg.Harness.AlertAfterDuration(),
		HaveFallback:  x.fallbackKey() != "",
		Notify:        x.notify,
	})
	return x
}

func (x *exclusiveMode) fallbackKey() string {
	return strings.TrimSpace(x.getenv(config.APIFallbackKeyEnv))
}

func (x *exclusiveMode) notify(n harnessgate.Notice) {
	x.mu.Lock()
	fn := x.alert
	x.mu.Unlock()
	if fn != nil {
		fn(n)
	}
}

func (x *exclusiveMode) setAlert(fn func(harnessgate.Notice)) {
	x.mu.Lock()
	x.alert = fn
	x.mu.Unlock()
}

// install puts the policy in karmahelper: only the call path, the fallback
// and extraction may keep an API provider, and the last two only while the
// gate has declared a fallback period.
func (x *exclusiveMode) install() {
	karmahelper.SetExclusive(&karmahelper.ExclusivePolicy{
		APIKinds: map[string]bool{voiceKind: true, apiFallbackKind: true, extractKind: true},
		Permit: func(kind string) error {
			if kind == voiceKind {
				return nil
			}
			if x.gate.FallbackActive() {
				return nil
			}
			return fmt.Errorf("Claude Code is the only brain, and no API fallback period is in effect")
		},
	})
}

// applyExclusiveRouting rewrites the agents' model settings so that every
// session they build runs on Claude Code: the main, memory and summary models
// become claude-code (their kinds still choose the harness kind, and so the
// model), and API fallback models are dropped. The call model is left as it
// was — a call answers in a second or two, which a harness session does not —
// and when none is set the memory model it would have used is kept for it.
func applyExclusiveRouting(cfg *config.KarmaxConfig) {
	cc := karmahelper.ProviderClaudeCode
	for i := range cfg.Agents {
		a := &cfg.Agents[i]
		if a.VoiceModel.Model == "" && a.MemoryModel.Model != "" && !karmahelper.IsClaudeCode(a.MemoryModel.Provider) {
			a.VoiceModel = a.MemoryModel
		}
		a.Provider = cc
		if a.MemoryModel.Model != "" || a.MemoryModel.Provider != "" {
			a.MemoryModel.Provider = cc
		}
		if a.SummaryModel.Model != "" || a.SummaryModel.Provider != "" {
			a.SummaryModel.Provider = cc
		}
		var keep []config.FallbackModelConfig
		for _, f := range a.FallbackModels {
			if karmahelper.IsClaudeCode(f.Provider) {
				keep = append(keep, f)
			}
		}
		a.FallbackModels = keep
	}
}

// fallbackModel is the model the agent-turn fallback runs on.
func (x *exclusiveMode) fallbackModel(def agent.AgentDef) string {
	if m := strings.TrimSpace(x.hc.APIFallbackModel); m != "" {
		return m
	}
	return def.Model
}

// exclusiveBrains wires each agent's thinking to its harness session in
// exclusive mode, with the metered fallback only when one is configured.
func (rt *KarmaxRuntime) wireExclusiveBrains(sender harnessSenderFor) {
	x := rt.exclusive
	key := x.fallbackKey()
	for _, a := range rt.agents.List() {
		def := a.Def()
		var fallback agent.Brain
		if x.hc.FallbackAfter() > 0 && key != "" {
			b, err := a.APIFallbackBrain(apiFallbackKind, x.fallbackModel(def), key)
			if err != nil {
				rt.log.Warn("exclusive: no API fallback for this agent", zap.String("agent", def.ID), zap.Error(err))
			} else {
				fallback = b
			}
		}
		sk := "agent:" + def.ID
		sender.prompts[sk] = harnessAgentPrompt(def)
		a.SetHarnessBrain(agent.NewExclusiveHarnessBrain(sender, sk, harnessKindOf(def), x.gate, fallback))
		a.SetOnParked(rt.refreshWaiting)
		rt.log.Info("harness: agent thinking routed to a session (exclusive)",
			zap.String("agent", def.ID), zap.Bool("api_fallback", fallback != nil))
	}
}

// observeHarness tells the gate what a harness call outside an agent turn
// found: a success ends an outage, a refusal or a broken harness starts one.
func (rt *KarmaxRuntime) observeHarness(err error) {
	if rt.exclusive == nil {
		return
	}
	if err == nil {
		rt.exclusive.gate.Succeeded()
		return
	}
	if harnessOutage(err) {
		rt.exclusive.gate.Failed(err.Error(), breakerResetsAt(err))
	}
}

// breakerResetsAt is when a breaker refusal clears, zero for anything else.
func breakerResetsAt(err error) time.Time {
	var open harness.ErrBreakerOpen
	if asBreakerOpen(err, &open) {
		return open.ResetsAt
	}
	return time.Time{}
}

// harnessAlert tells the operators about a change in the harness's state:
// the log, the app notification, and the configured Chat space. Each change
// arrives here once (the gate sees to that).
func (rt *KarmaxRuntime) harnessAlert(n harnessgate.Notice) {
	sig := strings.TrimSpace(rt.cfg.Harness.AlertSignature)
	if sig == "" {
		sig = "KARMAX"
	}
	text := sig + ": " + n.Text
	rt.log.Warn("harness: "+string(n.Kind), zap.String("notice", n.Text))
	kind := "alert"
	if n.Kind == harnessgate.NoticeRecovered {
		kind = "info"
	}
	builtin.PushAppNotification(rt.store, rt.loopDefaultAgent, kind, n.Title, n.Text)
	space := strings.TrimSpace(rt.cfg.Harness.AlertSpace)
	if space == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := rt.sendChatAlert(ctx, space, text); err != nil {
			rt.log.Warn("harness: could not post the alert to Google Chat", zap.String("space", space), zap.Error(err))
		}
	}()
}

// sendChatAlert posts one message to a Chat space through the gchat.send tool.
func (rt *KarmaxRuntime) sendChatAlert(ctx context.Context, space, text string) error {
	if rt.tools == nil {
		return fmt.Errorf("no tool registry")
	}
	t, ok := rt.tools.Get("gchat.send")
	if !ok {
		return fmt.Errorf("gchat.send is not registered (no Google account on this host?)")
	}
	res, err := t.Execute(ctx, map[string]any{"space": space, "text": text})
	if err != nil {
		return err
	}
	if res.IsError {
		return fmt.Errorf("%s", res.Error)
	}
	return nil
}

// refreshWaiting tells the gate how many turns are parked.
func (rt *KarmaxRuntime) refreshWaiting() {
	if rt.exclusive == nil || rt.store == nil {
		return
	}
	if n, err := rt.store.CountWaitingTurns(); err == nil {
		rt.exclusive.gate.SetWaiting(n)
	}
}

// startExclusiveWorkers announces outages that outlast alert_after even
// when nothing new arrives, and redelivers parked turns when their time
// comes — including ones parked before a restart.
func (rt *KarmaxRuntime) startExclusiveWorkers(ctx context.Context) {
	if rt.exclusive == nil {
		return
	}
	rt.exclusive.setAlert(rt.harnessAlert)
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			rt.refreshWaiting()
			rt.exclusive.gate.Tick()
			rt.redeliverParkedTurns(time.Now())
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// redeliverParkedTurns hands every parked turn whose time has come back to
// its agent. A turn parked for longer than a day is abandoned, and said so.
func (rt *KarmaxRuntime) redeliverParkedTurns(now time.Time) {
	turns, err := rt.store.DueWaitingTurns(now, 20)
	if err != nil {
		rt.log.Warn("exclusive: could not read parked turns", zap.Error(err))
		return
	}
	for _, t := range turns {
		var evt bus.Event
		if err := json.Unmarshal([]byte(t.EventJSON), &evt); err != nil || evt.ID == "" {
			_ = rt.store.FinishAgentTurn(t.EventID, store.TurnDead, "a parked turn's event could not be read")
			continue
		}
		born := evt.Timestamp
		if born.IsZero() {
			born = t.StartedAt
		}
		if now.Sub(born) > parkedMaxAge {
			_ = rt.store.FinishAgentTurn(t.EventID, store.TurnDead, "parked longer than a day waiting for Claude Code")
			builtin.PushAppNotification(rt.store, t.AgentID, "alert", "A queued message was dropped",
				fmt.Sprintf("%s waited more than a day for Claude Code and will not be answered.", t.EventKind))
			continue
		}
		a, ok := rt.agents.Get(t.AgentID)
		if !ok {
			continue
		}
		if rt.openTurn(evt) {
			rt.log.Info("exclusive: redelivering a parked turn", zap.String("event", evt.ID), zap.String("kind", t.EventKind))
			if err := a.Send(evt); err != nil {
				_ = rt.store.ParkAgentTurn(evt.ID, now.Add(2*time.Minute), "could not redeliver: "+err.Error())
			}
		}
	}
}

// exclusiveExtract is chat-memory extraction in exclusive mode: on the
// harness; on the API only during a declared fallback period, with the
// fallback key and never another.
func (x *exclusiveMode) extract(harness extractFn, model string, log *zap.Logger) extractFn {
	return func(ctx context.Context, key, prompt string) (string, error) {
		text, err := harness(ctx, key, prompt)
		if err == nil || ctx.Err() != nil || !x.gate.FallbackActive() {
			return text, err
		}
		apiKey := x.fallbackKey()
		if apiKey == "" || strings.TrimSpace(model) == "" {
			return text, err
		}
		log.Warn("extraction: the harness is out and a fallback period is in effect; this batch goes to the API",
			zap.String("loop", key), zap.Error(err))
		return karmahelper.AskDirect(ctx, karmahelper.SessionConfig{
			Kind: extractKind, Provider: "anthropic", Model: model,
			MaxTokens: extractTokens, MaxRetries: 2, AnthropicAPIKey: apiKey, AnthropicBaseURL: x.apiBase,
			Thinking: karmahelper.ThinkingAdaptive, Whole: true,
		}, prompt)
	}
}

// chatExtractor is how chat batches become memory: in exclusive mode the
// harness, with the API only in a declared fallback period; otherwise the API
// when extract_model names one (with its own key), and the harness behind it.
func chatExtractor(x *exclusiveMode, a0 config.AgentDefConfig, hc config.HarnessConfig, harness extractFn, log *zap.Logger) extractFn {
	if x == nil {
		return newAPIExtract(a0.ExtractModel, os.Getenv).orElse(harness, log)
	}
	model := ""
	if a0.ExtractModel.Provider == "anthropic" {
		model = a0.ExtractModel.Model
	}
	if model == "" {
		model = strings.TrimSpace(hc.APIFallbackModel)
	}
	if model == "" {
		model = a0.Model // the provider was moved to Claude Code; the name is the configured one
	}
	return x.extract(harness, model, log)
}

// shortDur prints 30m rather than 30m0s.
func shortDur(d time.Duration) string {
	out := d.String()
	if strings.HasSuffix(out, "m0s") {
		out = strings.TrimSuffix(out, "0s")
	}
	if strings.HasSuffix(out, "h0m") {
		out = strings.TrimSuffix(out, "0m")
	}
	return out
}
