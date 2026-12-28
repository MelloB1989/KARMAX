package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/MelloB1989/karma/models"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// MainModelSession holds the persistent main model session that processes
// user messages, tracks token usage, and signals when compaction is needed.
type MainModelSession struct {
	cfg              MainModelConfig
	session          *karmahelper.Session
	history          models.AIChatHistory
	shown            *memory.Conversations
	totalTokens      int64
	store            *store.Store
	agentID          string
	provider         string
	model            string
	log              *zap.Logger
	mu               sync.Mutex
	compactThreshold int    // default 128000
	keepRecent       int    // default 20
	scrubbed         string // the store's mark when the history was read (Refresh)
}

// MainModelConfig configures how the main model session is created.
type MainModelConfig struct {
	Provider             string
	Model                string
	SystemPrompt         string
	Temperature          float32
	MaxTokens            int
	CompactionThreshold  int
	CompactionKeepRecent int
	FallbackModels       []karmahelper.FallbackModel
	// Scopes is how memory is told by who asks, now. With it on, only the
	// operator's turns share the conversation (apart). Nil is off.
	Scopes func() memory.Scoping
}

// NewMainModelSession creates a new MainModelSession, loading any persisted
// chat history from the store and resuming token tracking.
func NewMainModelSession(cfg MainModelConfig, agentTools []tools.Tool, s *store.Store, agentID string, log *zap.Logger) (*MainModelSession, error) {
	sess := karmahelper.NewSession(karmahelper.SessionConfig{
		Kind:           "main",
		SessionKey:     "main/" + agentID,
		Provider:       cfg.Provider,
		Model:          cfg.Model,
		SystemPrompt:   cfg.SystemPrompt,
		Temperature:    cfg.Temperature,
		MaxTokens:      cfg.MaxTokens,
		FallbackModels: cfg.FallbackModels,
		Once:           true,
	}, agentTools)

	mark, err := s.ChatScrubbed(agentID)
	if err != nil {
		return nil, fmt.Errorf("load chat history: %w", err)
	}
	history, err := loadHistory(s, agentID)
	if err != nil {
		return nil, err
	}
	sess.SetHistory(history)

	// Retrieve persisted token sum.
	totalTokens, err := s.GetChatTokenCount(agentID)
	if err != nil {
		log.Warn("failed to load token count, starting at zero", zap.Error(err))
		totalTokens = 0
	}

	compactThreshold := 128000
	if cfg.CompactionThreshold > 0 {
		compactThreshold = cfg.CompactionThreshold
	}
	keepRecent := 20
	if cfg.CompactionKeepRecent > 0 {
		keepRecent = cfg.CompactionKeepRecent
	}

	return &MainModelSession{
		cfg:              cfg,
		session:          sess,
		history:          history,
		totalTokens:      totalTokens,
		store:            s,
		agentID:          agentID,
		scrubbed:         mark,
		provider:         cfg.Provider,
		model:            cfg.Model,
		log:              log,
		compactThreshold: compactThreshold,
		keepRecent:       keepRecent,
		shown:            memory.NewConversations(s),
	}, nil
}

func loadHistory(s *store.Store, agentID string) (models.AIChatHistory, error) {
	// Load persisted chat history.
	stored, err := s.LoadChatHistory(agentID, 0)
	if err != nil {
		return models.AIChatHistory{}, fmt.Errorf("load chat history: %w", err)
	}

	var history models.AIChatHistory
	history.Messages = make([]models.AIMessage, 0, len(stored))
	for _, m := range stored {
		// Skip tool-role messages — they reference stale tool call IDs
		// from a previous API connection and cause "400 input item ID" errors.
		if m.Role == "tool" {
			continue
		}
		role := models.User
		switch m.Role {
		case "assistant":
			role = models.Assistant
		case "system":
			role = models.System
		}
		history.Messages = append(history.Messages, models.AIMessage{
			Role:    role,
			Message: karmahelper.CleanContent(m.Content),
			// Deliberately omit ToolCalls and ToolCallId to avoid
			// stale ID references from previous sessions.
		})
	}
	return history, nil
}

