package memory

import (
	"context"
	"os"
	"strings"

	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"go.uber.org/zap"
)

// KnowsAsker reports that memory decides by who asks what may be told, so that
// what is searched may depend on it too: scopes are on, or the memory rules
// are. In shadow the answers stay as they are, and so does the search.
func (m *Manager) KnowsAsker() bool {
	m.mu.Lock()
	on := m.scopes == ScopesOn
	m.mu.Unlock()
	return on || factsSet()
}

// factsSet reads the switch of the memory rules.
func factsSet() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KARMAX_MEMORY_FACTS"))) {
	case "1", "on", "told":
		return true
	}
	return false
}

// Own is the memory of the person this work answers, nil when nobody is known,
// or others would read the answer too, or KnowsAsker is off.
//
// A message says who wrote it before any turn is begun for them, so the source
// is enough; the actor is somebody a caller named.
func (s *Scopes) Own(ctx context.Context) *Manager {
	src := SourceFrom(ctx)
	if !src.Direct || !s.Global().KnowsAsker() {
		return nil
	}
	member := connectorkit.ActorFrom(ctx)
	if member == "" && s.store != nil && src.Channel != "" && src.Person != "" {
		m, ok, err := s.store.MemberByExternal(src.Channel, src.Person)
		if err != nil {
			s.log.Warn("memory: could not look up who is asking", zap.String("channel", src.Channel), zap.Error(err))
		} else if ok {
			member = m.Member
		}
	}
	if ns := s.MemberNamespace(member); ns != "" && ns != s.global {
		return s.factory.For(s.agentID, ns)
	}
	return nil
}
