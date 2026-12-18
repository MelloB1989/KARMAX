package karmahelper

import (
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Exclusive mode: Claude Code is the only brain.
//
// Every model session in the process is built here, so this is the one place
// that can promise nothing reaches a model API behind the operator's back.
// With a policy installed:
//
//   - a session whose kind is not listed in APIKinds is moved to Claude Code
//     whatever provider it was configured with — its kind still picks the
//     harness kind, and so the model — and its non-Claude-Code fallback
//     models are dropped;
//   - a session whose kind IS listed keeps its API provider, but asks Permit
//     before every call, so a kind allowed only some of the time (an outage
//     fallback) is refused the rest of it;
//   - AskDirect asks Permit too.
//
// Without a policy nothing changes.

// ExclusivePolicy is what exclusive mode allows.
type ExclusivePolicy struct {
	// APIKinds are the session kinds that may keep an API provider, e.g. a
	// phone call's, which cannot wait on a coding harness.
	APIKinds map[string]bool
	// Permit is asked before each API call by one of those kinds; an error
	// refuses the call. Nil permits every call by an APIKind.
	Permit func(kind string) error
}

// ErrAPIRefused is an API call exclusive mode did not allow.
var ErrAPIRefused = errors.New("exclusive mode: this call may not use a model API")

var (
	exclusiveMu sync.RWMutex
	exclusive   *ExclusivePolicy
)

// SetExclusive installs (or, with nil, removes) the exclusive-mode policy.
// Install it before any session is built: a session built before keeps the
// provider it was built with, though its calls are still checked.
func SetExclusive(p *ExclusivePolicy) {
	exclusiveMu.Lock()
	exclusive = p
	exclusiveMu.Unlock()
}

// Exclusive reports whether exclusive mode is on.
func Exclusive() bool {
	exclusiveMu.RLock()
	defer exclusiveMu.RUnlock()
	return exclusive != nil
}

func exclusivePolicy() *ExclusivePolicy {
	exclusiveMu.RLock()
	defer exclusiveMu.RUnlock()
	return exclusive
}

// routeExclusive is a session's config as exclusive mode builds it.
func routeExclusive(cfg SessionConfig) SessionConfig {
	p := exclusivePolicy()
	if p == nil || IsClaudeCode(cfg.Provider) || p.APIKinds[cfg.Kind] {
		return cfg
	}
	cfg.Provider = ProviderClaudeCode
	// A key the session carried is for an API it will not reach.
	cfg.AnthropicAPIKey, cfg.AnthropicWorkspace, cfg.BedrockAPIKey = "", "", ""
	var keep []FallbackModel
	for _, fb := range cfg.FallbackModels {
		if IsClaudeCode(fb.Provider) {
			keep = append(keep, fb)
		}
	}
	cfg.FallbackModels = keep
	return cfg
}

// permitAPI is checked before every call that would reach a model API.
func permitAPI(cfg SessionConfig, provider string) error {
	p := exclusivePolicy()
	if p == nil || IsClaudeCode(provider) {
		return nil
	}
	if !p.APIKinds[cfg.Kind] {
		return fmt.Errorf("%w (kind %q, provider %s)", ErrAPIRefused, kindLabel(cfg.Kind), provider)
	}
	if p.Permit != nil {
		if err := p.Permit(cfg.Kind); err != nil {
			if errors.Is(err, ErrAPIRefused) {
				return err
			}
			return fmt.Errorf("%w (kind %q): %v", ErrAPIRefused, kindLabel(cfg.Kind), err)
		}
	}
	return nil
}

func kindLabel(k string) string {
	if strings.TrimSpace(k) == "" {
		return "unlabelled"
	}
	return k
}