// Refresh reads the conversation again when a deletion has changed it since it
// was read, so the session does not go on with a deleted message. It returns
// the store's mark for what the session now holds.
func (m *MainModelSession) Refresh() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refresh()
	return m.scrubbed
}

func (m *MainModelSession) refresh() {
	mark, err := m.store.ChatScrubbed(m.agentID)
	if err != nil {
		m.log.Warn("could not ask whether a deletion changed the conversation", zap.Error(err))
		return
	}
	if mark == m.scrubbed {
		return
	}
	history, err := loadHistory(m.store, m.agentID)
	if err != nil {
		m.log.Error("could not read the conversation again after a deletion", zap.Error(err))
		return
	}
	m.session.SetHistory(history)
	m.history, m.scrubbed = history, mark
	if n, err := m.store.GetChatTokenCount(m.agentID); err == nil {
		m.totalTokens = n
	}
}

// ProcessMessage sends a user message to the main model, persists the
// exchange, and returns the assistant response. Token counts are estimated
// from message length (1 token ~ 4 chars) until we wire actual provider
// token counts through karmahelper.Session.
func (m *MainModelSession) ProcessMessage(ctx context.Context, userMessage string) (string, []karmahelper.ToolCallRecord, error) {
	return m.ProcessMessageWithTools(ctx, userMessage, nil)
}

// ProcessMessageWithTools is ProcessMessage with tools lent for this turn.
//
// Used by WASM workflows, which provide tools that belong only on the turns
// they caused. They are not registered anywhere and do not survive the call.
func (m *MainModelSession) ProcessMessageWithTools(ctx context.Context, userMessage string, lent []tools.Tool) (string, []karmahelper.ToolCallRecord, error) {
	return m.ProcessMessageWithheld(ctx, userMessage, lent, nil)
}

// ProcessMessageWithheld is ProcessMessageWithTools with named tools taken away
// for this turn, so an observation pass cannot send whatever it concludes.
func (m *MainModelSession) ProcessMessageWithheld(ctx context.Context, userMessage string, lent []tools.Tool, withhold map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.refresh() // before the context, which it clears
	userMessage, leave := m.apart(ctx, userMessage)
	if leave != nil {
		defer leave()
	}
	// Installed under the lock the whole turn holds, so no other
	// conversation's context can land between setting it and using it.
	if dyn, ok := turnContextFrom(ctx); ok && dyn != "" {
		m.session.SetContext(dyn)
	}

	ctx = memory.InTurn(ctx, memory.TurnFrom(ctx)) // again: its source may have been set since
	// A turn apart is no part of the shared conversation.
	if leave == nil {
		memory.TurnFrom(ctx).In(m.shown.Of(memory.APISession(m.agentID), "", len(m.session.GetHistory().Messages) > 0))
	}
	userMessage = karmahelper.CleanContent(userMessage)
	m.log.Info("calling main model",
		zap.Int("message_len", len(userMessage)),
		zap.Int("history_len", len(m.session.GetHistory().Messages)),
		zap.Int64("total_tokens_before", m.totalTokens),
		zap.Int("lent_tools", len(lent)),
	)

	response, toolCalls, tokens, err := m.session.ChatWithTurnTools(ctx, userMessage, lent, withhold)
	if err != nil {
		return "", toolCalls, fmt.Errorf("main model chat: %w", err)
	}
	response = karmahelper.CleanContent(response)

	m.log.Info("main model response received",
		zap.Int("response_len", len(response)),
		zap.Int("input_tokens", tokens.InputTokens),
		zap.Int("output_tokens", tokens.OutputTokens),
		zap.Int("total_tokens", tokens.TotalTokens),
		zap.Int("cache_read", tokens.CacheReadTokens),
		zap.Int("cache_write", tokens.CacheWriteTokens),
		zap.Int("tool_calls", len(toolCalls)),
	)

	// Usage is recorded by the package meter (karmahelper.OnUsage), which sees
	// every session rather than the handful that remembered to file.

	if strings.TrimSpace(response) == "" {
		m.log.Warn("main model returned empty response",
			zap.Int("input_tokens", tokens.InputTokens),
			zap.Int("output_tokens", tokens.OutputTokens),
			zap.Int("input_length", len(userMessage)),
		)
		return "", toolCalls, fmt.Errorf("main model returned empty response after retries and fallback")
	}

	if leave != nil {
		return response, toolCalls, nil // kept, it would be told to everybody
	}

	// Use actual token counts from the provider when available,
	// fall back to estimation (1 token ~ 4 chars) otherwise.
	userTokens := tokens.InputTokens
	if userTokens < 1 {
		userTokens = len(userMessage) / 4
		if userTokens < 1 {
			userTokens = 1
		}
	}
	assistantTokens := tokens.OutputTokens
	if assistantTokens < 1 {
		assistantTokens = 1
	}

	// Persist user message.
	if persistErr := m.store.AppendChatMessage(store.StoredChatMessage{
		ID:      uuid.New().String(),
		AgentID: m.agentID,
		Role:    "user",
		Content: userMessage,
		Tokens:  userTokens,
		TurnID:  comms.TurnOf(ctx),
		Places:  placesIn(ctx, userMessage),
	}); persistErr != nil {
		m.log.Error("failed to persist user message", zap.Error(persistErr))
	}

	// Persist assistant response, with what it did to produce it.
	if persistErr := m.store.AppendChatMessage(store.StoredChatMessage{
		ID:        uuid.New().String(),
		AgentID:   m.agentID,
		Role:      "assistant",
		Content:   response,
		Tokens:    assistantTokens,
		ToolCalls: encodeToolCalls(toolCalls),
		TurnID:    comms.TurnOf(ctx),
	}); persistErr != nil {
		m.log.Error("failed to persist assistant message", zap.Error(persistErr))
	}

	m.shown.Went(memory.APISession(m.agentID))
	m.totalTokens += int64(userTokens + assistantTokens)
	m.history = m.session.GetHistory()

	return response, toolCalls, nil
}

