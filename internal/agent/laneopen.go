package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// What was left open.
//
// A turn that acted and then failed, or that could only read, leaves a record
// with an id: what was asked, what was sent, and what is open. Every turn of
// the operator's is shown it, in any of their chats and in the app, until it is
// closed: by the turn that dealt with it, or by the first one, finishing late.

const (
	laneOpenState = "open:" // and the id
	laneOpenKept  = 10
	laneOpenFor   = 3 * 24 * time.Hour
	leftCloseName = "left.close"
)

// leaveOpen writes down what a turn left. left names what nobody answered; with
// none there is nothing open.
func (l *lanes) leaveOpen(b *turnBatch, d *turnDid, left []string) {
	if len(left) == 0 {
		return
	}
	id := b.id[:min(8, len(b.id))]
	var gone []string
	l.mu.Lock()
	d.ID, d.Left = id, left
	l.open[id] = d
	for _, o := range oldestFirst(l.open) {
		if len(l.open) > laneOpenKept || l.clock.Now().Sub(o.At) >= laneOpenFor {
			delete(l.open, o.ID)
			gone = append(gone, o.ID)
		}
	}
	raw, _ := json.Marshal(d)
	l.mu.Unlock()
	l.saveState(laneOpenState+id, string(raw))
	for _, id := range gone {
		l.saveState(laneOpenState+id, "")
	}
}

// closeOpen closes a record, and reports whether it was open.
func (l *lanes) closeOpen(id string) (*turnDid, bool) {
	l.mu.Lock()
	d := l.open[id]
	delete(l.open, id)
	var keys []string
	if d != nil {
		// A new record: a turn may be reading the old one.
		for k, ds := range l.did {
			if slices.Contains(ds, d) || slices.ContainsFunc(ds, func(o *turnDid) bool { return o.ID == id }) {
				keys = append(keys, k)
				l.did[k] = slices.DeleteFunc(slices.Clone(ds), func(o *turnDid) bool { return o.ID == id })
			}
		}
	}
	l.mu.Unlock()
	if d == nil {
		return nil, false
	}
	l.saveState(laneOpenState+id, "")
	l.saveDid(keys)
	return d, true
}

// stillOpen are the records a turn of the operator's is to know of, beside
// those in but. Held under mu.
func (l *lanes) stillOpen(but []*turnDid) []*turnDid {
	return slices.DeleteFunc(oldestFirst(l.open), func(d *turnDid) bool {
		return l.clock.Now().Sub(d.At) >= laneOpenFor || slices.ContainsFunc(but, func(o *turnDid) bool { return o.ID == d.ID })
	})
}

