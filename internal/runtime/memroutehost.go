package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/memroute"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
	"go.uber.org/zap"
)

const memoryRoutingSwitch = "KARMAX_MEMORY_ROUTING"

// memoryRoutingLoop names the second model's calls.
const memoryRoutingLoop = "memory-routing"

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
		return e.Ask(jevgate.For(ctx, jevgate.Placing, 0), state, qs)
	}, nil
}

// MemoryRoutingJudge is the second model outside a running KARMAX, for
// `karmax memory routing measure --judge`: extraction on the API, as the chat
// loops use it. The harness behind it needs a running KARMAX, so without a
// model and a key for the API there is none. It makes paid calls.
func MemoryRoutingJudge(cfg *config.KarmaxConfig, getenv func(string) string) (memroute.Judge, error) {
	var api *apiExtract
	if len(cfg.Agents) > 0 {
		api = newAPIExtract(cfg.Agents[0].ExtractModel, getenv)
	}
	if api == nil {
		return nil, errors.New("no extraction model on the API is configured (the first agent's extract_model); a running KARMAX asks its harness then, which cannot be measured here")
	}
	if key, _ := api.keys(); key == "" {
		return nil, errors.New("no key for the Anthropic API (" + memoryAnthropicKeyEnv + ")")
	}
	return func(ctx context.Context, prompt string) (string, error) {
		return api.extract(ctx, memoryRoutingLoop, prompt)
	}, nil
}

// chatRouter records who the facts of the chat loops would have been for.
type chatRouter struct {
	store      *store.Store
	namespace  string
	thresholds memroute.Thresholds
	// ask is the decision model, nil while there is none.
	ask func() memroute.Asker
	// judge is the second model for what the first left unsure; nil is none.
	judge memroute.Judge
	// boundary says whose a chat is, "" when nobody has said.
	boundary func(memory.Source) string
	log      *zap.Logger
}

func newChatRouter(s *store.Store, namespace string, th memroute.Thresholds, host func() *KarmaxRuntime, extract extractFn, log *zap.Logger) *chatRouter {
	return &chatRouter{store: s, namespace: namespace, thresholds: th, log: log,
		judge: func(ctx context.Context, prompt string) (string, error) {
			return extract(ctx, memoryRoutingLoop, prompt)
		},
		boundary: func(src memory.Source) string { return boundaryOfSource(chatBoundary(s, src.Channel, log))(src) },
		ask: func() memroute.Asker {
			rt := host()
			if rt == nil || !rt.reflex.Available() {
				return nil
			}
			return func(ctx context.Context, state any, qs jev.Questions) (*jev.Result, error) {
				return rt.reflex.Ask(jevgate.For(ctx, jevgate.Placing, 0), state, qs)
			}
		}}
}

// filed asks about one fact and records the answer. The write is done already.
func (r *chatRouter) filed(ctx context.Context, e memory.MemoryEntry) {
	if switches.Level(memoryRoutingSwitch) == "" {
		return
	}
	f, names, err := r.fact(e)
	if err != nil {
		r.log.Warn("memory routing: the directory could not be read", zap.Error(err))
		return
	}
	d := memroute.AskFact(ctx, r.ask(), f, names, r.thresholds)
	d = memroute.AskJudge(ctx, r.judge, f, d, names, nil, r.thresholds)
	row, err := memroute.Row(memroute.Kept{Mode: "shadow", Namespace: r.namespace, Handle: e.ID, FactHash: memory.FactHash(e.Content),
		Was: keptFor(e.Source), Source: e.Source, At: time.Now()}, d)
	if err == nil {
		err = r.store.AddMemoryRoute(row)
	}
	if err != nil {
		r.log.Warn("memory routing: could not record a decision", zap.Error(err))
	}
}

// fact is a chat's fact with its candidates. Members are found by the ids of
// the chat service, never by the names it shows.
func (r *chatRouter) fact(e memory.MemoryEntry) (memroute.Fact, map[string]string, error) {
	all, err := r.store.Directory()
	if err != nil {
		return memroute.Fact{}, nil, err
	}
	names, byID, places := map[string]string{}, map[string]string{}, map[string]int{}
	var known []memroute.Known
	for _, m := range all {
		if m.Member == "" {
			continue
		}
		if m.ExternalKind == e.Source.Channel {
			byID[m.ExternalID] = m.Member
		}
		i, ok := places[m.Member]
		if !ok {
			i = len(known)
			places[m.Member], known = i, append(known, memroute.Known{Member: m.Member})
		}
		if m.Name != "" {
			known[i].Names, names[m.Member] = append(known[i].Names, m.Name), m.Name
		}
	}
	at := memroute.Present{Writer: byID[e.Source.Writer]}
	return memroute.Fact{Text: e.Content, Secret: len(safety.Secrets(e.Content)) > 0,
		Place:      memroute.Place{Open: e.Source.Group, Boundary: r.boundary(e.Source), Writer: at.Writer},
		Candidates: memroute.Candidates(e.Content, at, known)}, names, nil
}

// boundaryOfSource is chatBoundary for a memory's source.
func boundaryOfSource(of func(chatmemory.Chat) string) func(memory.Source) string {
	return func(s memory.Source) string {
		if s.Boundary != "" || of == nil {
			return s.Boundary
		}
		return of(chatmemory.Chat{ID: s.Chat, Account: s.Account, IsGroup: s.Group})
	}
}
