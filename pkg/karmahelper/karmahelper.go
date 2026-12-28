package karmahelper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karma/ai"
	"github.com/MelloB1989/karma/models"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/toolscope"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
)

// FallbackModel defines an alternative provider+model to try when the primary fails.
type FallbackModel struct {
	Provider string
	Model    string
}

// TokenInfo holds token usage from a single chat completion call.
type TokenInfo struct {
	InputTokens  int
	OutputTokens int
	TotalTokens  int
	// CacheReadTokens is the part of the prompt served from cache, billed at
	// roughly a tenth of fresh input; CacheWriteTokens is what was written this
	// call. Both zero on providers without prompt caching.
	CacheReadTokens  int
	CacheWriteTokens int
}

type SessionConfig struct {
	Provider       string
	Model          string
	SystemPrompt   string
	Temperature    float32
	MaxTokens      int
	FallbackModels []FallbackModel
	// MaxToolPasses bounds tool round-trips per turn. Zero keeps the default
	// (8). A voice turn wants 2: at roughly a second per model pass, an
	// eight-pass deliberation is a hung-up phone.
	MaxToolPasses int
	// MaxRetries bounds same-model retries before falling back. Zero keeps the
	// default (3). Retries carry one- and two-second backoffs, so on a latency
	// budget a retry IS the failure — voice wants 1, reaching the fallback
	// model while a patient caller would still be waiting out the first backoff.
	MaxRetries int
	// Kind and AgentID label this session's spend. Every session reports its
	// usage through the package meter (see OnUsage); these say which part of
	// the system to bill it to. A session that sets neither still reports —
	// as "unlabelled", which is a bug worth seeing rather than spend worth
	// losing.
	Kind    string
	AgentID string
	// SessionKey, for a claude-code session, names the Claude Code
	// conversation its turns continue. Sessions that share a key share a warm
	// conversation across instances; without one each Session gets its own.
	SessionKey string
	// BedrockAPIKey and BedrockRegion scope a bearer key to this session (and
	// its fallbacks) instead of a process-wide env var.
	BedrockAPIKey string
	BedrockRegion string
	// AnthropicAPIKey, on an "anthropic" session, is a key of the session's
	// own: its turns go straight to the Anthropic API and stream, and the key
	// never enters the process environment (see direct). AnthropicWorkspace
	// names the workspace a key not scoped to one spends from.
	// AnthropicBaseURL is another endpoint, for tests.
	AnthropicAPIKey    string
	AnthropicWorkspace string
	AnthropicBaseURL   string
	// Thinking is ThinkingOff for a session that wants the first word soonest
	// (a phone call); empty leaves it to the model. A model that will not
	// run without thinking is asked again with it, once, and remembered.
	// ThinkingAdaptive lets the model think as much as the question needs.
	Thinking string
	// Once makes any tool call the end of trying: when the model fails after
	// one, the turn fails with what ran, instead of being started over on this
	// model or the next. Without it only a tool known to send does that.
	Once bool
	// Whole makes a reply cut off at the output cap an error instead of a
	// reply: half an answer that is parsed is worse than none.
	Whole bool
	// Cut says that nothing of the operator's is in the session's prompt or its
	// conversation: what is there is of whoever it answers. Only such a session,
	// with tools that start nothing, may answer somebody else (internal/circle).
	Cut bool
	// OnUsage sees this session's own model calls with the model that actually
	// answered, in addition to the package meter.
	OnUsage func(Usage)
}

// ThinkingOff asks a model to answer without thinking first.
const ThinkingOff = "off"

// ThinkingAdaptive asks a model to think first when the question needs it.
const ThinkingAdaptive = "adaptive"

// ErrCutOff is a reply that stopped at the output cap, on a session that
// wants its replies whole.
var ErrCutOff = errors.New("the reply stopped at the output cap")

// Usage is one model call's cost, as reported to the meter.
type Usage struct {
	Kind         string
	AgentID      string
	Provider     string
	Model        string
	InputTokens  int
	OutputTokens int
	CacheRead    int
	CacheWrite   int
}

// usageMeter receives every model call made through this package.
//
// Accounting lives HERE, not at the call sites, because it was at the call
// sites: three of twelve sessions recorded their spend and the other nine did
// not, so the tracker reported a fifth of a bill that was five times bigger.
// A session that forgets to report is the default failure mode of per-site
// accounting; there is no way to forget from inside the constructor.
var usageMeter atomic.Pointer[func(Usage)]

// OnUsage installs the meter. Called once at startup.
func OnUsage(fn func(Usage)) {
	if fn == nil {
		usageMeter.Store(nil)
		return
	}
	usageMeter.Store(&fn)
}

// callMeter hears how every call to a provider's API ended, after its retries.
var callMeter atomic.Pointer[func(provider string, err error)]

// OnCall installs what hears of calls. Without it an outage shows only as each
// caller's own failure, or not at all where a fallback answers.
func OnCall(fn func(provider string, err error)) {
	if fn == nil {
		callMeter.Store(nil)
		return
	}
	callMeter.Store(&fn)
}

func reportCall(ctx context.Context, provider string, err error) {
	fn := callMeter.Load()
	if fn == nil || ctx.Err() != nil {
		return // given up by the caller, which says nothing of the provider
	}
	if isToolPassExhaustion(err) || errors.Is(err, ErrCutOff) {
		err = nil // it answered
	}
	(*fn)(provider, err)
}

func reportUsage(cfg SessionConfig, provider, model string, t TokenInfo) {
	fn := usageMeter.Load()
	if (fn == nil && cfg.OnUsage == nil) || (t.InputTokens == 0 && t.OutputTokens == 0) {
		return
	}
	kind := cfg.Kind
	if kind == "" {
		kind = "unlabelled"
	}
	u := Usage{
		Kind: kind, AgentID: cfg.AgentID, Provider: provider, Model: model,
		InputTokens: t.InputTokens, OutputTokens: t.OutputTokens,
		CacheRead: t.CacheReadTokens, CacheWrite: t.CacheWriteTokens,
	}
	if fn != nil {
		(*fn)(u)
	}
	if cfg.OnUsage != nil {
		cfg.OnUsage(u)
	}
}

