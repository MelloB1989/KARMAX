package runtime

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/howto"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// startHowtos gives memory the decision model that tells whether two how-tos
// are one procedure. Off unless KARMAX_MEMORY_SKILLS=1.
func (rt *KarmaxRuntime) startHowtos() {
	if rt.memory != nil && memory.HowtosFromEnv() {
		rt.memory.UseHowtos(howto.New(rt.decide, nil))
	}
}

// HowtoModel is the model of the how-tos outside a running KARMAX, for the dry
// run: the same decision model, and extraction on the API.
func HowtoModel(cfg *config.KarmaxConfig, getenv func(string) string, log *zap.Logger) (howto.Model, error) {
	e, err := reflex.New(cfg.Reflex, log)
	if err != nil {
		return nil, err
	}
	if !e.Available() {
		return nil, errors.New("the decision model is not configured (reflex in karmax.yaml)")
	}
	var extract *apiExtract
	if len(cfg.Agents) > 0 {
		extract = newAPIExtract(cfg.Agents[0].ExtractModel, getenv)
	}
	if extract == nil {
		return nil, errors.New("no extraction model on the API is configured (the first agent's extract_model)")
	}
	rt := &KarmaxRuntime{reflex: e, log: log}
	return howto.New(rt.decide, func(ctx context.Context, prompt string) (string, error) {
		return extract.extract(ctx, "howtos", prompt)
	}), nil
}

// taskHowto is how a task's work was done before, for its next round.
func (rt *KarmaxRuntime) taskHowto(ctx context.Context, t store.Task) string {
	if rt.memory == nil || rt.cfg == nil || !memory.HowtosFromEnv() {
		return ""
	}
	note := rt.memory.For(t.AgentID, defaultNamespace(rt.cfg)).HowtoNote(ctx, t.Title+"\n"+t.Goal, rt.taskAsker(t))
	if note == "" {
		return ""
	}
	return "\n\n" + note
}

// taskAsker is who a task's result goes to: the operator, in the app or their
// own chat, else the chat whose request it is.
func (rt *KarmaxRuntime) taskAsker(t store.Task) memory.Asker {
	if t.ChannelID == "" || t.Target == "" || operatorsOwnChat(t.Target) {
		return memory.TheOperator
	}
	if rt.store == nil || t.RequestID == "" {
		return memory.Asker{}
	}
	turn, found, err := rt.store.AgentTurnByEvent(t.RequestID)
	var evt bus.Event
	if err != nil || !found || json.Unmarshal([]byte(turn.EventJSON), &evt) != nil {
		return memory.Asker{}
	}
	src := memory.SourceOf(evt)
	src.Operator = false // the result goes to a chat that is not theirs
	return src.Asker()
}

// howtoNote is how the work a loop asks the agent for was done before. Not
// for a run that a message or another event started: it may be answering a
// question.
func (k *loopKit) howtoNote(ctx context.Context, task string) string {
	switch k.trigger.Kind {
	case loopkit.TriggerSchedule, loopkit.TriggerTimer, loopkit.TriggerManual:
		return k.mem.HowtoNote(ctx, task, k.source().Asker())
	}
	return ""
}
