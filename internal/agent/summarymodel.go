package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karma/models"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// SummaryModel compacts a main model's chat history by summarizing older
// messages into a single context block, preserving only the most recent
// messages verbatim.
type SummaryModel struct {
	session *karmahelper.Session
	log     *zap.Logger
}

// SummaryModelConfig configures the summary/compaction model.
type SummaryModelConfig struct {
	Provider       string
	Model          string
	FallbackModels []karmahelper.FallbackModel
}

const summaryModelSystemPrompt = `You are a conversation summarizer. Given a conversation history, produce a comprehensive summary that preserves all key information: decisions made, facts learned, user preferences, action items, project context, and any important details. The summary will replace the original conversation, so nothing important should be lost.`

// NewSummaryModel creates a summary model used to compact long chat histories.
func NewSummaryModel(cfg SummaryModelConfig, log *zap.Logger) *SummaryModel {
	sess := karmahelper.NewSession(karmahelper.SessionConfig{
		Kind:           "summary",
		SessionKey:     "summary",
		Provider:       cfg.Provider,
		Model:          cfg.Model,
		SystemPrompt:   summaryModelSystemPrompt,
		MaxTokens:      8192,
		FallbackModels: cfg.FallbackModels,
	}, nil)

	return &SummaryModel{
		session: sess,
		log:     log,
	}
}

// Compact summarizes the older portion of the chat history (everything
// except the last keepRecent messages), replaces the full history with:
//   - the original system message
//   - a context block containing the summary
//   - the keepRecent most recent messages
//
// The compacted history is also persisted to the store. mark is the one the
// history was read at (Refresh): a deletion since ends the compaction.
func (sm *SummaryModel) Compact(ctx context.Context, history *models.AIChatHistory, mark string, keepRecent int, s *store.Store, agentID string, memMgr *memory.Manager) (*models.AIChatHistory, error) {
	if len(history.Messages) <= keepRecent {
		return history, nil
	}

	cutoff := len(history.Messages) - keepRecent
	oldMessages := history.Messages[:cutoff]
	recentMessages := history.Messages[cutoff:]

	// Serialize old messages into a readable transcript.
	var sb strings.Builder
	for _, msg := range oldMessages {
		role := roleToString(msg.Role)
		sb.WriteString(fmt.Sprintf("[%s] %s\n\n", role, msg.Message))
	}

	summaryResponse, err := sm.summarize(ctx, sb.String())
	if err != nil {
		return nil, fmt.Errorf("summary model chat: %w", err)
	}

	sm.log.Info("compacted chat history",
		zap.Int("old_messages", len(oldMessages)),
		zap.Int("kept_recent", len(recentMessages)),
		zap.Int("summary_len", len(summaryResponse)),
	)

	// The compaction summary is used only to shrink the working context — it is
	// NOT ingested into long-term memory (that stored conversational chatter).
	// Durable facts come from explicit memory.ingest calls.
	_ = memMgr
	_ = agentID

	// Build the new compacted history.
	newHistory := &models.AIChatHistory{
		SystemMsg: history.SystemMsg,
		Context:   summaryHeading + summaryResponse,
		Messages:  make([]models.AIMessage, len(recentMessages)),
	}
	copy(newHistory.Messages, recentMessages)

	// Persist the compacted history to the store.
	storedMessages := make([]store.StoredChatMessage, 0, len(newHistory.Messages)+1)

	// Store the summary as a system-role message so it is recoverable.
	storedMessages = append(storedMessages, store.StoredChatMessage{
		ID:      uuid.New().String(),
		AgentID: agentID,
		Role:    "system",
		Content: newHistory.Context,
		Tokens:  len(newHistory.Context) / 4,
	})

	for _, msg := range newHistory.Messages {
		// The rewrite used to keep only role and text, so compaction quietly
		// erased the tool calls on every message it carried forward — the recent
		// turns, the ones most worth being able to read back.
		storedMessages = append(storedMessages, store.StoredChatMessage{
			ID:         uuid.New().String(),
			AgentID:    agentID,
			Role:       roleToString(msg.Role),
			Content:    msg.Message,
			Tokens:     len(msg.Message) / 4,
			ToolCalls:  encodeHistoryToolCalls(msg.ToolCalls),
			ToolCallID: msg.ToolCallId,
		})
	}

	switch err := s.ReplaceChatHistoryAt(agentID, mark, storedMessages); {
	case errors.Is(err, store.ErrChatScrubbed):
		return nil, fmt.Errorf("%w while it was summed up; it is summed up again after the next turn", err)
	case err != nil:
		sm.log.Error("failed to persist compacted history", zap.Error(err))
		// Non-fatal: the in-memory history is still compacted.
	}

	return newHistory, nil
}