type Session struct {
	streamMu   sync.Mutex
	onText     func(string)
	cfg        SessionConfig
	tools      []tools.Tool
	history    models.AIChatHistory
	kai        *ai.KarmaAI // karma's client; nil on a Claude Code or direct session
	eng        engine      // what answers a turn; nil on a Claude Code session
	LastTokens TokenInfo
	rec        *callRecorder
	// actor is who this turn acts on behalf of.
	//
	// karma builds the context it hands a tool handler from
	// context.Background(), so nothing carried on the caller's context
	// survives the trip through the model. For a per-user connector that is
	// fatal: it resolves whose Google account to use from the context, found
	// nobody, and refused every call — while the connector itself was
	// connected, granted and healthy.
	//
	// Guarded because the session is reused across turns; a turn holds the
	// caller's lock for its whole length, so this is only ever one turn's.
	actorMu sync.RWMutex
	actor   string

	// ccKey is this session's own Claude Code conversation, when it has no
	// configured SessionKey.
	ccKey     string
	ccKeyOnce sync.Once
}

// setActor records whose behalf the current turn acts on.
func (s *Session) setActor(a string) {
	s.actorMu.Lock()
	s.actor = a
	s.actorMu.Unlock()
}

// currentActor is read at tool-call time, not at session build time, because
// the session outlives any one turn.
func (s *Session) currentActor() string {
	s.actorMu.RLock()
	defer s.actorMu.RUnlock()
	return s.actor
}

// callRecorder captures what the model actually invoked during one turn.
//
// karma executes tools itself (UseMCPExecution defaults on) and its terminal
// response carries no ToolCalls, so the only place that knows a tool ran is the
// wrapper around the tool's own Execute. Without this the caller sees zero tool
// calls on every turn — which made the act-evidence guard re-prompt "you called
// NO tool" at agents that had just called one, and the model do the work twice.
type callRecorder struct {
	mu    sync.Mutex
	calls []ToolCallRecord
	// said: a tool sent something to somebody during this turn.
	said bool
	once bool // see SessionConfig.Once
	// source is where the current turn came from.
	source memory.Source
	// turn notes what the current turn is shown.
	turn   *memory.Turn
	circle *circle.Circle
	// guard is asked before each of the current turn's tools (WithGuard).
	guard Guard
	// around runs each of them (WithAround).
	around Around
}

// Guard says why a tool may not run now, or nil.
type Guard func(tools.Tool) error

type guardKey struct{}

// WithGuard has every tool a turn under ctx calls ask g first. A tool g
// refuses does not run, and the model is told why.
func WithGuard(ctx context.Context, g Guard) context.Context {
	return context.WithValue(ctx, guardKey{}, g)
}

func guardFrom(ctx context.Context) Guard {
	g, _ := ctx.Value(guardKey{}).(Guard)
	return g
}

// Around is called as each of a turn's tools starts, and what it returns as
// the tool ends.
type Around func(tools.Tool) func()

type aroundKey struct{}

// WithAround has every tool a turn under ctx calls run inside a.
func WithAround(ctx context.Context, a Around) context.Context {
	return context.WithValue(ctx, aroundKey{}, a)
}

func aroundFrom(ctx context.Context) Around {
	a, _ := ctx.Value(aroundKey{}).(Around)
	return a
}

func (a Around) run(t tools.Tool, fn func()) {
	if a != nil {
		defer a(t)()
	}
	fn()
}

func (g Guard) refuses(t tools.Tool) error {
	if g == nil {
		return nil
	}
	return g(t)
}

// refuses asks the current turn's guard.
func (c *callRecorder) refuses(t tools.Tool) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	g := c.guard
	c.mu.Unlock()
	return g.refuses(t)
}

// arounds is the current turn's Around.
func (c *callRecorder) arounds() Around {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.around
}

// from notes where the turn that starts now came from, by its context.
func (c *callRecorder) from(ctx context.Context) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.source, c.guard, c.around, c.circle = memory.SourceFrom(ctx), guardFrom(ctx), aroundFrom(ctx), nil
	c.turn = memory.TurnFrom(ctx)
	if who, ok := circle.From(ctx); ok {
		c.circle = &who
	}
}

// sourced is a tool's context with the turn and its source put back.
func (c *callRecorder) sourced(ctx context.Context) context.Context {
	if c == nil {
		return ctx
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.circle != nil {
		ctx = circle.With(ctx, *c.circle)
	}
	return memory.InTurn(memory.WithSource(ctx, c.source), c.turn)
}

func (c *callRecorder) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls, c.said = nil, false
}

func (c *callRecorder) add(r ToolCallRecord) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls, c.said = append(c.calls, r), c.said || r.said
}

// spent reports a turn that must not be started over when its model fails: a
// tool sent something to somebody since the last reset, and it would go out
// again. A session with Once does not tell tools apart: a shell sends too.
func (c *callRecorder) spent() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.said || (c.once && c.ran())
}

// ran reports whether a call since the last reset ran, not refused by a
// guard. The caller holds c.mu.
func (c *callRecorder) ran() bool {
	return slices.ContainsFunc(c.calls, func(r ToolCallRecord) bool { return !r.refused })
}

// sends reports whether t is a tool that sends to people.
func sends(t tools.Tool) bool {
	_, as := t.(tools.SendsAsOperator)
	return as || tools.CanonicalName(t.Manifest().Name) == "comms_send"
}

// acted reports whether any tool has run since the last reset, without
// consuming the records.
func (c *callRecorder) acted() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ran()
}

// take returns this turn's calls and clears them.
func (c *callRecorder) take() []ToolCallRecord {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.calls
	c.calls = nil
	return out
}

type ToolCallRecord struct {
	ID     string
	Name   string
	Input  map[string]any
	Result tools.ToolResult
	Error  error
	said   bool // it sent something to somebody
	// refused: a guard stopped it before it ran (scope or lease); it is
	// recorded, and it never counts as the turn having acted.
	refused bool
}

// Refused reports a call that a guard stopped before it ran.
func (r ToolCallRecord) Refused() bool { return r.refused }

func NewSession(cfg SessionConfig, agentTools []tools.Tool) *Session {
	rec := &callRecorder{once: cfg.Once}
	s := &Session{
		cfg:   cfg,
		tools: agentTools,
		rec:   rec,
		history: models.AIChatHistory{
			Messages: []models.AIMessage{},
		},
	}
	// Built after the session exists, so its tool handlers can read the actor
	// of whichever turn is running. This is the default path — the one every
	// turn without lent or withheld tools takes — so a nil source here means
	// the actor is lost on almost every call.
	// A claude-code session has no API client at all. Building one would
	// resolve an unknown provider name, and an unknown provider falls through
	// to real OpenAI.
	if !IsClaudeCode(cfg.Provider) {
		s.eng = buildEngine(cfg, agentTools, rec, s.currentActor)
		if k, ok := s.eng.(karmaEngine); ok {
			s.kai = k.kai
		}
	}
	return s
}

