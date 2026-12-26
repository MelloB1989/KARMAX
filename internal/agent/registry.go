package agent

import (
	"context"
	"fmt"
	"sync"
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
	// holds is the gate of its agents' lane holds (OpenLaneHolds).
	holds holdGate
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
	a.holdGate = &r.holds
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

// StartAll starts the agents that run on start. What their lanes hold from
// the last process waits until OpenLaneHolds, or laneHoldUnopened.
func (r *Registry) StartAll(ctx context.Context) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	r.holds.close()

	for _, a := range r.agents {
		if a.def.Triggers.RunOnStart {
			if err := a.Start(ctx); err != nil {
				r.log.Error("failed to start agent", zap.String("agent", a.def.ID), zap.Error(err))
			}
		}
	}
	return nil
}

// OpenLaneHolds starts the hold timers of the agents' lanes, once what the
// last process left unread is announced. An agent started after this holds
// for laneHold from its own start.
func (r *Registry) OpenLaneHolds() {
	r.holds.openNow()
}

// LaneHoldsOpen reports whether OpenLaneHolds was called.
func (r *Registry) LaneHoldsOpen() bool {
	r.holds.mu.Lock()
	defer r.holds.mu.Unlock()
	return r.holds.open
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
	until := time.Now().Add(turnsEndWithin)
	for _, a := range r.agents {
		a.endTurns(until)
	}
	return nil
}
