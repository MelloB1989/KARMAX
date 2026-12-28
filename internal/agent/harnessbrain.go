package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/MelloB1989/karmax/internal/circle"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karma/models"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// HarnessSender is the slice of the supervisor this package needs, kept narrow
// so internal/agent does not depend on the harness package's internals.
type HarnessSender interface {
	Send(ctx context.Context, key, kind, text string) (HarnessTurn, error)
}

// HarnessTurn is one harness reply, reduced to what a brain cares about.
type HarnessTurn struct {
	Text      string
	ToolCalls []HarnessToolCall
	Available bool   // false when the breaker is open
	Reason    string // why, when it is not
	// TimedOut: the turn was written and its time ran out before it ended —
	// the work is longer than a turn, not broken.
	TimedOut bool
	// NoFallback: the turn is not to be run on the brain's fallback, whatever
	// failed. A session of another circle sets it: the fallback is the paid
	// API, which the operator has not allowed for them.
	NoFallback bool
	// Unsure: it failed, and may have done more than ToolCalls says.
	Unsure bool
	// Failed: the session itself ended it as an error, as the CLI does with a
	// turn it is stopped in. What it says then is no answer.
	Failed bool
}

// HarnessToolCall is a tool the harness invoked during a turn.
type HarnessToolCall struct {
	Name  string
	Input json.RawMessage
	// Failed: the call's result came back as an error.
	Failed bool
}

// harnessBrain runs an agent's turns inside a long-lived harness session.
//
// The transcript belongs to the harness. KARMAX keeps a history alongside it
// only to build the per-turn context block, and never replays it back in: two
// memories of one conversation is exactly what produced a self-reinforcing
// refusal loop once already, where the model read its own earlier output as
// input and escalated it every turn.
type harnessBrain struct {
	send       HarnessSender
	sessionKey string
	kind       string

	// fallback is the metered path, used whenever the harness declines. It is
	// never removed: an engine that can be rate-limited needs one that cannot.
	fallback Brain

	mu        sync.Mutex
	turnCtx   string
	lastTurns int64
}

// NewHarnessBrain wires an agent to a harness session, with the API brain as
// its fallback.
func NewHarnessBrain(send HarnessSender, sessionKey, kind string, fallback Brain) Brain {
	return &harnessBrain{send: send, sessionKey: sessionKey, kind: kind, fallback: fallback}
}

// harnessBudget is a HarnessSender that knows how long a turn of a kind can
// take. Optional, so a sender that does not know leaves the old bound.
type harnessBudget interface {
	TurnBudget(kind string) time.Duration
}

// TurnBudget is the harness's own limit for this kind plus the fallback's
// budget, so a turn the harness declines late still leaves the fallback a
// whole turn of its own.
func (h *harnessBrain) TurnBudget() time.Duration {
	primary := h.sessionBudget()
	if h.fallback == nil {
		return primary
	}
	return primary + turnBudget(h.fallback)
}

func (h *harnessBrain) sessionBudget() time.Duration {
	if b, ok := h.send.(harnessBudget); ok {
		if d := b.TurnBudget(h.kind); d > 0 {
			return d
		}
	}
	return defaultTurnBudget
}

// SessionPatience is how long a turn waits for the session before the fallback
// answers instead: as long as the harness itself would keep it waiting. ok is
// false without a fallback.
func (h *harnessBrain) SessionPatience() (limit time.Duration, ok bool) {
	return h.sessionBudget(), h.fallback != nil
}

type sessionUseKey struct{}

// sessionUse is what a turn does about the harness session. skip leaves it to
// the turn that has it and goes to the fallback; left is told when the turn
// no longer uses it.
type sessionUse struct {
	skip bool
	left func()
}

func withSessionUse(ctx context.Context, u sessionUse) context.Context {
	return context.WithValue(ctx, sessionUseKey{}, u)
}