// GetLastTokens returns the token usage from the most recent chat call.
func (s *Session) GetLastTokens() TokenInfo {
	return s.LastTokens
}

// GetHistory returns a pointer to the current in-memory chat history.
func (s *Session) GetHistory() models.AIChatHistory {
	return s.history
}

// SetHistory replaces the session history after loading persisted state or
// compacting long conversations.
func (s *Session) SetHistory(history models.AIChatHistory) {
	sanitizeHistory(&history)
	s.history = history
}

// SetContext sets the Context field on the session's history so the LLM
// receives dynamic context alongside the system prompt.
func (s *Session) SetContext(ctx string) {
	s.history.Context = CleanContent(ctx)
}

// Chat sends a user message through the model and returns the response,
// tool call records, token info, and any error. It sanitizes history to
// remove stale tool call metadata before calling the API, retries on
// transient errors with exponential backoff, and falls back to alternative
// models if the primary is exhausted.
func (s *Session) Chat(ctx context.Context, userMessage string) (string, []ToolCallRecord, TokenInfo, error) {
	return s.ChatWithExtraTools(ctx, userMessage, nil)
}

// ChatWithExtraTools is Chat with tools available for this turn only.
//
// Used to lend a WASM workflow the agent's attention: the tools a workflow
// provides belong on the turns that workflow caused, and nowhere else. A
// hundred installed workflows must not put a hundred tools in every prompt.
//
// The model is rebuilt for the turn rather than the session being mutated,
// which is what makes "this turn only" true even if the call fails partway.
// buildKarmaAI is pure construction, so it is cheap enough to do per turn.
func (s *Session) ChatWithExtraTools(ctx context.Context, userMessage string, extra []tools.Tool) (string, []ToolCallRecord, TokenInfo, error) {
	return s.ChatWithTurnTools(ctx, userMessage, extra, nil)
}

// ChatWithTurnTools is one turn with tools added and tools withheld.
//
// Withholding is what a prompt cannot do. The hot-sync pass is told, at length
// and in capitals, that it does not speak — "do not call comms.send, do not
// call wacli send, and do not delegate a send" — and it answered a question in
// the operator's chat anyway, an hour and a half after the question had already
// been answered. A capability the model holds is a capability it will
// eventually use, whatever the instructions around it say. A pass that must not
// speak is handed no way to speak.
func (s *Session) ChatWithTurnTools(ctx context.Context, userMessage string, extra []tools.Tool, withhold map[string]bool) (string, []ToolCallRecord, TokenInfo, error) {
	if err := circle.Allow(ctx, "model "+s.cfg.Kind, s.reach(extra)); err != nil {
		return "", nil, TokenInfo{}, err
	}
	if IsClaudeCode(s.cfg.Provider) {
		return s.chatViaClaudeCode(ctx, userMessage, turnToolSet(s.tools, extra, withhold))
	}
	if len(extra) == 0 && len(withhold) == 0 {
		return s.chat(ctx, userMessage, s.eng, s.tools)
	}
	turnTools := turnToolSet(s.tools, extra, withhold)
	return s.chat(ctx, userMessage, buildEngine(s.cfg, turnTools, s.rec, s.currentActor), turnTools)
}

// reach is what a turn of this session lets its model touch. A Claude Code
// session has a shell, whatever its caller says.
func (s *Session) reach(extra []tools.Tool) circle.Reach {
	if !s.cfg.Cut || IsClaudeCode(s.cfg.Provider) {
		return circle.Whole
	}
	for _, t := range append(append([]tools.Tool(nil), s.tools...), extra...) {
		if !t.Manifest().StartsNothing {
			return circle.Whole
		}
	}
	return circle.Cut
}