func oldestFirst(open map[string]*turnDid) []*turnDid {
	out := make([]*turnDid, 0, len(open))
	for _, d := range open {
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b *turnDid) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func countOpen(ds []*turnDid) (n int) {
	for _, d := range ds {
		if d.ID != "" {
			n++
		}
	}
	return n
}

// readOpen takes up what the last process left open.
func readOpen(state map[string]string, now time.Time) map[string]*turnDid {
	out := map[string]*turnDid{}
	for k, v := range state {
		id, ok := strings.CutPrefix(k, laneOpenState)
		var d turnDid
		if !ok || json.Unmarshal([]byte(v), &d) != nil || now.Sub(d.At) >= laneOpenFor {
			continue
		}
		d.ID = id
		out[id] = &d
	}
	return out
}

// openNote tells a turn of the operator's what is open. all counts what is
// open in the notes before this one too, here what of it came from this chat.
// direct is the operator's own direct chat or the app.
func openNote(open []*turnDid, all, here int, direct bool) string {
	if all == 0 {
		return ""
	}
	var s strings.Builder
	for _, d := range open {
		writeDid(&s, d)
	}
	s.WriteString("## What is open\n\n")
	if all > 1 {
		fmt.Fprintf(&s, "%d things above are open. If you are asked to \"do it\" or to go on and it is not plain which is meant, ask which, and do none of them until you know. ", all)
	} else if here == 1 {
		s.WriteString("\"Do it\" or \"go on\", with nothing else it could mean, is about the open one above. ")
	} else if direct {
		s.WriteString("The open one above came from another chat. \"Do it\" or \"go on\", with nothing else it could mean, may be about it only if your answer first names it and what you are about to do. ")
	} else {
		s.WriteString("The open one above came from another chat. If you are asked to \"do it\" or to go on, ask which is meant, and do nothing until you know. ")
	}
	s.WriteString("When one has been dealt with, or is not wanted any more, call " + leftCloseName + " with its id. Say nothing of them when they are not asked about.\n\n")
	return s.String()
}

// WorkflowTurn begins the id of a turn that is a workflow's question.
const WorkflowTurn = "workflow-ask:"

// laneTurnKey carries the lane's turn a context is of (laneContext).
type laneTurnKey struct{}

// FromSession gives ctx, a call by a session an agent's turns run in, the turn
// that session is on. turn is that turn's context. Without lanes it has none,
// but for a workflow's question, whose sends the workflow must know of. The
// request the turn works on goes with it, for the delegations the call starts.
func FromSession(ctx, turn context.Context) context.Context {
	if req, ok := turn.Value(callersRequestKey{}).(*Request); ok {
		ctx = withCallersRequest(ctx, req)
	}
	if origin, ok := turn.Value(taskOriginKey{}).(builtin.DelegationOrigin); ok {
		ctx = WithTaskOrigin(ctx, origin)
	}
	if id := comms.TurnOf(turn); strings.HasPrefix(id, WorkflowTurn) {
		ctx = comms.WithTurn(ctx, id)
	}
	if b, _ := turn.Value(laneTurnKey{}).(*turnBatch); b != nil {
		return context.WithValue(ctx, laneTurnKey{}, b)
	}
	return ctx
}

// NoteRefused writes down that a call of ctx's turn was refused before it ran:
// it did nothing, so it does not count as the turn having acted.
func NoteRefused(ctx context.Context, tool string) {
	if b, _ := ctx.Value(laneTurnKey{}).(*turnBatch); b != nil {
		b.refusals.add(tool)
	}
}

func (l *lanes) noteRefused(b *turnBatch, tool string) {
	if b != nil {
		b.refusals.add(tool)
	}
}

// refusals are the tools a turn was refused, with how often.
type refusals struct {
	mu sync.Mutex
	n  map[string]int
}

func (r *refusals) add(tool string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.n == nil {
		r.n = map[string]int{}
	}
	r.n[tools.CanonicalName(tool)]++
}

func (r *refusals) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n = nil
}

// without leaves out the calls that were refused. A session only says that a
// call of its failed; that it was refused is on record here.
func (r *refusals) without(calls []karmahelper.ToolCallRecord) []karmahelper.ToolCallRecord {
	r.mu.Lock()
	left := maps.Clone(r.n)
	r.mu.Unlock()
	var out []karmahelper.ToolCallRecord
	for _, c := range calls {
		if c.Refused() {
			continue
		}
		name := strings.TrimPrefix(tools.CanonicalName(c.Name), circle.ToolName(""))
		if (c.Error != nil || c.Result.IsError) && left[name] > 0 {
			left[name]--
			continue
		}
		out = append(out, c)
	}
	return out
}

// callingTurn is the lane turn a tool call belongs to, or nil: a call that
// does not show whose it is, is nobody's.
func (l *lanes) callingTurn(ctx context.Context) *turnBatch {
	if b, _ := ctx.Value(laneTurnKey{}).(*turnBatch); b != nil && b.of == l.a.def.ID {
		return b
	}
	if b := l.currentTurn(); b != nil && comms.TurnOf(ctx) == b.id {
		return b
	}
	return nil
}

type appChatKey struct{}

// appChatNotes is what the operator's app chat is told of what is open.
func (a *Agent) appChatNotes(ctx context.Context) (string, []tools.Tool) {
	l := a.laneSet()
	if in, _ := ctx.Value(appChatKey{}).(bool); !in || l == nil {
		return "", nil
	}
	l.mu.Lock()
	open := l.stillOpen(nil)
	l.mu.Unlock()
	if len(open) == 0 {
		return "", nil
	}
	return "\n" + openNote(open, len(open), 0, true), []tools.Tool{&leftCloseTool{agent: a}}
}

// leftCloseTool closes what a failed turn left open.
type leftCloseTool struct{ agent *Agent }

func (t *leftCloseTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name:        "left.close",
		Description: "Close something an earlier turn left open, by its id, once it has been dealt with or is not wanted any more.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"The id it is shown with"}},"required":["id"]}`),
	}
}

func (t *leftCloseTool) Execute(_ context.Context, input map[string]any) (tools.ToolResult, error) {
	id, _ := input["id"].(string)
	l := t.agent.laneSet()
	if l == nil {
		return tools.ErrorResult(fmt.Errorf("nothing is kept open")), nil
	}
	if _, ok := l.closeOpen(strings.TrimSpace(id)); !ok {
		return tools.ErrorResult(fmt.Errorf("nothing is open with the id %q", id)), nil
	}
	return tools.SuccessResult(map[string]any{"closed": id}), nil
}

