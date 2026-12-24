package runtime

import (
	"context"
	"errors"
	"strings"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// Reading chats into memory can run on the Anthropic API instead of a harness
// session: one call per batch, with a key of its own. The key is named so
// that nothing else reads it (see voiceAnthropicKeyEnv); unset, the call
// key is used, so one metered key serves both.
const (
	memoryAnthropicKeyEnv       = "KARMAX_MEMORY_ANTHROPIC_API_KEY"
	memoryAnthropicWorkspaceEnv = "KARMAX_MEMORY_ANTHROPIC_WORKSPACE"
	// extractTokens leaves room to think before a batch's changes are written.
	extractTokens = 16000
)

type extractFn func(ctx context.Context, key, prompt string) (string, error)

// apiExtract is extraction as one call to the Anthropic API.
type apiExtract struct {
	model, base string
	getenv      func(string) string
}

// newAPIExtract is nil unless extract_model names a model on the API.
func newAPIExtract(m config.AgentModelConfig, getenv func(string) string) *apiExtract {
	if m.Provider != "anthropic" || strings.TrimSpace(m.Model) == "" {
		return nil
	}
	return &apiExtract{model: strings.TrimSpace(m.Model), getenv: getenv}
}

// keys are read per call, so a key rotated in the environment file needs no rebuild.
func (a *apiExtract) keys() (key, workspace string) {
	key, workspace = strings.TrimSpace(a.getenv(memoryAnthropicKeyEnv)), strings.TrimSpace(a.getenv(memoryAnthropicWorkspaceEnv))
	if key == "" {
		key, workspace = strings.TrimSpace(a.getenv(voiceAnthropicKeyEnv)), strings.TrimSpace(a.getenv(voiceAnthropicWorkspaceEnv))
	}
	return key, workspace
}

// extract answers one batch in a call of its own: each batch is one chat.
func (a *apiExtract) extract(ctx context.Context, _ string, prompt string) (string, error) {
	key, workspace := a.keys()
	if key == "" {
		return "", errors.New("no key for the Anthropic API (" + memoryAnthropicKeyEnv + ")")
	}
	// Not a session: a batch quotes people, and a session's filters for
	// conversation would read a quoted "rate limit" as a failed call.
	text, err := karmahelper.AskDirect(circle.Own(ctx, circle.ByUpkeep), karmahelper.SessionConfig{
		Cut:  true,
		Kind: "extract", Provider: "anthropic", Model: a.model,
		MaxTokens: extractTokens, MaxRetries: 2,
		AnthropicAPIKey: key, AnthropicWorkspace: workspace, AnthropicBaseURL: a.base,
		Thinking: karmahelper.ThinkingAdaptive,
		// Half a reply would be parsed, applied, and the chat's cursor moved past the rest.
		Whole: true,
	}, prompt)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(text) == "" {
		return "", errors.New("the API returned an empty reply")
	}
	return text, nil
}

// orElse is extraction on the API with the harness behind it: a batch the API
// fails is read by the harness, so memory does not wait on one provider.
func (a *apiExtract) orElse(harness extractFn, log *zap.Logger) extractFn {
	if a == nil {
		return harness
	}
	return func(ctx context.Context, key, prompt string) (string, error) {
		text, err := a.extract(ctx, key, prompt)
		if err == nil || ctx.Err() != nil {
			return text, err
		}
		log.Warn("extraction on the API failed; the harness reads this batch", zap.String("loop", key), zap.String("model", a.model), zap.Error(err))
		return harness(ctx, key, prompt)
	}
}