func (s *Session) chat(ctx context.Context, userMessage string, kai engine, turnTools []tools.Tool) (string, []ToolCallRecord, TokenInfo, error) {
	if IsClaudeCode(s.cfg.Provider) {
		return s.chatViaClaudeCode(ctx, userMessage, turnTools)
	}
	// Taken from the caller's context, before the model sees anything — never
	// from a tool argument, or the model could choose whose mailbox it reads.
	s.setActor(connectorkit.ActorFrom(ctx))
	s.rec.from(ctx)
	gate := newStreamGate(s.turnStream())
	userMessage = CleanContent(userMessage)
	s.history.Messages = append(s.history.Messages, models.AIMessage{
		Role:    models.User,
		Message: userMessage,
	})

	// --- Sanitize history: strip stale tool call metadata ---
	sanitizeHistory(&s.history)

	// Cleared per turn so a retry or a fallback model cannot inherit the calls
	// of the attempt before it.
	if s.rec != nil {
		s.rec.reset()
	}

	// --- Try primary model with retries ---
	retries := s.cfg.MaxRetries
	if retries <= 0 {
		retries = 3
	}
	resp, err := chatWithRetry(ctx, kai, &s.history, retries, s.rec, gate)
	reportCall(ctx, s.cfg.Provider, err)
	if err == nil {
		// A gateway that pre-prompts the model with its OWN identity sometimes
		// answers as that identity instead of as this agent. It arrives as a
		// normal 200 with a well-formed body, so nothing on the error path sees
		// it — caught here or it reaches the operator verbatim.
		if isPersonaBreak(resp.AIResponse) && len(resp.ToolCalls) == 0 {
			if s.rec.spent() {
				return "", s.rec.take(), TokenInfo{}, errors.New("model answered out of character after it had acted")
			}
			log.Printf("[karmahelper] the model answered as something other than this agent; retrying")
			retry, rerr := chatWithRetry(ctx, kai, &s.history, 1, s.rec, gate)
			switch {
			case rerr == nil && !isPersonaBreak(retry.AIResponse):
				return s.processResponse(retry)
			case transportFallback() != nil && len(turnTools) == 0:
				log.Printf("[karmahelper] still out of character; trying the out-of-band path")
				if out, ferr := transportFallback()(ctx, userMessage); ferr == nil {
					return CleanContent(out), nil, TokenInfo{}, nil
				}
			}
			// Returned as a failure rather than passed through: the operator
			// reading "I'm <the gateway>" is the bug being fixed here.
			return "", s.rec.take(), TokenInfo{}, fmt.Errorf("model answered out of character and no path recovered it")
		}
		return s.processResponse(resp)
	}

	primaryErr := err
	log.Printf("[karmahelper] primary model %s/%s failed after retries: %v", s.cfg.Provider, s.cfg.Model, err)

	// Running out of tool passes is not a failed turn — it is an unfinished
	// one. The model called tools until the budget ran out and never got to
	// write the answer, so everything it just learned is thrown away and the
	// operator is told nothing at all. 101 turns died this way in three days.
	//
	// Every configured fallback would hit the same wall on the same history,
	// so the retry that helps is the one WITHOUT tools: the model cannot call
	// anything else, and has to answer from what it already has.
	if isToolPassExhaustion(primaryErr) {
		log.Printf("[karmahelper] tool passes exhausted; asking for an answer with tools off")
		sanitizeHistory(&s.history)
		if resp, ferr := chatWithRetry(ctx, buildEngine(s.cfg, nil, s.rec, s.currentActor), &s.history, 1, s.rec, gate); ferr == nil {
			if strings.TrimSpace(CleanContent(resp.AIResponse)) != "" {
				return s.processResponse(resp)
			}
		} else {
			log.Printf("[karmahelper] the tools-off answer also failed: %v", ferr)
		}
	}

	// --- Try fallback models ---
	for i, fb := range s.cfg.FallbackModels {
		if s.rec.spent() {
			break
		}
		log.Printf("[karmahelper] trying fallback model %d: %s/%s", i+1, fb.Provider, fb.Model)

		// A Claude Code fallback cannot be built as an API client: an unknown
		// provider resolves to real OpenAI. It runs on its own path instead.
		// The user's message is already in history, and that path adds it,
		// so it comes off first.
		if IsClaudeCode(fb.Provider) {
			if n := len(s.history.Messages); n > 0 && s.history.Messages[n-1].Role == models.User {
				s.history.Messages = s.history.Messages[:n-1]
			}
			out, recs, info, ccErr := s.chatViaClaudeCode(ctx, userMessage, turnTools)
			if ccErr == nil {
				log.Printf("[karmahelper] fallback to claude-code succeeded")
				return out, recs, info, nil
			}
			log.Printf("[karmahelper] fallback to claude-code failed: %v", ccErr)
			for _, r := range recs {
				s.rec.add(r)
			}
			continue
		}
		fbCfg := s.cfg
		fbCfg.Provider = fb.Provider
		fbCfg.Model = fb.Model

		// Built with the TURN's tools, not the session's: a fallback that
		// silently dropped the lent ones would answer without the tools the
		// question needed and look like the model simply chose not to use them.
		fbKai := buildEngine(fbCfg, turnTools, s.rec, s.currentActor)

		// Re-sanitize before each fallback attempt
		sanitizeHistory(&s.history)

		resp, err = chatWithRetry(ctx, fbKai, &s.history, 2, s.rec, gate)
		reportCall(ctx, fb.Provider, err)
		if err == nil {
			log.Printf("[karmahelper] fallback model %s/%s succeeded", fb.Provider, fb.Model)
			return s.processResponseAs(resp, fb.Provider, fb.Model)
		}

		log.Printf("[karmahelper] fallback model %s/%s failed: %v", fb.Provider, fb.Model, err)
	}

	// Last resort: a path that does not share the primary's transport.
	//
	// The fallback models above are NOT redundancy in the deployment this runs
	// in — every one of them is reached through the same ANTHROPIC_BASE_URL, so
	// when that one process dies they all fail together. 141 loop failures over
	// three days were a single dead gateway wearing a fallback chain's costume.
	//
	// Installed by the runtime rather than built in, because this package must
	// not know about the harness, the store, or the CLI it shells out to.
	// Tools are the one thing that cannot cross over, so a session that lent
	// tools fails rather than quietly answering without them.
	if fn := transportFallback(); fn != nil && len(turnTools) == 0 && !s.rec.spent() && isTransportFailure(primaryErr) {
		log.Printf("[karmahelper] every model shares a dead transport; trying the out-of-band fallback")
		if out, ferr := fn(ctx, userMessage); ferr == nil {
			return CleanContent(out), nil, TokenInfo{}, nil
		} else {
			log.Printf("[karmahelper] out-of-band fallback also failed: %v", ferr)
		}
	}

	// With what the tools did before it failed, or the caller would think
	// nothing was done and have it done again.
	return "", s.rec.take(), TokenInfo{}, fmt.Errorf("all models failed, primary error: %w", primaryErr)
}

// TransportFallback answers a prompt over a path independent of the configured
// providers. Nil means there is none.
type TransportFallback func(ctx context.Context, prompt string) (string, error)

var (
	fallbackMu sync.RWMutex
	fallbackFn TransportFallback
)

// SetTransportFallback installs the last-resort model path for every session in
// the process. Called once by the runtime at startup.
func SetTransportFallback(fn TransportFallback) {
	fallbackMu.Lock()
	defer fallbackMu.Unlock()
	fallbackFn = fn
}

func transportFallback() TransportFallback {
	fallbackMu.RLock()
	defer fallbackMu.RUnlock()
	return fallbackFn
}

// isTransportFailure reports whether the model could not be REACHED, as opposed
// to having been reached and having declined. Only the former is worth trying
// on another path: a refusal or a malformed request fails identically wherever
// it is sent.
// isToolPassExhaustion reports whether the turn ended because the model used
// up its tool round-trips rather than because anything broke.
//
// Matched on the message because karma returns a bare fmt.Errorf here, with no
// typed error to check.
func isToolPassExhaustion(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "exceeded tool execution passes")
}

func isTransportFailure(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, sig := range []string{
		"connection refused", "no such host", "connection reset",
		"i/o timeout", "dial tcp", "context deadline exceeded",
		"502", "503", "504", "eof",
	} {
		if strings.Contains(s, sig) {
			return true
		}
	}
	return false
}

