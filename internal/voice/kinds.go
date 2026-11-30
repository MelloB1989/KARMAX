package voice

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"go.uber.org/zap"
)

// Kinds are the integrations this build knows how to make. A package that
// implements one registers its kind from init, and the instance's config says
// which to run and under what name; nothing that holds a conversation changes
// when a kind is added.

// Setup is what an integration is built from.
type Setup struct {
	// Name is what the instance calls it: the provider a call names.
	Name string
	// BrainURL is where an integration that speaks the standard over a
	// websocket connects for each call.
	BrainURL string
	// Settings are the integration's own, from config. Secrets are named
	// there by environment variable, never written in it.
	Settings map[string]string
	// Converse holds one call's conversation with this instance's brain over
	// a Line the integration terminates itself, and returns when the call is
	// over. The integration sets Provider on the line's start message, and
	// Unverified when it cannot vouch for the peer.
	Converse func(ctx context.Context, line Line)
	Log      *zap.Logger
}

// Builder makes an integration from its setup.
type Builder func(Setup) (Provider, error)

// Mounter is a Provider with endpoints of its own for its service to call (a
// telephony provider's webhooks and media or text sockets). They are served
// under /voice/<name>/ on the instance's webhook listener; a route checks its
// caller's signature itself, and exposing the listener beyond this machine is
// the operator's decision, not the integration's.
type Mounter interface {
	Routes() map[string]http.HandlerFunc
}

var (
	kindsMu sync.RWMutex
	kinds   = map[string]Builder{}
)

// RegisterKind makes a kind of integration buildable by name.
func RegisterKind(kind string, b Builder) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" || b == nil {
		return
	}
	kindsMu.Lock()
	defer kindsMu.Unlock()
	kinds[kind] = b
}

// Kinds lists what can be built.
func Kinds() []string {
	kindsMu.RLock()
	defer kindsMu.RUnlock()
	out := make([]string, 0, len(kinds))
	for k := range kinds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Build makes the integration of a kind. An unknown kind lists the known
// ones, for the same reason an unknown provider does.
func Build(kind string, s Setup) (Provider, error) {
	kindsMu.RLock()
	b := kinds[strings.ToLower(strings.TrimSpace(kind))]
	kindsMu.RUnlock()
	if b == nil {
		return nil, fmt.Errorf("no voice integration of kind %q in this build; it has: %s", kind, strings.Join(Kinds(), ", "))
	}
	if strings.TrimSpace(s.Name) == "" {
		return nil, fmt.Errorf("a voice integration needs a name")
	}
	if s.Log == nil {
		s.Log = zap.NewNop()
	}
	return b(s)
}
