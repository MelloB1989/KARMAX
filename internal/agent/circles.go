package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/MelloB1989/karma/models"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// SetCircles says that turns of other people and groups go to sessions of
// their own (KARMAX_PEOPLE=on with the sessions wired). Off, every turn is
// built and answered exactly as before.
func (a *Agent) SetCircles(on bool) {
	a.mu.Lock()
	a.circlesOn = on
	a.mu.Unlock()
}

// Circles reports what SetCircles said.
func (a *Agent) Circles() bool { return a.circles() }

func (a *Agent) circles() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.circlesOn
}

// turnCircle is whose a turn about evt is, decided once at its start; ok is
// false with circles off, when nothing about the turn changes.
func (a *Agent) turnCircle(evt bus.Event) (circle.Circle, bool) {
	if !a.circles() {
		return circle.Circle{}, false
	}
	return a.circleOf(evt), true
}

// contextCircles says, for each builder of a turn's context, which circles
// besides the operator's may be told it. A builder that is not here is told to
// the operator alone; TestEveryContextBuilderIsClassified keeps the list whole.
var contextCircles = map[string][]circle.Kind{
	// Who sent the message, as the account says: about them, for them.
	"buildIdentityContext": {circle.Person, circle.Group},
	// What KARMAX is and how many tools it has.
	"buildSelfContext": {circle.Person, circle.Group},
	"buildTimeContext": {circle.Person, circle.Group},
	// The screen's note on this very message.
	"screening": {circle.Person, circle.Group},
	// The operator's alone.
	"buildOrgContext":             nil,
	"buildWhereaboutsContext":     nil,
	"buildNewsContext":            nil,
	"buildProfileContext":         nil,
	"operatingContextFor":         nil,
	"buildOperatingContext":       nil,
	"buildPolicyContext":          nil,
	"buildAccountsContext":        nil,
	"buildReviewContext":          nil,
	"buildRecentActionsContext":   nil,
	"buildSessionContext":         nil,
	"buildCommsContext":           nil,
	"buildProactiveMemoryContext": nil,
	"buildRelatedMemoryContext":   nil,
	"buildHowtoContext":           nil,
	// The memories the prompt opens with. Another circle's session reads
	// memory through its own tools, cut to what its chat may see.
	"recentMemory": nil,
	// The profile of the person of the chat, and of whom the message names:
	// cut to what the asker may see, and rules.md only for the operator.
	"buildPeopleContext": {circle.Person, circle.Group},
	// What a turn that failed, or ran before a crash, had sent: its sends may
	// have gone to any chat, and the request's tasks are the operator's.
	"beforeNote":      nil,
	"workNoteOf":      nil, // KARMAX's own work record
	"redeliveredNote": nil,
	// What failed turns left open, in whatever chat.
	"openNote": nil,
	// About the turn's own messages, and what else waits from the same party.
	"foldedNote":     {circle.Person, circle.Group},
	"ageNote":        {circle.Person, circle.Group},
	"afterNote":      {circle.Person, circle.Group},
	"releaseSends":   nil,
	"requestContext": nil,
	"TurnContext":    nil,
	// The tools a child of the operator's turn holds.
	"childToolNote": nil,
}

// mayTell reports whether a turn of c (on: circles are on) may be told the
// context name builds.
func mayTell(c circle.Circle, on bool, name string) bool {
	return !on || c.Own() || slices.Contains(contextCircles[name], c.Kind)
}

// told is build's text when a turn of c may be told it, "" otherwise.
func told(c circle.Circle, on bool, name string, build func() string) string {
	if !mayTell(c, on, name) {
		return ""
	}
	return build()
}

// nobodys is a turn that names no chat and that KARMAX did not start: it is
// answered by nobody, and the operator finds a note of it.
func (a *Agent) nobodys(evt bus.Event) {
	a.log.Warn("not answering an event that names no chat and that KARMAX did not start",
		zap.String("event", evt.ID), zap.String("kind", string(evt.Kind)))
	if a.store != nil {
		builtin.PushAppNotificationQuiet(a.store, a.def.ID, "info", "A message nobody could be named for was not answered",
			"An event of kind "+string(evt.Kind)+" ("+evt.ID+") names no chat, so it was answered by nobody rather than in your session.")
	}
}