// isPersonaBreak reports whether a reply is the model introducing itself as
// something other than this agent — the signature of an inference gateway whose
// own system prompt won over the one this process sent.
//
// Matched only on FIRST-PERSON identity claims. The operator works on the
// gateway itself, so a reply that merely mentions it by name is ordinary
// conversation and must not trip this.
func isPersonaBreak(response string) bool {
	s := strings.ToLower(response)
	for _, sig := range []string{
		"i'm kiro", "i am kiro", "as kiro, i",
		"i'm not karmax", "i am not karmax",
		"i'm an ai development environment", "i am an ai development environment",
		"i'm an ai-powered development environment", "i am an ai-powered development environment",
	} {
		if strings.Contains(s, sig) {
			return true
		}
	}
	return false
}

// processResponse extracts the AI response text, tool call records, and token
// info from a successful AIChatResponse.
func (s *Session) processResponse(resp *models.AIChatResponse) (string, []ToolCallRecord, TokenInfo, error) {
	return s.processResponseAs(resp, s.cfg.Provider, s.cfg.Model)
}

// processResponseAs bills the model that actually answered, which on a
// fallback is not the session's primary.
func (s *Session) processResponseAs(resp *models.AIChatResponse, provider, model string) (string, []ToolCallRecord, TokenInfo, error) {
	tokens := TokenInfo{
		InputTokens:      resp.InputTokens,
		OutputTokens:     resp.OutputTokens,
		TotalTokens:      resp.Tokens,
		CacheReadTokens:  resp.CacheReadTokens,
		CacheWriteTokens: resp.CacheWriteTokens,
	}
	s.LastTokens = tokens
	// Every model call, whichever session made it and whether or not the
	// response is usable — those tokens were bought either way.
	reportUsage(s.cfg, provider, model, tokens)
	response := CleanContent(resp.AIResponse)

	// Collected before the empty-response check: a turn that ran tools and then
	// returned no text still ran them, and the caller needs to know that.
	var executed []ToolCallRecord
	if s.rec != nil {
		executed = s.rec.take()
	}

	// A turn that acted and then had nothing to say has succeeded: a call
	// ended by hanging up needs no parting line. Empty with nothing done is
	// still the failure it always was.
	if strings.TrimSpace(response) == "" && len(executed) > 0 {
		return "", executed, tokens, nil
	}
	if strings.TrimSpace(response) == "" {
		return "", executed, tokens, fmt.Errorf("empty response from model after sanitization")
	}

	// What the wrapper saw beats what the provider reported. Providers that run
	// tools server-side return none at all; the ones that hand them back
	// unexecuted are covered by the fallback below.
	if len(executed) > 0 {
		return response, executed, tokens, nil
	}

	var records []ToolCallRecord
	for _, tc := range resp.ToolCalls {
		var input map[string]any
		json.Unmarshal([]byte(tc.Function.Arguments), &input)
		records = append(records, ToolCallRecord{
			ID:    tc.ID,
			Name:  tc.Function.Name,
			Input: input,
		})
	}

	s.history.Messages = append(s.history.Messages, models.AIMessage{
		Role:    models.Assistant,
		Message: response,
	})
	sanitizeHistory(&s.history)

	return response, records, tokens, nil
}

// sanitizeHistory removes stale tool call metadata from history messages.
// This prevents "input item ID does not belong to this connection" errors
// from Anthropic and similar providers when persisted history contains
// tool call IDs from a previous API connection.
// Tool-role messages are converted to assistant messages with a prefix to
// preserve conversation context while removing stale API-specific IDs.
func sanitizeHistory(history *models.AIChatHistory) {
	cleaned := make([]models.AIMessage, 0, len(history.Messages))
	history.SystemMsg = CleanContent(history.SystemMsg)
	history.Context = CleanContent(history.Context)
	for _, msg := range history.Messages {
		msg.Message = CleanContent(msg.Message)
		// Convert tool-role messages to assistant messages to preserve context
		if msg.Role == models.Tool {
			cleaned = append(cleaned, models.AIMessage{
				Role:    models.Assistant,
				Message: CleanContent("[Tool Result] " + msg.Message),
			})
			continue
		}
		// Clear tool call fields on assistant messages
		if msg.Role == models.Assistant {
			msg.ToolCalls = nil
		}
		// Clear any stale ToolCallId
		msg.ToolCallId = ""
		cleaned = append(cleaned, msg)
	}
	history.Messages = cleaned
}

// CleanContent strips model-internal reasoning blocks and trims whitespace
// before text is sent to an API, saved, or sent back through a channel.
func CleanContent(s string) string {
	for {
		lower := strings.ToLower(s)
		start := strings.Index(lower, "<think>")
		if start == -1 {
			break
		}
		end := strings.Index(lower[start:], "</think>")
		if end == -1 {
			s = s[:start]
			break
		}
		end += start
		s = s[:start] + s[end+len("</think>"):]
	}
	return strings.TrimSpace(s)
}

