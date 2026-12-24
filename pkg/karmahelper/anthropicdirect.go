package karmahelper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karma/models"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/tools"
	anthropic "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// engine runs one completion over a history: the model's passes, its tool
// calls, and the text as it streams.
type engine interface {
	complete(ctx context.Context, history *models.AIChatHistory, gate *streamGate) (*models.AIChatResponse, error)
}

// direct reports whether a session talks to the Anthropic API itself, with
// its own key, rather than through karma's client.
//
// karma's Anthropic client reads one process-wide ANTHROPIC_API_KEY, and this
// process starts Claude Code sessions as children: a key in its environment
// would move every one of them from the operator's subscription to the API's
// bill. A key scoped to the session never reaches the environment. The direct
// path also streams with the caller's context, which karma's does not take.
func direct(cfg SessionConfig) bool {
	return cfg.Provider == "anthropic" && strings.TrimSpace(cfg.AnthropicAPIKey) != ""
}

// anthropicEngine is a session's own Anthropic client.
type anthropicEngine struct {
	client    anthropic.Client
	model     string
	system    string
	maxTokens int64
	passes    int
	tools     []anthropic.ToolUnionParam
	byName    map[string]tools.Tool
	rec       *callRecorder
	actor     func() string

	whole bool // a reply cut at the output cap is an error

	mu         sync.Mutex
	noThinking bool // ask for no thinking, until the model refuses the setting
	adaptive   bool // ask for adaptive thinking, until the model refuses the setting
}

// directClients keeps one client, and so one warm connection, per key and
// workspace: a phone call's turns are seconds apart and its sessions minutes,
// and a fresh TLS handshake on each is a pause the caller hears.
var (
	directMu      sync.Mutex
	directClients = map[string]anthropic.Client{}
)

func directClient(cfg SessionConfig) anthropic.Client {
	id := cfg.AnthropicAPIKey + "\x00" + cfg.AnthropicWorkspace + "\x00" + cfg.AnthropicBaseURL
	directMu.Lock()
	defer directMu.Unlock()
	if c, ok := directClients[id]; ok {
		return c
	}
	opts := []option.RequestOption{
		// Nothing from the environment: this process's ANTHROPIC_BASE_URL and
		// credentials belong to other engines (a local gateway, once), and a
		// session with its own key must reach the API that key is for.
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(strings.TrimSpace(cfg.AnthropicAPIKey)),
		// The session owns retries and fallbacks, on its own budget: a retry
		// hidden in here is a silence the session cannot shorten.
		option.WithMaxRetries(0),
	}
	if ws := strings.TrimSpace(cfg.AnthropicWorkspace); ws != "" {
		// A key not scoped to one workspace must say which it spends from.
		opts = append(opts, option.WithHeader("anthropic-workspace-id", ws))
	}
	if u := strings.TrimSpace(cfg.AnthropicBaseURL); u != "" {
		opts = append(opts, option.WithBaseURL(u))
	}
	c := anthropic.NewClient(opts...)
	directClients[id] = c
	return c
}

func newAnthropicEngine(cfg SessionConfig, agentTools []tools.Tool, rec *callRecorder, actor func() string) *anthropicEngine {
	e := &anthropicEngine{
		client: directClient(cfg), model: cfg.Model, system: cfg.SystemPrompt,
		maxTokens: int64(cfg.MaxTokens), passes: cfg.MaxToolPasses,
		byName: map[string]tools.Tool{}, rec: rec, actor: actor,
		noThinking: cfg.Thinking == ThinkingOff && !mustThink(cfg.Model),
		adaptive:   cfg.Thinking == ThinkingAdaptive, whole: cfg.Whole,
	}
	if e.maxTokens <= 0 {
		e.maxTokens = 4096
	}
	if e.passes <= 0 {
		e.passes = 8
	}
	for _, t := range agentTools {
		m := t.Manifest()
		name := tools.CanonicalName(m.Name)
		var schema struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}
		_ = json.Unmarshal(m.Parameters, &schema)
		if schema.Properties == nil {
			schema.Properties = map[string]any{}
		}
		e.byName[name] = t
		e.tools = append(e.tools, anthropic.ToolUnionParam{OfTool: &anthropic.ToolParam{
			Name:        name,
			Description: anthropic.String(m.Description),
			InputSchema: anthropic.ToolInputSchemaParam{Properties: schema.Properties, Required: schema.Required},
		}})
	}
	return e
}