// Probe asks the model for one word, and leaves no trace of it in the
// conversation.
func (m *MainModelSession) Probe(ctx context.Context, prompt string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	before := m.session.GetHistory()
	before.Messages = append([]models.AIMessage(nil), before.Messages...)
	defer func() { m.session.SetHistory(before) }()
	said, _, _, err := m.session.Chat(ctx, prompt)
	return answered(said, err)
}

// maxStoredToolInput bounds one tool's recorded arguments. A file write or a
// long WhatsApp body would otherwise put the whole payload in the transcript
// twice — once as the call, once as whatever it produced.
const maxStoredToolInput = 600

// encodeToolCalls records what the turn actually ran.
//
// The column and the struct field have been here all along and nothing ever
// filled them, so the stored conversation showed replies with no trace of the
// work behind them: a turn that sent a message, wrote a file and armed a timer
// was indistinguishable from one that only talked. Reading it back, neither the
// operator nor the agent could tell what had already been done.
//
// Arguments are kept and results are not. What was attempted is what makes the
// transcript legible; results are large, often duplicated in the reply, and are
// the part that would make history expensive to carry.
func encodeToolCalls(calls []karmahelper.ToolCallRecord) string {
	if len(calls) == 0 {
		return ""
	}
	type storedCall struct {
		Name  string         `json:"name"`
		Input map[string]any `json:"input,omitempty"`
		Error string         `json:"error,omitempty"`
	}
	out := make([]storedCall, 0, len(calls))
	for _, c := range calls {
		sc := storedCall{Name: c.Name, Input: truncateToolInput(c.Input)}
		switch {
		case c.Error != nil:
			sc.Error = c.Error.Error()
		case c.Result.IsError:
			sc.Error = c.Result.Error
		}
		out = append(out, sc)
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		// Never worth failing a turn over: the reply is the load-bearing part.
		return ""
	}
	return string(encoded)
}