// isRetryableError determines whether the error is transient and worth retrying.
func isRetryableError(err error) bool {
	if err == nil {
		return false
	}
	// Codex transient failures (429/5xx, codeless response.failed) — classified
	// by karma so we don't rely on string matching.
	if ai.IsCodexRetryable(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	retryablePatterns := []string{
		"429",
		"500",
		"502",
		"503",
		"504",
		"connection",
		"timeout",
		"input item id",
		"does not belong",
		"rate limit",
		"overloaded",
		"server error",
		"eof",
		"broken pipe",
		"quota",
		"capacity",
		"too many requests",
		"resource exhausted",
	}
	for _, p := range retryablePatterns {
		if strings.Contains(msg, p) {
			return true
		}
	}
	return false
}

// isProxyErrorResponse detects when the proxy returns an error message
// as valid response content instead of an HTTP error code.
func isProxyErrorResponse(lower string) bool {
	errorPatterns := []string{
		"quota exceeded",
		"rate limit",
		"too many requests",
		"service unavailable",
		"internal server error",
		"capacity exceeded",
		"overloaded",
	}
	for _, p := range errorPatterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

func truncateLog(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// isStaleIDError checks for the specific Anthropic stale tool call ID error.
func isStaleIDError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "input item id") || strings.Contains(msg, "does not belong")
}

// chatWithRetry wraps ChatCompletionManaged with exponential backoff retry logic.
// completeManaged runs one completion, on the path that honours tools.
//
// karma's Bedrock tool loop lives only on its streaming path; the plain
// completion sends Bedrock no tools at all. Measured: a call brain on Bedrock
// with a memory lookup, a hang-up and a hand-off available answered "I don't
// have access to a lookup tool" — every tool silently gone. So Bedrock streams,
// with the chunks discarded, which returns the same final response and runs
// the tool loop on the way.
func completeManaged(ctx context.Context, kai *ai.KarmaAI, history *models.AIChatHistory, gate *streamGate) (*models.AIChatResponse, error) {
	if kai.Model.GetModelProvider() == ai.Bedrock {
		var said strings.Builder
		resp, err := kai.ChatCompletionStreamManaged(history, func(c models.StreamedResponse) error {
			// karma takes no context; failing the next chunk is how a cancelled turn stops generating.
			if err := ctx.Err(); err != nil {
				return err
			}
			said.WriteString(c.AIResponse)
			gate.write(c.AIResponse)
			return nil
		})
		if err == nil && resp != nil {
			resp.AIResponse = withEarlierPasses(said.String(), resp.AIResponse)
		}
		return resp, err
	}
	return kai.ChatCompletionManaged(history)
}

// streamGate forwards a turn's text deltas to its sink. Once an attempt has
// streamed text and then failed, later attempts stay silent: a retry restarts
// the reply and would be spoken over the part already said.
type streamGate struct {
	fn      func(string)
	emitted bool
	muted   bool
}

func newStreamGate(fn func(string)) *streamGate {
	if fn == nil {
		return nil
	}
	return &streamGate{fn: fn}
}

func (g *streamGate) write(text string) {
	if g == nil || g.muted || text == "" {
		return
	}
	g.emitted = true
	g.fn(text)
}

func (g *streamGate) attemptFailed() {
	if g != nil && g.emitted {
		g.muted = true
	}
}

// SetTurnStream sends this session's assistant text to fn as it streams, for
// the turns that follow; nil turns it off. Bedrock and a direct Anthropic
// session stream.
func (s *Session) SetTurnStream(fn func(string)) {
	s.streamMu.Lock()
	s.onText = fn
	s.streamMu.Unlock()
}

func (s *Session) turnStream() func(string) {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	return s.onText
}

// withEarlierPasses keeps what the model said before its tool calls; karma returns only the last pass.
func withEarlierPasses(streamed, final string) string {
	if !strings.HasSuffix(streamed, final) || len(streamed) == len(final) {
		return final
	}
	earlier := strings.TrimSpace(streamed[:len(streamed)-len(final)])
	if earlier == "" {
		return final
	}
	if strings.TrimSpace(final) == "" {
		return earlier
	}
	return earlier + " " + strings.TrimSpace(final)
}

// chatWithRetry retries a completion that failed or came back empty. acted,
// when set, says whether the attempt ran any tools: see the empty-response case.
func chatWithRetry(ctx context.Context, kai engine, history *models.AIChatHistory, maxRetries int, rec *callRecorder, gate *streamGate) (*models.AIChatResponse, error) {
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			if rec.spent() {
				return nil, fmt.Errorf("not tried again, because its tools have already run: %w", lastErr)
			}
			backoff := time.Duration(1<<uint(attempt-1)) * time.Second // 1s, 2s, 4s
			log.Printf("[karmahelper] retry %d/%d after %v (last error: %v)", attempt, maxRetries, backoff, lastErr)

			select {
			case <-ctx.Done():
				return nil, fmt.Errorf("context cancelled during retry: %w", ctx.Err())
			case <-time.After(backoff):
			}
		}

		resp, err := kai.complete(ctx, history, gate)
		if err == nil && resp == nil {
			err = fmt.Errorf("model returned no response")
		}
		if err == nil {
			cleaned := strings.TrimSpace(CleanContent(resp.AIResponse))
			// Check for empty response
			// A model that acted and then had nothing to add has answered.
			// Empty text is suspicious only when nothing happened — a call
			// ended with a hang-up and no parting words was retried five
			// times across three models, 52 seconds, and every retry ran the
			// turn's tools again, so a hand-off would have been handed off
			// five times.
			if resp != nil && cleaned == "" && rec.acted() {
				return resp, nil
			}
			if resp != nil && cleaned == "" {
				log.Printf("[karmahelper] WARNING: model returned empty response (input_tokens=%d, output_tokens=%d, history_len=%d)",
					resp.InputTokens, resp.OutputTokens, len(history.Messages))
				lastErr = fmt.Errorf("empty response from model (possible quota/rate issue)")
				gate.attemptFailed()
				continue
			}
			// Check for proxy error messages returned as content
			lower := strings.ToLower(cleaned)
			if isProxyErrorResponse(lower) {
				log.Printf("[karmahelper] WARNING: proxy returned error as content: %s", truncateLog(cleaned, 100))
				lastErr = fmt.Errorf("proxy error in response: %s", truncateLog(cleaned, 100))
				gate.attemptFailed()
				continue
			}
			return resp, nil
		}
		lastErr = err
		gate.attemptFailed()
		log.Printf("[karmahelper] attempt %d failed: %v", attempt, err)

		// On stale ID error, aggressively strip all tool-related messages
		if isStaleIDError(err) {
			log.Printf("[karmahelper] stale tool call ID error, stripping tool messages from history")
			sanitizeHistory(history)
		}

		if !isRetryableError(err) {
			return nil, fmt.Errorf("non-retryable error: %w", err)
		}
	}

	return nil, fmt.Errorf("exhausted %d retries: %w", maxRetries, lastErr)
}

// karmaEngine answers through karma's client for the session's provider.
type karmaEngine struct{ kai *ai.KarmaAI }

func (e karmaEngine) complete(ctx context.Context, history *models.AIChatHistory, gate *streamGate) (*models.AIChatResponse, error) {
	return completeManaged(ctx, e.kai, history, gate)
}

// buildEngine is what answers a session's turns with these tools.
func buildEngine(cfg SessionConfig, agentTools []tools.Tool, rec *callRecorder, actor func() string) engine {
	if direct(cfg) {
		return newAnthropicEngine(cfg, agentTools, rec, actor)
	}
	return karmaEngine{buildKarmaAI(cfg, agentTools, rec, actor)}
}