// colleague reports a turn of another person or group, by its context.
func colleague(ctx context.Context) bool {
	c, ok := circle.From(ctx)
	return ok && !c.Own()
}

type callerTellsKey struct{}

// CallerTells marks a question whose caller tells the operator itself when it
// was cut off after it may have acted.
func CallerTells(ctx context.Context) context.Context {
	return context.WithValue(ctx, callerTellsKey{}, true)
}

// MayHaveActed reports whether a turn that made these calls and ended in err,
// if any, may have done more than read.
func (a *Agent) MayHaveActed(calls []karmahelper.ToolCallRecord, err error) bool {
	return errors.Is(err, ErrMayHaveActed) || !a.onlyRead(calls)
}

// chatForAnother is a chat turn (a loop's ask) that answers another person or
// group: in a session of their own, told only what they may be, with no tools
// lent, nothing journalled as the operator's request and nothing kept in the
// operator's conversation. When no session can take it the caller gets an
// error, never the fixed words as if they were an answer.
func (a *Agent) chatForAnother(ctx context.Context, text string) (string, []karmahelper.ToolCallRecord, error) {
	who, _ := circle.From(ctx)
	ctx = circle.Asking(WithRequest(ctx, nil))
	dyn := told(who, true, "buildIdentityContext", a.buildIdentityContext) + told(who, true, "buildTimeContext", a.buildTimeContext)
	response, calls, err := a.brainForAnother().ProcessMessageWithheld(WithTurnContext(ctx, dyn), text, nil, nil)
	if err != nil {
		if ctx.Err() != nil && a.processStopping() && ctx.Value(callerTellsKey{}) == nil && a.MayHaveActed(calls, err) {
			// No journal row and no task has it, so nobody else would say so.
			builtin.PushAppNotification(a.store, a.def.ID, "abandoned", "Cut off by a restart",
				"A workflow's question on behalf of someone else: "+truncateStr(text, 200)+"\n"+
					turnFailedNotice(errTurnCut.Error(), describeCalls(calls, maxDoneLines), true, 1))
		}
		return "", calls, fmt.Errorf("chat: %w", err)
	}
	response = cleanOutboundResponse(response)
	if response == circle.CantNow || strings.TrimSpace(response) == "" {
		return "", calls, fmt.Errorf("chat: %w", circle.ErrCantNow)
	}
	return response, calls, nil
}

// brainForAnother answers a turn of another person or group: only a harness
// session of its own does. Without the harness there is none, and the API
// session is the operator's.
func (a *Agent) brainForAnother() Brain {
	a.mu.RLock()
	hb := a.harnessBrain
	a.mu.RUnlock()
	if hb == nil {
		return cantNowBrain{a}
	}
	return hb
}

// cantNowBrain answers another circle's turn when no session of its own can
// run: the fixed words, never the operator's session, and once to each.
type cantNowBrain struct{ a *Agent }

func (b cantNowBrain) ProcessMessageWithheld(ctx context.Context, _ string, _ []tools.Tool, _ map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	if circle.IsAsking(ctx) {
		return "", nil, circle.ErrCantNow
	}
	c, _ := circle.From(ctx)
	if b.a != nil && !b.a.cantNow.First(c) {
		return "", nil, nil // they were told
	}
	return circle.CantNow, nil, nil
}
func (cantNowBrain) SetTurnContext(string)             {}
func (cantNowBrain) NeedsCompaction() bool             { return false }
func (cantNowBrain) GetHistory() *models.AIChatHistory { return &models.AIChatHistory{} }
func (cantNowBrain) SetHistory(models.AIChatHistory)   {}
func (cantNowBrain) GetTotalTokens() int64             { return 0 }
func (cantNowBrain) GetKeepRecent() int                { return 0 }
func (cantNowBrain) ResetTokenCount()                  {}