// lateReplyIn is late for a lane's turn: a turn given up as failed that then
// finishes leaves nothing open, and whoever was told otherwise is told so.
func (a *Agent) lateReplyIn(in turnInput, late func(HarnessTurn)) func(HarnessTurn) {
	l, b := a.laneSet(), in.batch
	if b == nil || l == nil {
		return late
	}
	end := l.endOf(b)
	return func(t HarnessTurn) {
		if t.Failed {
			// Its session ended with an error: no answer, so it neither settles
			// nor closes anything, cut or not; what it had run is still heard.
			if a.lanesStopped(b) {
				a.markLateActed(in, t)
			}
			late(t)
			return
		}
		if a.lanesStopped(b) {
			a.lateOfCut(in, end, t, late)
			return
		}
		text := strings.TrimSpace(cleanOutboundResponse(t.Text))
		hasOne := !t.TimedOut && text != ""
		if !hasOne || !l.takeWord(end, true, text) {
			l.mu.Lock()
			waits := end.waits
			if !hasOne && !waits && !end.ended {
				end.lateRan = append(end.lateRan, b.refusals.without(harnessRecords(t.ToolCalls))...)
			}
			l.mu.Unlock()
			if waits {
				a.log.Info("a late answer is not said; its messages are to run again", zap.String("turn", b.id))
			}
			t.Failed = true // it answers nobody; what it sent is still reported
			late(t)
			return
		}
		a.sayLate(in, end, t, late)
		l.mu.Lock()
		ended := end.ended // only now has the chat heard it
		l.mu.Unlock()
		if !ended {
			return // told with the turn's failure (closeEnded), or that stands
		}
		d, was := l.closeOpen(b.id[:min(8, len(b.id))])
		if !was {
			return
		}
		a.log.Info("a turn said to have failed has finished", zap.String("turn", b.id))
		l.tellActed(in, in.lead(), "What I said I couldn't finish has finished after all, so nothing of it is left to do:\n• "+strings.Join(d.Left, "\n• "))
	}
}

// lateOfCut is the late answer of a lane's turn that a stop cut. Before the
// turn has returned it is said, and written down as the turn's answer, so the
// next start closes the turn instead of running it again. After, the turn is
// left for the next start, which runs it again: said as well, it would be
// answered twice.
func (a *Agent) lateOfCut(in turnInput, end *turnEnd, t HarnessTurn, late func(HarnessTurn)) {
	l, b := a.laneSet(), in.batch
	if t.Failed {
		a.markLateActed(in, t)
		late(t) // no answer: nothing is written down, and the message stays open
		return
	}
	l.mu.Lock()
	over := b.over
	l.mu.Unlock()
	if over {
		a.log.Info("a cut turn's late answer is not said; the next start runs the turn again", zap.String("turn", b.id))
		return
	}
	if strings.TrimSpace(cleanOutboundResponse(t.Text)) == "" {
		a.markLateActed(in, t) // no answer either
		late(t)
		return
	}
	if !l.takeWord(end, true, strings.TrimSpace(cleanOutboundResponse(t.Text))) {
		t.Failed = true // the turn itself has answered
		late(t)
		return
	}
	a.sayLate(in, end, t, late) // on record as the turn's answer, if it goes (answerFrom)
}

// sayLate says a late answer that has the word. A panic in it is the turn's,
// not the end of the process: the answer is in doubt (spoken).
func (a *Agent) sayLate(in turnInput, end *turnEnd, t HarnessTurn, late func(HarnessTurn)) {
	defer func() {
		if r := recover(); r != nil {
			_ = a.panicked(in.lead(), r)
		}
	}()
	defer a.laneSet().spoken(end)
	late(t)
}

// markLateActed writes down what a cut lane turn's session ran that only its
// late result tells of, as when it acts while it stops: the next start must
// not run the turn again.
func (a *Agent) markLateActed(in turnInput, t HarnessTurn) {
	b := in.batch
	calls := b.refusals.without(harnessRecords(t.ToolCalls))
	if len(calls) == 0 || a.onlyRead(calls) || a.store == nil {
		return
	}
	if err := a.store.MarkBatchActed(b.id, eventIDs(in.events), ranNames(calls)); err != nil {
		a.log.Warn("could not write down what a cut turn ran", zap.String("turn", b.id), zap.Error(err))
	}
}
