package memory

import (
	"context"

	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"go.uber.org/zap"
)

// KnowsAsker reports that every memory a search of m can return, plain ones
// too, is held to who asks, so that what is searched may depend on it too. The
// memory rules see to that themselves (see settle); in shadow nothing is held,
// so the search stays as it is.
func (m *Manager) KnowsAsker() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.scopes == ScopesOn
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