func (h *harnessBrain) SetTurnContext(dynamicContext string) {
	h.mu.Lock()
	h.turnCtx = dynamicContext
	h.mu.Unlock()
	// The fallback needs it too: it may serve the very next turn.
	if h.fallback != nil {
		h.fallback.SetTurnContext(dynamicContext)
	}
}

func (h *harnessBrain) ProcessMessageWithheld(ctx context.Context, userMessage string,
	lent []tools.Tool, withhold map[string]bool) (string, []karmahelper.ToolCallRecord, error) {

	dyn, carried := turnContextFrom(ctx)
	if !carried {
		h.mu.Lock()
		dyn = h.turnCtx
		h.turnCtx = ""
		h.mu.Unlock()
	}

	use, lanes := ctx.Value(sessionUseKey{}).(sessionUse)
	other := colleague(ctx)
	if use.skip && h.fallback != nil && !other {
		return h.fallback.ProcessMessageWithheld(ctx, userMessage, lent, withhold)
	}

	prompt := composeHarnessPrompt(dyn, userMessage, lent, withhold)

	// What the session ends the turn with before the call returns is the call's
	// own result: said, recorded and closed as one that came in time. Given to the
	// late handler instead, it was said beside the fallback's answer. Without lanes
	// a request keeps its own way: the task that goes on with it hears the rest.
	send, closing := ctx, (*ClosingTurn)(nil)
	if late := LateReplyFrom(ctx); late != nil && (lanes || RequestFrom(ctx) == nil) {
		closing = KeepClosing(RequestFrom(ctx), late)
		send = context.WithValue(WithLateReply(ctx, closing.Hear), closingKey{}, true)
	}
	turn, err := h.send.Send(send, h.sessionKey, h.kind, prompt)
	end := closing.Over()
	if err != nil || !turn.Available {
		turn.ToolCalls = withCalls(turn.ToolCalls, end.ToolCalls)
		if closing.Finished() {
			return end.Text, harnessRecords(turn.ToolCalls), nil
		}
		if err == nil {
			err = fmt.Errorf("harness unavailable: %s", turn.Reason)
		}
		if turn.Unsure && (ctx.Err() != nil || other || (lanes && turn.TimedOut)) {
			err = &unsureError{err}
		}
		if turn.TimedOut {
			err = fmt.Errorf("%w: %w", ErrRanOutOfTime, err)
		}
		if turn.NoFallback || (h.fallback == nil && !lanes) { // without lanes, as it always was
			return "", harnessRecords(turn.ToolCalls), err
		}
		if other && h.fallback != nil {
			// Another circle's turn never reaches the fallback, which is the
			// operator's session: at most a call with no history, no tools and
			// none of the operator's context, when nothing ran yet.
			return h.bare(ctx, turn, dyn, userMessage, err)
		}
		// The harness took the turn and acted before it failed — commands
		// ran, messages may have gone. The fallback has none of that
		// conversation, so handing it the same message is how one "go ahead"
		// gets done twice. What it did goes back with the failure, so the
		// operator can be told it rather than asked to send it again — or,
		// for a request, so the work continues as a task (ErrUnfinished).
		// Without lanes, and with no fallback, it goes back as it always did.
		if n := len(turn.ToolCalls); n > 0 && (lanes || h.fallback != nil) {
			return "", harnessRecords(turn.ToolCalls), fmt.Errorf("harness turn failed after %d tool call(s), so it is not run again on the fallback: %w", n, &unfinishedError{err})
		}
		if h.fallback == nil {
			if other {
				return "", harnessRecords(turn.ToolCalls), err
			}
			return "", nil, err
		}
		// A request whose turn simply ran out of time is longer than a turn.
		// A lighter, shorter model will not do in less time what this one
		// could not; the request continues as a task instead.
		if turn.TimedOut && RequestFrom(ctx) != nil {
			return "", nil, &unfinishedError{err}
		}
		// Nothing left to answer with: the fallback would only start a
		// process to fail in the same instant, and its "deadline exceeded"
		// would replace the reason the harness gave.
		if ctx.Err() != nil {
			return "", nil, fmt.Errorf("%w (no time left to fall back: %v)", err, ctx.Err())
		}
		// Falling back is the normal case, not an incident: the account's
		// windows are shared with the operator and run out routinely.
		if use.left != nil {
			use.left()
		}
		text, calls, fell := h.fallback.ProcessMessageWithheld(ctx, userMessage, lent, withhold)
		// What the harness may have done stands, whatever the fallback failed of.
		// Not ErrRanOutOfTime for one that ran out of time: its session was ended
		// with it, so nothing goes on with the message, which waits for the model.
		if fell != nil && (turn.Unsure || turn.TimedOut) {
			fell = &unsureError{fell}
			if turn.Unsure && turn.TimedOut { // it waits only if nothing is in doubt
				fell = fmt.Errorf("%w: %w", ErrRanOutOfTime, fell)
			}
		}
		return text, calls, fell
	}

	// Tool calls are mapped back because half of KARMAX reads them: the
	// act-evidence guard, the recent-actions context, and the duplicate-send
	// counters all decide from this list. A brain that returned none would look
	// like an agent that promised things and did nothing.
	return turn.Text, harnessRecords(turn.ToolCalls), nil
}