// buildKarmaAI creates a new KarmaAI instance from a session config and tools.
func buildKarmaAI(cfg SessionConfig, agentTools []tools.Tool, rec *callRecorder, actor func() string) *ai.KarmaAI {
	provider := resolveProvider(cfg.Provider)
	model := resolveModel(cfg.Model)

	options := []ai.Option{
		ai.WithSystemMessage(cfg.SystemPrompt),
		ai.WithMaxTokens(reasoningTokenFloor(cfg.Model, cfg.MaxTokens)),
	}

	// Temperature or top_p, never both. Bedrock rejects a request carrying both
	// with "cannot both be specified for this model", and karma sets BOTH by
	// default (temperature 1, top_p 0.9) whether or not anyone asked — so every
	// call 400s the moment the transport is Bedrock rather than a permissive
	// proxy.
	//
	// top_p is suppressed unconditionally, not just when a temperature is
	// configured: a session that sets no temperature still inherits karma's
	// default of 1, so leaving top_p alone there sends both anyway. That is
	// exactly how the memory sub-agent kept failing after the main agent was
	// fixed — it never set a temperature, so the guard never fired.
	//
	// Reasoning models reject a non-default temperature outright rather than
	// ignoring it — confirmed against Azure's gpt-5 deployment: "'temperature'
	// does not support 0.7 with this model. Only the default (1) value is
	// supported." A config carrying a tuned temperature for Claude must not
	// 400 every call the moment the model is swapped.
	//
	// Which models those are is asked ONCE, here and in the token floor. The
	// two used to be written separately and had already drifted: this test
	// knew about gpt-5 and "thinking" but not o1 or o3, so an o-series model
	// would have been sent a temperature and 400d on every call, while the
	// floor beside it correctly treated the same model as reasoning.
	if !isReasoningModel(cfg.Model) {
		options = append(options, ai.WithTopP(0))
		if cfg.Temperature > 0 {
			options = append(options, ai.WithTemperature(cfg.Temperature))
		}
	}

	// karma sends a default top_k, which only Anthropic models accept on Bedrock.
	if !strings.Contains(strings.ToLower(cfg.Model), "anthropic") {
		options = append(options, ai.WithTopK(0))
	}

	if provider == ai.Bedrock {
		if cfg.BedrockAPIKey != "" {
			options = append(options, ai.WithBedrockAPIKey(cfg.BedrockAPIKey))
		}
		if cfg.BedrockRegion != "" {
			options = append(options, ai.WithBedrockRegion(cfg.BedrockRegion))
		}
	}

	if len(agentTools) > 0 {
		options = append(options, ai.WithToolsEnabled())
		passes := cfg.MaxToolPasses
		if passes <= 0 {
			passes = 8
		}
		options = append(options, ai.WithMaxToolPasses(passes))

		for _, t := range agentTools {
			goTool := karmaxToolToGoFunctionTool(t, rec, actor)
			options = append(options, ai.AddGoFunctionTool(goTool))
		}
	}

	return ai.NewKarmaAI(model, provider, options...)
}

func karmaxToolToGoFunctionTool(t tools.Tool, rec *callRecorder, actor func() string) ai.GoFunctionTool {
	manifest := t.Manifest()

	var params map[string]any
	json.Unmarshal(manifest.Parameters, &params)

	fp := ai.NewFuncParams()

	if props, ok := params["properties"].(map[string]any); ok {
		for name, prop := range props {
			if propMap, ok := prop.(map[string]any); ok {
				propType, _ := propMap["type"].(string)
				desc, _ := propMap["description"].(string)
				if desc == "" {
					desc = name
				}

				switch propType {
				case "string":
					fp.SetString(name, desc)
				case "integer", "number":
					fp.SetNumber(name, desc)
				case "boolean":
					fp.SetBool(name, desc)
				case "array":
					fp.SetArray(name, desc, "string")
				case "object":
					fp.SetString(name, desc+" (JSON object)")
				default:
					fp.SetString(name, desc)
				}
			}
		}
	}

	if required, ok := params["required"].([]any); ok {
		reqStrs := make([]string, 0, len(required))
		for _, r := range required {
			if s, ok := r.(string); ok {
				reqStrs = append(reqStrs, s)
			}
		}
		if len(reqStrs) > 0 {
			fp.SetRequired(reqStrs...)
		}
	}

	// Sanitize tool name: Anthropic requires ^[a-zA-Z0-9_-]{1,128}$
	sanitizedName := tools.CanonicalName(manifest.Name)

	return ai.NewGoFunctionTool(
		sanitizedName,
		manifest.Description,
		fp,
		func(ctx context.Context, args ai.FuncParams) (string, error) {
			input := make(map[string]any)
			for k, v := range args {
				if k != "__history" {
					input[k] = v
				}
			}
			return execTool(ctx, t, input, rec, actor)
		},
	)
}

// execTool runs one tool for the model and returns what to tell it. Every
// engine's tool calls come through here, so a call is recorded, and acts as
// the turn's actor, whichever engine made it.
func execTool(ctx context.Context, t tools.Tool, input map[string]any, rec *callRecorder, actor func() string) (string, error) {
	manifest := t.Manifest()
	// An engine may hand over a context that is not the caller's (karma's
	// descends from context.Background()), so put back what a tool needs to
	// know of the turn.
	ctx = rec.sourced(ctx)
	if actor != nil && connectorkit.ActorFrom(ctx) == "" {
		if who := actor(); who != "" {
			ctx = connectorkit.WithActor(ctx, who)
		}
	}
	// Scope first, then lease: a tool outside the reader's scope is refused
	// whoever holds the turn, and a turn that lost its lease runs nothing.
	var result tools.ToolResult
	var err error
	refused := true
	if why := toolscope.RefuseTool(ctx, manifest, input); why != "" {
		result = tools.ErrorResult(fmt.Errorf("%s: %s", manifest.Name, why))
	} else if err = rec.refuses(t); err == nil {
		refused = false
		rec.arounds().run(t, func() { result, err = tools.Run(ctx, t, input) })
	}
	// Recorded here because this is the only point that sees the call:
	// karma runs the tool itself and its final response says nothing
	// about what ran. Recorded on failure too — "it tried and the tool
	// refused" is a different turn from "it did nothing".
	if rec != nil {
		rec.add(ToolCallRecord{
			Name:    manifest.Name,
			Input:   input,
			Result:  result,
			Error:   err,
			said:    err == nil && !result.IsError && sends(t),
			refused: refused,
		})
	}
	if err != nil {
		return "", err
	}
	if result.IsError {
		// A failing tool may still return the thing that makes the next
		// attempt work — the candidates behind "which Dev did you mean",
		// the field that was missing. Dropping Output on the error path
		// handed the model a dead end and kept the way out in a struct
		// nobody read.
		if result.Output != nil {
			if details, mErr := json.Marshal(result.Output); mErr == nil {
				return fmt.Sprintf("Error: %s\n%s", result.Error, capToolOutput(string(details))), nil
			}
		}
		return fmt.Sprintf("Error: %s", result.Error), nil
	}

	output, err := json.Marshal(result.Output)
	if err == nil {
		output = []byte(capToolOutput(string(output)))
	}
	if err != nil {
		return fmt.Sprintf("%v", result.Output), nil
	}
	return string(output), nil
}