// params is the request every pass of a turn shares: the system prompt and
// the tools, cached, and the turn's own context after them, where changing it
// costs nothing that was cached.
func (e *anthropicEngine) params(turnContext string) anthropic.MessageNewParams {
	p := anthropic.MessageNewParams{Model: anthropic.Model(e.model), MaxTokens: e.maxTokens, Tools: e.tools}
	if strings.TrimSpace(e.system) != "" {
		p.System = append(p.System, anthropic.TextBlockParam{Text: e.system, CacheControl: anthropic.NewCacheControlEphemeralParam()})
	}
	if c := strings.TrimSpace(turnContext); c != "" {
		p.System = append(p.System, anthropic.TextBlockParam{Text: c})
	}
	e.mu.Lock()
	off, adaptive := e.noThinking, e.adaptive
	e.mu.Unlock()
	switch {
	case off:
		p.Thinking = anthropic.ThinkingConfigParamUnion{OfDisabled: &anthropic.ThinkingConfigDisabledParam{}}
	case adaptive:
		p.Thinking = anthropic.ThinkingConfigParamUnion{OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{}}
	}
	return p
}

// thinkingRefused reports a model that will not run with thinking off. Which
// models those are changes with every release; the API's own answer is the
// one list that is never out of date.
func thinkingRefused(err error) bool {
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 400 {
		return false
	}
	return strings.Contains(strings.ToLower(apiErr.Error()), "thinking")
}

// thinkers are the models that have refused to run without thinking. A
// session's engines are rebuilt for a turn's own tools and for a fallback,
// and each would otherwise pay the refused request again.
var thinkers sync.Map

func mustThink(model string) bool {
	_, ok := thinkers.Load(model)
	return ok
}

// thinks records that this engine's model refused its thinking setting: one
// that will not run with thinking off, or will not take adaptive thinking.
func (e *anthropicEngine) thinks() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.adaptive {
		e.adaptive = false
		return
	}
	thinkers.Store(e.model, true)
	e.noThinking = false
}

// conversation renders a history as the API's alternating turns. The history
// is plain text — tool calls of earlier turns are already folded into it — so
// neighbours of one role are joined, and a history that opens with the
// assistant (a call's greeting) gets the turn that preceded it.
func conversation(history *models.AIChatHistory) []anthropic.MessageParam {
	type turn struct {
		role models.AIRoles
		text []string
	}
	var turns []turn
	for _, m := range history.Messages {
		text := strings.TrimSpace(m.Message)
		if text == "" {
			continue
		}
		role := models.User
		if m.Role == models.Assistant || m.Role == models.Tool {
			role = models.Assistant
		}
		if n := len(turns); n > 0 && turns[n-1].role == role {
			turns[n-1].text = append(turns[n-1].text, text)
			continue
		}
		turns = append(turns, turn{role: role, text: []string{text}})
	}
	var out []anthropic.MessageParam
	if len(turns) > 0 && turns[0].role == models.Assistant {
		out = append(out, anthropic.NewUserMessage(anthropic.NewTextBlock("(the conversation begins)")))
	}
	for _, t := range turns {
		block := anthropic.NewTextBlock(strings.Join(t.text, "\n\n"))
		if t.role == models.Assistant {
			out = append(out, anthropic.NewAssistantMessage(block))
		} else {
			out = append(out, anthropic.NewUserMessage(block))
		}
	}
	return out
}

