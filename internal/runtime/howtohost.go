package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/howto"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// joinHowtosEvery is how often how-tos kept apart by an outage are compared.
const joinHowtosEvery = 10 * time.Minute

// answerHowtosEvery is how often the operator's yes to a how-to is looked for.
const answerHowtosEvery = time.Minute

// startHowtos gives memory the decision model that tells whether two how-tos
// are one procedure, and has it join, a few at a time, those that were told
// while the model or the store was away. Off unless KARMAX_MEMORY_SKILLS=1.
func (rt *KarmaxRuntime) startHowtos(ctx context.Context) {
	if rt.memory == nil || rt.cfg == nil || !memory.HowtosFromEnv() {
		return
	}
	rt.memory.UseHowtos(howto.New(rt.decide, nil))
	go func() {
		t := time.NewTicker(joinHowtosEvery)
		defer t.Stop()
		answers := time.NewTicker(answerHowtosEvery)
		defer answers.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				rt.joinHowtos(ctx)
			case <-answers.C:
				rt.answerHowtos(ctx)
			}
		}
	}()
}

// joinHowtos is one pass over every memory in use.
func (rt *KarmaxRuntime) joinHowtos(ctx context.Context) {
	rt.memory.For(rt.loopDefaultAgent, defaultNamespace(rt.cfg)) // in use or not
	for _, m := range rt.memory.Managers() {
		once, cancel := context.WithTimeout(ctx, joinHowtosEvery)
		done, err := m.JoinHowtos(once)
		cancel()
		if err != nil {
			rt.log.Warn("how-tos kept apart are not compared yet", zap.Int("waiting", done.Waiting), zap.Error(err))
		} else if done.Joined+done.Alone > 0 {
			rt.log.Info("how-tos compared", zap.Any("result", done))
		}
	}
}

// answerHowtos does what the operator has said about how-tos that waited, and
// tells them once of each that waits now.
func (rt *KarmaxRuntime) answerHowtos(ctx context.Context) {
	for _, m := range rt.memory.Managers() {
		once, cancel := context.WithTimeout(ctx, joinHowtosEvery)
		_, err := m.AnsweredHowtos(once)
		cancel()
		if err != nil {
			rt.log.Warn("what the operator said about a how-to is not done yet", zap.Error(err))
		}
		held, err := m.NewlyHeldHowtos()
		if err != nil {
			rt.log.Warn("could not read which how-tos wait", zap.Error(err))
		}
		for _, h := range held {
			builtin.PushAppNotificationQuiet(rt.store, rt.loopDefaultAgent, "alert", "A how-to waits for your yes",
				fmt.Sprintf("%s: %s. See `karmax memory howtos waiting`.", h.Howto.Name, h.Why))
		}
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
	who, known := rt.howtoAsker(t)
	if !known {
		return ""
	}
	note := rt.memory.For(t.AgentID, defaultNamespace(rt.cfg)).HowtoNote(ctx, t.Title+"\n"+t.Goal, who)
	if note == "" {
		return ""
	}
	return "\n\n" + note
}

// howtoAsker is who a task's result goes to: the operator in their own chat,
// else the chat whose request it is. A task with no chat is the operator's only
// when its request is known to be: any turn can make a task, also one that a
// stranger's message started.
func (rt *KarmaxRuntime) howtoAsker(t store.Task) (who memory.Asker, known bool) {
	if operatorsOwnChat(t.Target) {
		return memory.TheOperator, true
	}
	if rt.store == nil || t.RequestID == "" {
		return memory.Asker{}, false
	}
	if t.ChannelID == "" || t.Target == "" {
		return rt.taskAsker(t)
	}
	turn, found, err := rt.store.AgentTurnByEvent(t.RequestID)
	var evt bus.Event
	if err != nil || !found || json.Unmarshal([]byte(turn.EventJSON), &evt) != nil {
		return memory.Asker{}, false
	}
	src := memory.SourceOf(evt)
	src.Operator = false // the result goes to a chat that is not theirs
	return src.Asker(), true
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