// Probe asks the session, and then the fallback, for one word. It is as down as
// they both are.
func (h *harnessBrain) Probe(ctx context.Context, prompt string) error {
	use, _ := ctx.Value(sessionUseKey{}).(sessionUse)
	err := errors.New("the harness session is taken")
	if !use.skip || h.fallback == nil {
		var turn HarnessTurn
		turn, err = h.send.Send(ctx, h.sessionKey, h.kind, prompt)
		if err == nil && !turn.Available {
			err = fmt.Errorf("harness unavailable: %s", turn.Reason)
		}
		if err = answered(turn.Text, err); err == nil {
			return nil
		}
	}
	if h.fallback == nil || ctx.Err() != nil {
		return err
	}
	if use.left != nil {
		use.left()
	}
	if p, ok := h.fallback.(prober); ok {
		return p.Probe(ctx, prompt)
	}
	said, _, err := h.fallback.ProcessMessageWithheld(ctx, prompt, nil, nil)
	return answered(said, err)
}

// unfinishedError is a harness failure that is ErrUnfinished: it reads as
// the failure itself, and is both.
type unfinishedError struct{ err error }

func (e *unfinishedError) Error() string   { return e.err.Error() }
func (e *unfinishedError) Unwrap() []error { return []error{e.err, ErrUnfinished} }

// ErrRanOutOfTime marks a turn that was written and whose time ran out. Its
// session is ended with it: what it says while it closes comes as a late reply,
// before the call returns, and nothing goes on with the message after that.
var ErrRanOutOfTime = errors.New("the turn ran out of time")

// ErrMayHaveActed marks a turn that was cut off, and of which nobody can say
// that it had done nothing.
var ErrMayHaveActed = errors.New("the turn may have acted")

// unsureError is a failure that is ErrMayHaveActed, and reads as itself.
type unsureError struct{ err error }

func (e *unsureError) Error() string   { return e.err.Error() }
func (e *unsureError) Unwrap() []error { return []error{e.err, ErrMayHaveActed} }

// harnessRecords maps a harness turn's tool calls to the records the rest of
// the agent reads.
func harnessRecords(calls []HarnessToolCall) []karmahelper.ToolCallRecord {
	records := make([]karmahelper.ToolCallRecord, 0, len(calls))
	for _, tc := range calls {
		var input map[string]any
		if len(tc.Input) > 0 {
			_ = json.Unmarshal(tc.Input, &input)
		}
		rec := karmahelper.ToolCallRecord{
			Name:  tc.Name,
			Input: input,
		}
		if tc.Failed {
			rec.Result = tools.ToolResult{IsError: true}
			rec.Error = errors.New("tool call failed")
		}
		records = append(records, rec)
	}
	return records
}

