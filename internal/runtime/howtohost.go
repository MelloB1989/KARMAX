package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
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

const (
	// howtoFloor is why these always wait, whatever the operating policy is.
	howtoFloor = "how KARMAX does the operator's work"
	// howtoNotice keeps when the operator was last told that how-tos wait.
	howtoNoticeGroup, howtoNoticeKey = "howtos-notice", "last"
)

// answerHowtos asks the operator for each how-to that waits, as an approval like
// any other, does what they answered, and tells them at most once a day how many
// wait.
func (rt *KarmaxRuntime) answerHowtos(ctx context.Context) {
	fail := func(what string, err error) { rt.log.Warn(what, zap.Error(err)) }
	waits, newest := map[string]bool{}, time.Time{}
	for _, m := range rt.memory.Managers() {
		held, err := m.HeldHowtos()
		if err != nil {
			fail("could not read which how-tos wait", err)
			return
		}
		for _, h := range held {
			waiting, err := rt.answerHowto(ctx, m, h)
			if err != nil {
				fail("a how-to that waited is not dealt with yet", err)
			}
			if waits[h.Proposal] = waiting; waiting && h.At.After(newest) {
				newest = h.At
			}
		}
	}
	open, err := rt.store.ListProposals("pending", 10000)
	if err != nil {
		fail("could not read the approvals", err)
		return
	}
	count := 0
	for _, p := range open {
		if p.Kind != api.HowtoProposal {
			continue
		}
		if waits[p.ID] {
			count++
		} else if _, err := rt.store.DecideProposalIfPending(p.ID, "rejected", "it was dropped on the command line", "nobody"); err != nil {
			fail("could not close an approval for a how-to that was dropped", err)
		}
	}
	if err := rt.tellHowtosWait(count, newest, time.Now()); err != nil {
		fail("could not tell the operator that how-tos wait", err)
	}
}

// answerHowto does the next thing for one: asks, files or drops it. waiting: the
// operator has not answered.
func (rt *KarmaxRuntime) answerHowto(ctx context.Context, m *memory.Manager, h memory.HeldHowto) (waiting bool, err error) {
	p, err := rt.store.GetProposal(h.Proposal)
	if err != nil {
		return true, err
	}
	title, text := h.Ask()
	switch {
	case p == nil:
		return true, rt.store.CreateProposal(store.StoredProposal{ID: h.Proposal, AgentID: rt.loopDefaultAgent, Kind: api.HowtoProposal,
			Title: title, ProposedAction: text, Floor: howtoFloor})
	case p.Status == "pending":
		return true, nil
	case p.Status != "approved" || p.Kind != api.HowtoProposal:
		return false, m.DropHeldHowto(h.ID)
	case p.Title != title || p.ProposedAction != text:
		return false, errors.Join(m.DropHeldHowto(h.ID), rt.store.SetProposalResult(p.ID, "failed", "it is not what the operator was shown"))
	}
	once, cancel := context.WithTimeout(ctx, joinHowtosEvery)
	defer cancel()
	if err := m.AgreeToHowto(once, h); err != nil {
		return false, err
	}
	return false, rt.store.SetProposalResult(p.ID, "executed", "The how-to is in use.")
}

// tellHowtosWait is one notice a day, and only when something came to wait since
// the last.
func (rt *KarmaxRuntime) tellHowtosWait(count int, newest, now time.Time) error {
	raw, told, err := rt.store.KVGet(howtoNoticeGroup, howtoNoticeKey)
	if err != nil || count == 0 {
		return err
	}
	if told {
		ms, _ := strconv.ParseInt(raw, 10, 64)
		last, here := time.UnixMilli(ms), memory.OperatorLocation()
		if !newest.After(last) || last.In(here).Format(time.DateOnly) == now.In(here).Format(time.DateOnly) {
			return nil
		}
	}
	if err := rt.store.KVSet(howtoNoticeGroup, howtoNoticeKey, strconv.FormatInt(now.UnixMilli(), 10), 0); err != nil {
		return err
	}
	title := fmt.Sprintf("%d how-tos wait for your yes", count)
	if count == 1 {
		title = "A how-to waits for your yes"
	}
	builtin.PushAppNotificationQuiet(rt.store, rt.loopDefaultAgent, "alert", title, "They are not in use. You find them among the approvals.")
	return nil
}

// provenOperator refuses a yes that is not proven to be the operator's: it has
// to come from an account of theirs, in a direct chat, over a channel that
// vouches for who wrote it.
func (rt *KarmaxRuntime) provenOperator(evt bus.Event) error {
	w := &workProposals{own: rt.fromOperator, account: rt.operatorAccount, gap: rt.approvalGap}
	if w.operatorSaid(evt) == nil {
		return nil
	}
	if gap := rt.approvalGap(); gap != "" {
		return errors.New("nothing was approved: this message is not proven to be the operator's. " + gap)
	}
	return errors.New("nothing was approved: this message is not proven to be the operator's own")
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

// goesToOperator reports a WhatsApp chat of the operator's that nobody else
// reads: where a result goes, which says nothing of who asked for it.
func goesToOperator(chat string) bool {
	key := comms.ChatKey("whatsapp", chat)
	return key != "" && !strings.HasSuffix(chat, "@g.us") && slices.ContainsFunc(builtin.OperatorChats(), func(own string) bool {
		return comms.ChatKey("whatsapp", own) == key
	})
}

// howtoAsker is who a task's result goes to: the operator in their own chat,
// else the chat whose request it is. A task with no chat is the operator's only
// when its request is known to be: any turn can make a task, also one that a
// stranger's message started.
func (rt *KarmaxRuntime) howtoAsker(t store.Task) (who memory.Asker, known bool) {
	if goesToOperator(t.Target) {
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