const summaryHeading = "## Previous Conversation Summary\n\n"

// summarize asks for a summary of a transcript. With revisions on the session
// forgets it afterwards: it would read a message deleted since again with the
// next one.
func (sm *SummaryModel) summarize(ctx context.Context, transcript string) (string, error) {
	if comms.Revisions() {
		before := sm.session.GetHistory()
		before.Messages = append([]models.AIMessage(nil), before.Messages...)
		defer func() { sm.session.SetHistory(before) }()
	}
	summary, _, _, err := sm.session.Chat(circle.Own(ctx, circle.ByUpkeep), "Summarize the following conversation history:\n\n"+transcript)
	return summary, err
}

const (
	// remakeLimit bounds the transcript a summary is made again from: the
	// newest part of it, in bytes.
	remakeLimit = 400_000
	// remakeWithin bounds the wait of the turn that makes it, and remakeAgain
	// is how long after a failure it is not tried.
	remakeWithin = time.Minute
	remakeAgain  = 10 * time.Minute
)

// remakeSummaries makes the summaries a deletion undid again from their turns
// as they are now. Until then the conversation goes on without them.
func (a *Agent) remakeSummaries(ctx context.Context) {
	model := a.modelSet().summary
	if model == nil || a.store == nil || !comms.Revisions() || time.Now().UnixNano() < a.remakeAfter.Load() {
		return
	}
	ids, err := a.store.UndoneSummaries(a.def.ID)
	for _, id := range ids {
		var turns []store.StoredChatMessage
		if turns, err = a.store.SummarizedTurns(id); err != nil || len(turns) == 0 {
			break
		}
		var sb strings.Builder
		for _, t := range turns {
			fmt.Fprintf(&sb, "[%s] %s\n\n", t.Role, t.Content)
		}
		text := sb.String()
		if cut := len(text) - remakeLimit; cut > 0 {
			text = strings.ToValidUTF8(text[cut:], "")
		}
		sctx, cancel := context.WithTimeout(ctx, remakeWithin)
		var summary string
		summary, err = model.summarize(sctx, text)
		cancel()
		if err != nil {
			break
		}
		if _, err = a.store.RemakeSummary(id, summaryHeading+summary, turns); err != nil {
			break
		}
	}
	if err != nil {
		a.remakeAfter.Store(time.Now().Add(remakeAgain).UnixNano())
		a.log.Warn("could not make a summary again after a deletion; the conversation goes on without it", zap.Error(err))
	}
}

// encodeHistoryToolCalls serialises the tool calls attached to a history
// message, so a compacted transcript still says what the turn did.
func encodeHistoryToolCalls(calls []models.OpenAIToolCall) string {
	if len(calls) == 0 {
		return ""
	}
	encoded, err := json.Marshal(calls)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// roleToString converts a models.AIRoles to its string representation.
func roleToString(r models.AIRoles) string {
	switch r {
	case models.User:
		return "user"
	case models.Assistant:
		return "assistant"
	case models.System:
		return "system"
	case models.Tool:
		return "tool"
	default:
		return "user"
	}
}