// composeHarnessPrompt assembles one turn's text.
//
// The per-turn context goes FIRST and the operator's message last, matching
// where the API path puts it — the model should meet the same material in the
// same order whichever engine is running.
func composeHarnessPrompt(dynamicContext, userMessage string, lent []tools.Tool, withhold map[string]bool) string {
	var b strings.Builder
	if strings.TrimSpace(dynamicContext) != "" {
		b.WriteString(dynamicContext)
		if !strings.HasSuffix(dynamicContext, "\n") {
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if len(withhold) > 0 {
		// Stated, because the harness has its own toolset and cannot have a
		// tool taken away the way the API path can. The real gate is that the
		// withheld KARMAX tools refuse when called; this is the polite warning
		// that saves a wasted attempt.
		names := make([]string, 0, len(withhold))
		for n := range withhold {
			names = append(names, n)
		}
		b.WriteString("WITHHELD ON THIS PASS: " + strings.Join(names, ", ") +
			". Do not attempt them; they will refuse. Finish without them.\n\n")
	}
	if len(lent) > 0 {
		b.WriteString("Extra tools available this turn, via `karmax tool call <name> k=v`:\n")
		for _, t := range lent {
			m := t.Manifest()
			b.WriteString("  - " + m.Name + ": " + firstSentence(m.Description) + "\n")
		}
		b.WriteString("\n")
	}
	b.WriteString(userMessage)
	return b.String()
}

func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, ".\n"); i > 0 {
		return s[:i]
	}
	if len(s) > 120 {
		return s[:120]
	}
	return s
}

// The harness owns its transcript, so compaction is not KARMAX's problem here.
// Reporting true would start a second summarisation of a conversation that is
// already being managed, and reporting a history that then gets replayed is how
// one conversation becomes two.
func (h *harnessBrain) NeedsCompaction() bool { return false }

func (h *harnessBrain) GetHistory() *models.AIChatHistory {
	if h.fallback != nil {
		return h.fallback.GetHistory()
	}
	return &models.AIChatHistory{}
}

func (h *harnessBrain) SetHistory(hist models.AIChatHistory) {
	if h.fallback != nil {
		h.fallback.SetHistory(hist)
	}
}

func (h *harnessBrain) GetTotalTokens() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastTurns
}

func (h *harnessBrain) GetKeepRecent() int {
	if h.fallback != nil {
		return h.fallback.GetKeepRecent()
	}
	return 10
}

func (h *harnessBrain) ResetTokenCount() {
	h.mu.Lock()
	h.lastTurns = 0
	h.mu.Unlock()
	if h.fallback != nil {
		h.fallback.ResetTokenCount()
	}
}

var _ Brain = (*harnessBrain)(nil)

// bareCaller is a brain that can make one call with no history and no tools.
type bareCaller interface {
	Bare(ctx context.Context, system, text string) (string, error)
}

// bare is another circle's turn when its session did not run and the paid API
// is allowed: one call with no history and no tools, told only the context the
// turn itself was given, which is already cut to the circle.
func (h *harnessBrain) bare(ctx context.Context, turn HarnessTurn, dyn, userMessage string, err error) (string, []karmahelper.ToolCallRecord, error) {
	b, ok := h.fallback.(bareCaller)
	if len(turn.ToolCalls) > 0 || !ok || ctx.Err() != nil {
		return "", harnessRecords(turn.ToolCalls), err
	}
	text, berr := b.Bare(ctx, circle.BareSystem, composeHarnessPrompt(dyn, userMessage, nil, nil))
	if berr != nil {
		return "", nil, fmt.Errorf("%w (and the call without a session failed: %v)", err, berr)
	}
	return text, nil, nil
}