func resolveProvider(name string) ai.Provider {
	switch name {
	case "openai":
		return ai.OpenAI
	case "anthropic":
		return ai.Anthropic
	case "codex":
		return ai.Codex
	case "groq":
		return ai.Groq
	case "google":
		return ai.Google
	case "xai":
		return ai.XAI
	case "fireworks":
		return ai.FireworksAI
	case "openrouter":
		return ai.OpenRouter
	case "bedrock":
		return ai.Bedrock
	default:
		return ai.OpenAI
	}
}

// ResolveModel maps a configured model name to its ai.BaseModel. Unknown names
// pass through unchanged, so a custom proxy's model ID survives intact.
func ResolveModel(name string) ai.BaseModel { return resolveModel(name) }

func resolveModel(name string) ai.BaseModel {
	switch name {
	case "gpt-4o":
		return ai.GPT4o
	case "gpt-4o-mini":
		return ai.GPT4oMini
	case "gpt-5":
		return ai.GPT5
	case "gpt-5-mini":
		return ai.GPT5Mini
	case "claude-4-sonnet", "claude-sonnet":
		return ai.Claude4Sonnet
	case "claude-4-opus", "claude-opus":
		return ai.Claude4Opus
	case "claude-3-5-sonnet":
		return ai.Claude35Sonnet
	case "claude-3-7-sonnet":
		return ai.Claude37Sonnet
	case "gemini-2.5-flash":
		return ai.Gemini25Flash
	case "gemini-2.5-pro":
		return ai.Gemini25Pro
	case "gemini-2.0-flash":
		return ai.Gemini20Flash
	case "gemini-3.1-flash-lite", "gemini-3-flash-preview":
		return ai.Gemini3FlashPreview
	case "gemini-3.1-pro-high", "gemini-3-pro-preview":
		return ai.Gemini3ProPreview
	case "grok-4":
		return ai.Grok4
	case "grok-3":
		return ai.Grok3
	case "llama-3.3-70b":
		return ai.Llama33_70B
	case "claude-opus-4-6-thinking":
		return ai.BaseModel("claude-opus-4-6-thinking")
	case "claude-opus-4.6", "claude-opus-4-6":
		return ai.BaseModel("claude-opus-4.6")
	case "claude-opus-4.7", "claude-opus-4-7":
		return ai.BaseModel("claude-opus-4.7")
	case "claude-sonnet-4.6", "claude-sonnet-4-6":
		return ai.BaseModel("claude-sonnet-4.6")
	case "deepseek-3.2", "deepseek-v3.2":
		return ai.BaseModel("deepseek-3.2")
	default:
		// Pass unknown model names as raw strings — allows custom proxy model IDs
		return ai.BaseModel(name)
	}
}

// maxToolOutputChars bounds what one tool result contributes to the
// conversation.
//
// A tool result is not paid for once. It joins the history and is re-sent with
// every following turn until compaction drops it — and compaction keeps the
// most recent fourteen messages, so a single large read is bought fifteen
// times. Measured on the live agent: turns carrying tool output pushed the
// per-call context from 13k to 158k tokens, and the tools.load round-trip then
// bought that context a second time within the same turn. Roughly 8k
// characters is a couple of thousand tokens: enough to answer from, small
// enough that carrying it is not the largest line in the bill.
const maxToolOutputChars = 8000

// capToolOutput trims an oversized tool result and says so, so the model reads
// a truncation rather than inferring the data simply ended.
func capToolOutput(s string) string {
	if len(s) <= maxToolOutputChars {
		return s
	}
	return s[:maxToolOutputChars] + fmt.Sprintf(
		"\n…[truncated: %d more characters. This result was too large to carry in the "+
			"conversation. Narrow the query, or ask for the specific field you need.]", len(s)-maxToolOutputChars)
}

// turnToolSet is the tools one turn may use: the session's own, plus anything
// lent, minus anything withheld. A lent tool is subject to the withhold too —
// otherwise a caller could hand back the very capability it just removed.
func turnToolSet(base, extra []tools.Tool, withhold map[string]bool) []tools.Tool {
	out := make([]tools.Tool, 0, len(base)+len(extra))
	for _, t := range append(append([]tools.Tool{}, base...), extra...) {
		if withhold[tools.CanonicalName(t.Manifest().Name)] {
			continue
		}
		out = append(out, t)
	}
	return out
}

// reasoningTokenFloor raises a max-tokens cap that a reasoning model would
// spend entirely on thinking.
//
// On the gpt-5 family the reasoning counts against the completion budget, so a
// cap sized for the visible answer can be exhausted before a single character
// is emitted. The result is not an error but an EMPTY completion, which the
// retry logic reads as "possible quota/rate issue" and retries into the same
// wall: the memory-review loop failed 204 times in a row this way, on a judge
// sized at 400 tokens for a one-line verdict. Every session that kept working
// happened to be sized at 1200 or more.
//
// A cap is a ceiling, not a spend — raising it costs nothing on calls that stay
// small, and is the difference between an answer and silence on the ones that
// do not.
func reasoningTokenFloor(model string, want int) int {
	// 6000, not 2000. The first floor was set from one failing judge and it was
	// not enough: the log then filled with "empty response (output_tokens=2000)"
	// every 45 minutes for hours — the cap exhausted to the token by reasoning,
	// with nothing left for the answer. An exact-cap spend with empty text is
	// the signature; a ceiling costs nothing when the model stays under it.
	const floor = 6000
	if want >= floor || !isReasoningModel(model) {
		return want
	}
	return floor
}

// isReasoningModel reports models that bill their own thinking to the
// completion budget.
func isReasoningModel(model string) bool {
	m := strings.ToLower(model)
	return strings.Contains(m, "gpt-5") || strings.Contains(m, "thinking") ||
		strings.HasPrefix(m, "o1") || strings.HasPrefix(m, "o3")
}