func (e *anthropicEngine) complete(ctx context.Context, history *models.AIChatHistory, gate *streamGate) (*models.AIChatResponse, error) {
	if history == nil {
		return nil, errors.New("history is nil")
	}
	start := time.Now()
	messages := conversation(history)
	if len(messages) == 0 {
		return nil, errors.New("anthropic: nothing to answer")
	}
	resp := &models.AIChatResponse{}
	var said []string    // each pass's text, in order
	var learned []string // what the tools returned, for the turns after this one
	for pass := 1; ; pass++ {
		p := e.params(history.Context)
		p.Messages = messages
		// The last pass has the tools in view and may not call them: it has
		// to answer from what it already has, so running out of passes is a
		// reply, not an error.
		last := pass >= e.passes && len(e.tools) > 0
		if last {
			p.ToolChoice = anthropic.ToolChoiceUnionParam{OfNone: &anthropic.ToolChoiceNoneParam{}}
		}
		msg, err := e.stream(ctx, p, gate, len(said) > 0)
		if err != nil && thinkingRefused(err) {
			e.thinks()
			p.Thinking = anthropic.ThinkingConfigParamUnion{}
			msg, err = e.stream(ctx, p, gate, len(said) > 0)
		}
		if err != nil {
			return nil, fmt.Errorf("anthropic: %w", err)
		}
		// Fresh input only: what was read from or written to the cache is
		// counted, and priced, on its own.
		resp.InputTokens += int(msg.Usage.InputTokens)
		resp.OutputTokens += int(msg.Usage.OutputTokens)
		resp.CacheReadTokens += int(msg.Usage.CacheReadInputTokens)
		resp.CacheWriteTokens += int(msg.Usage.CacheCreationInputTokens)

		var text strings.Builder
		var calls []anthropic.ToolUseBlock
		for _, block := range msg.Content {
			switch b := block.AsAny().(type) {
			case anthropic.TextBlock:
				text.WriteString(b.Text)
			case anthropic.ToolUseBlock:
				calls = append(calls, b)
			}
		}
		if t := strings.TrimSpace(text.String()); t != "" {
			said = append(said, t)
		}
		if msg.StopReason == anthropic.StopReasonRefusal {
			return nil, fmt.Errorf("anthropic: the model declined to answer (%s)", msg.StopDetails.Category)
		}
		if e.whole && msg.StopReason == anthropic.StopReasonMaxTokens {
			return nil, fmt.Errorf("anthropic: %w", ErrCutOff)
		}
		if msg.StopReason != anthropic.StopReasonToolUse || len(calls) == 0 || last {
			break
		}
		messages = append(messages, msg.ToParam())
		results := make([]anthropic.ContentBlockParamUnion, 0, len(calls))
		for _, c := range calls {
			out, failed := e.call(ctx, c)
			results = append(results, anthropic.NewToolResultBlock(c.ID, out, failed))
			learned = append(learned, c.Name+": "+truncateLog(out, 600))
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		messages = append(messages, anthropic.NewUserMessage(results...))
	}
	resp.AIResponse = strings.Join(said, " ")
	resp.Tokens = resp.InputTokens + resp.OutputTokens
	resp.TimeTaken = int(time.Since(start).Milliseconds())
	// A turn that ran tools is filed here: the session files only the turns
	// that did not. What the tools returned is kept beside the reply, or the
	// next turn would look the same thing up again.
	if len(learned) > 0 {
		for _, l := range learned {
			history.Messages = append(history.Messages, models.AIMessage{Role: models.Assistant, Message: "[Tool Result] " + l})
		}
		if resp.AIResponse != "" {
			history.Messages = append(history.Messages, models.AIMessage{Role: models.Assistant, Message: resp.AIResponse})
		}
	}
	return resp, nil
}

// stream runs one pass, handing its text on as it arrives. After an earlier
// pass that spoke, its first words are set apart: the listener is a
// text-to-speech voice, and "One moment.Thursday" is one word to it.
func (e *anthropicEngine) stream(ctx context.Context, p anthropic.MessageNewParams, gate *streamGate, after bool) (*anthropic.Message, error) {
	s := e.client.Messages.NewStreaming(ctx, p)
	defer s.Close()
	msg := anthropic.Message{}
	for s.Next() {
		ev := s.Current()
		if err := msg.Accumulate(ev); err != nil {
			return nil, err
		}
		if d, ok := ev.AsAny().(anthropic.ContentBlockDeltaEvent); ok {
			if t, ok := d.Delta.AsAny().(anthropic.TextDelta); ok && t.Text != "" {
				if after {
					gate.write(" ")
					after = false
				}
				gate.write(t.Text)
			}
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	return &msg, nil
}

// call runs one tool the model asked for and returns what to tell it.
func (e *anthropicEngine) call(ctx context.Context, c anthropic.ToolUseBlock) (out string, failed bool) {
	t, ok := e.byName[c.Name]
	if !ok {
		return "Error: there is no tool named " + c.Name, true
	}
	input := map[string]any{}
	if raw := strings.TrimSpace(c.JSON.Input.Raw()); raw != "" {
		if err := json.Unmarshal([]byte(raw), &input); err != nil {
			return "Error: the tool's input was not a JSON object: " + err.Error(), true
		}
	}
	out, err := execTool(ctx, t, input, e.rec, e.actor)
	if err != nil {
		return "Error: " + err.Error(), true
	}
	return out, strings.HasPrefix(out, "Error: ")
}

// warm opens the connection and writes the prompt cache before anyone is
// waiting: a request that generates nothing.
func (e *anthropicEngine) warm(ctx context.Context) error {
	p := e.params("")
	p.MaxTokens = 0
	p.Messages = []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("(the conversation begins)"))}
	_, err := e.client.Messages.New(ctx, p)
	if err != nil && thinkingRefused(err) {
		e.thinks()
		p.Thinking = anthropic.ThinkingConfigParamUnion{}
		_, err = e.client.Messages.New(ctx, p)
	}
	return err
}

// AskDirect is one question put to the Anthropic API on the caller's own key:
// no session, no history, no tools, and the reply exactly as the model wrote
// it. A session's replies pass filters meant for conversation (a persona
// check, a proxy-error check, stripped tags); a reply that is data about
// somebody's chats can match any of them by quoting what was said.
//
// Only a failure of the call itself is retried, with the session's backoff.
func AskDirect(ctx context.Context, cfg SessionConfig, prompt string) (string, error) {
	reach := circle.Whole
	if cfg.Cut {
		reach = circle.Cut
	}
	if err := circle.Allow(ctx, "model "+cfg.Kind, reach); err != nil {
		return "", err
	}
	if !direct(cfg) {
		return "", errors.New("anthropic: a direct call needs the anthropic provider and a key of its own")
	}
	if strings.TrimSpace(prompt) == "" {
		return "", errors.New("anthropic: nothing to answer")
	}
	e := newAnthropicEngine(cfg, nil, nil, nil)
	var last error
	for attempt := 0; attempt <= max(cfg.MaxRetries, 0); attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Duration(1<<uint(attempt-1)) * time.Second):
			}
		}
		history := &models.AIChatHistory{Messages: []models.AIMessage{{Role: models.User, Message: prompt}}}
		resp, err := e.complete(ctx, history, nil)
		if err == nil {
			reportCall(ctx, cfg.Provider, nil)
			// Paid for whatever comes of the reply.
			reportUsage(cfg, cfg.Provider, cfg.Model, TokenInfo{InputTokens: resp.InputTokens, OutputTokens: resp.OutputTokens,
				CacheReadTokens: resp.CacheReadTokens, CacheWriteTokens: resp.CacheWriteTokens})
			return resp.AIResponse, nil
		}
		last = err
		if ctx.Err() != nil || errors.Is(err, ErrCutOff) || !isRetryableError(err) {
			break
		}
	}
	reportCall(ctx, cfg.Provider, last)
	return "", last
}
