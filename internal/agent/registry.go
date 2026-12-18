package agent

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"go.uber.org/zap"
)

type Registry struct {
	mu     sync.RWMutex
	agents map[string]*Agent
	bus    *bus.Log
	store  *store.Store
	log    *zap.Logger
}

func NewRegistry(b *bus.Log, s *store.Store, log *zap.Logger) *Registry {
	return &Registry{
		agents: make(map[string]*Agent),
		bus:    b,
		store:  s,
		log:    log,
	}
}

func (r *Registry) Register(def AgentDef, mem *memory.Manager, agentTools []tools.Tool, mcpTools []tools.Tool) (*Agent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.agents[def.ID]; exists {
		return nil, fmt.Errorf("agent already registered: %s", def.ID)
	}

	a := NewAgent(def, r.bus, r.store, mem, agentTools, mcpTools, r.log)
	r.agents[def.ID] = a
	return a, nil
}

func (r *Registry) Get(id string) (*Agent, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.agents[id]
	return a, ok
}

func (r *Registry) List() []*Agent {
	r.mu.RLock()
	defer r.mu.RUnlock()

	agents := make([]*Agent, 0, len(r.agents))
	for _, a := range r.agents {
		agents = append(agents, a)
	}
	return agents
}

func (r *Registry) StartAll(ctx context.Context) error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, a := range r.agents {
		if a.def.Triggers.RunOnStart {
			if err := a.Start(ctx); err != nil {
				r.log.Error("failed to start agent", zap.String("agent", a.def.ID), zap.Error(err))
			}
		}
	}
	return nil
}

// DrainAll drains every agent at once (Agent.Drain) until deadline and
// reports how many turns were still running.
func (r *Registry) DrainAll(deadline time.Time) int {
	r.mu.RLock()
	agents := make([]*Agent, 0, len(r.agents))
	for _, a := range r.agents {
		agents = append(agents, a)
	}
	r.mu.RUnlock()
	var wg sync.WaitGroup
	var busy atomic.Int32
	for _, a := range agents {
		wg.Add(1)
		go func(a *Agent) {
			defer wg.Done()
			busy.Add(int32(a.Drain(deadline)))
		}(a)
	}
	wg.Wait()
	return int(busy.Load())
}

// Inflight is how many turns all agents are handling now.
func (r *Registry) Inflight() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	n := 0
	for _, a := range r.agents {
		n += a.Inflight()
	}
	return n
}

func (r *Registry) StopAll() error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, a := range r.agents {
		if a.Status() == StatusRunning || a.Status() == StatusPaused {
			if err := a.Stop(); err != nil {
				r.log.Error("failed to stop agent", zap.String("agent", a.def.ID), zap.Error(err))
			}
		}
	}
	return nil
}