// truncateToolInput shortens long argument values, keeping the keys — which
// tool ran against which chat or path stays readable even when the body does not.
func truncateToolInput(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		s, ok := v.(string)
		if !ok {
			out[k] = v
			continue
		}
		if runes := []rune(s); len(runes) > maxStoredToolInput {
			s = string(runes[:maxStoredToolInput]) + "…"
		}
		out[k] = s
	}
	return out
}

// RunsOnClaudeCode reports whether this session's turns go to Claude Code
// rather than to a model API.
func (m *MainModelSession) RunsOnClaudeCode() bool { return karmahelper.IsClaudeCode(m.provider) }

// NeedsCompaction returns true when the accumulated token count has reached
// or exceeded the compaction threshold.
func (m *MainModelSession) NeedsCompaction() bool {
	return m.totalTokens >= int64(m.compactThreshold)
}

// GetHistory returns a pointer to the current in-memory chat history.
func (m *MainModelSession) GetHistory() *models.AIChatHistory {
	m.history = m.session.GetHistory()
	return &m.history
}

// SetHistory replaces the in-memory chat history (typically after compaction).
func (m *MainModelSession) SetHistory(h models.AIChatHistory) {
	m.history = h
	m.session.SetHistory(h)
	m.shown.Went(memory.APISession(m.agentID)) // a compaction writes every message anew
}

// ResetTokenCount zeroes the accumulated token count (typically after compaction).
func (m *MainModelSession) ResetTokenCount() {
	m.totalTokens = 0
}

// GetTotalTokens returns the current estimated token count.
func (m *MainModelSession) GetTotalTokens() int64 {
	return m.totalTokens
}

// GetKeepRecent returns the number of recent messages to preserve during compaction.
func (m *MainModelSession) GetKeepRecent() int {
	return m.keepRecent
}

// SetContext injects dynamic context into the session's history so the LLM
// receives it alongside the system prompt on the next call.
func (m *MainModelSession) SetContext(ctx string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.session.SetContext(ctx)
}

// ProcessMessageWithContext sets the dynamic context and sends the message
// without releasing the lock in between.
//
// Conversations run concurrently now, so a separate SetContext followed by
// ProcessMessage lets another conversation's context land in the gap — and the
// turn then runs with somebody else's chat history and profile pinned to it.
func (m *MainModelSession) ProcessMessageWithContext(ctx context.Context, dynamicContext, userMessage string) (string, []karmahelper.ToolCallRecord, error) {
	return m.ProcessMessageWithContextAndTools(ctx, dynamicContext, userMessage, nil)
}

// ProcessMessageWithContextAndTools is the full form: dynamic context and
// tools lent for this turn, both applied without releasing the lock between.
// SetTurnContext installs the per-turn context block before a call.
func (m *MainModelSession) SetTurnContext(dynamicContext string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if dynamicContext != "" {
		m.session.SetContext(dynamicContext)
	}
}

func (m *MainModelSession) ProcessMessageWithContextAndTools(ctx context.Context, dynamicContext, userMessage string, lent []tools.Tool) (string, []karmahelper.ToolCallRecord, error) {
	m.mu.Lock()
	if dynamicContext != "" {
		m.session.SetContext(dynamicContext)
	}
	m.mu.Unlock()
	return m.ProcessMessageWithTools(ctx, userMessage, lent)
}

// Bare is one call on the session's model with no history, no tools and the
// system prompt given, not the agent's: for a turn of somebody other than the
// operator, which may be told nothing of theirs. Nothing is kept.
func (m *MainModelSession) Bare(ctx context.Context, system, text string) (string, error) {
	if m.RunsOnClaudeCode() {
		// A Claude Code call is a process with its own shell and files.
		return "", errors.New("no call without a session: the API session runs on Claude Code")
	}
	sess := karmahelper.NewSession(karmahelper.SessionConfig{
		Kind: "circle", AgentID: m.agentID, Provider: m.cfg.Provider, Model: m.cfg.Model, SystemPrompt: system,
		Temperature: m.cfg.Temperature, MaxTokens: m.cfg.MaxTokens, FallbackModels: m.cfg.FallbackModels, MaxToolPasses: 1, Cut: true,
	}, nil)
	out, _, _, err := sess.Chat(ctx, text)
	return out, err
}
