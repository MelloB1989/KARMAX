package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/memroute"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/switches"
	"go.uber.org/zap"
)

const memoryRoutingSwitch = "KARMAX_MEMORY_ROUTING"

// openMemoryRouting puts the audience questions into the screening sheet when
// routing is on, so that they cost no call of their own.
func (rt *KarmaxRuntime) openMemoryRouting() {
	mode := switches.Level(memoryRoutingSwitch)
	if mode == "" {
		return
	}
	if mode == "on" {
		rt.log.Warn("memory routing only records so far: " + memoryRoutingSwitch + "=on does what shadow does")
	}
	rt.reflex.AskAlso(memroute.EventQuestions())
}

// shadowRoute records who a filed event would have been for. It changes
// nothing about where the event was filed.
func (rt *KarmaxRuntime) shadowRoute(evt bus.Event, v reflex.Verdict, entry memory.MemoryEntry, namespace string) {
	if switches.Level(memoryRoutingSwitch) == "" {
		return
	}
	d := memroute.FromEvent(routedFact(evt, entry, rt.cfg.MemoryRouting), memroute.AnswersFromRaw(v.Raw), rt.cfg.MemoryRouting.Thresholds)
	row, err := memroute.Row(memroute.Kept{Mode: "shadow", Namespace: namespace, Handle: entry.ID, FactHash: memory.FactHash(entry.Content),
		Was: keptFor(entry.Source), Source: entry.Source, At: time.Now()}, d)
	if err == nil {
		err = rt.store.AddMemoryRoute(row)
	}
	if err != nil {
		rt.log.Warn("memory routing: could not record a decision", zap.String("event", evt.ID), zap.Error(err))
	}
}

// routedFact is what the rules know of an event. Its place is never called
// open here: an account's event may be a mail or a direct message.
func routedFact(evt bus.Event, entry memory.MemoryEntry, cfg memroute.Config) memroute.Fact {
	f := memroute.Fact{Text: entry.Content, Secret: len(safety.Secrets(entry.Content)) > 0, Place: memroute.Place{Boundary: entry.Source.Boundary}}
	if src, ok := sources.FromBusEvent(evt); ok {
		if b := cfg.Organisation[src.Ref()]; b != "" {
			f.Place.Organisation, f.Place.Boundary = true, b
		}
	}
	return f
}

// keptFor is who could read a memory where the code without routing puts it.
func keptFor(s memory.Source) memroute.Audience {
	switch s.Audience {
	case memory.AudienceBoundary:
		return memroute.Shared
	case "", memory.AudienceOperator:
		return memroute.Operators
	}
	return memroute.Members // those in the chat
}

// MemoryRoutingAsker is the decision model outside a running KARMAX, for
// `karmax memory routing measure --live`. It makes paid calls.
func MemoryRoutingAsker(cfg *config.KarmaxConfig, log *zap.Logger) (memroute.Asker, error) {
	e, err := reflex.New(cfg.Reflex, log)
	if err != nil {
		return nil, err
	}
	if !e.Available() {
		return nil, errors.New("the decision model is not configured (reflex in karmax.yaml)")
	}
	return func(ctx context.Context, state any, qs jev.Questions) (*jev.Result, error) {
		return e.Ask(jevgate.For(ctx, jevgate.Decision, 0), state, qs)
	}, nil
}
