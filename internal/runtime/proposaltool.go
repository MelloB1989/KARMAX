package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// proposalDecideTool approves or rejects a pending approval on the operator's say-so.
// It is lent only to operator turns (see operatorTurnTools), never registered globally.
type proposalDecideTool struct {
	store  *store.Store
	decide func(id, decision, note, by string) error
	said   string    // the message this turn answers
	at     time.Time // when it was written; now if zero
	// show sends the operator an approval with the code to answer by, once, and
	// which all they were shown lately with theirs. Both or neither.
	show   func(store.StoredProposal) error
	which  func(first store.StoredProposal, open []store.StoredProposal) error
	listed bool
	// judge is the decision model, for words that are no plain yes. Nil judges
	// nothing.
	judge func(ctx context.Context, state any, q loopkit.Questions) (*loopkit.Decision, error)
	// unproven is why this turn may decide nothing, "" when it may.
	unproven string
	// work decides a change to the record of work, which only this turn's
	// message can approve (workproposal.go). Nil while the record is off.
	work func(ctx context.Context, id, decision, note string) (string, error)
	// proven refuses a message that is not proven to be the operator's own, for
	// what stays in use long after the yes.
	proven func() error
}

func (t *proposalDecideTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name:        "proposal.decide",
		Description: "Approve or reject a pending approval by its proposal id, exactly as the operator would in the app. Approving runs the proposed action. Use only when the operator, in this very message, clearly says to approve or reject that proposal.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"id": {"type": "string", "description": "The proposal id."},
				"decision": {"type": "string", "enum": ["approve", "reject"]},
				"note": {"type": "string", "description": "Optional note or feedback from the operator."}
			},
			"required": ["id", "decision"]
		}`),
	}
}

func (t *proposalDecideTool) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	id, _ := in["id"].(string)
	decision, _ := in["decision"].(string)
	note, _ := in["note"].(string)
	id = strings.TrimSpace(id)
	if t.unproven != "" {
		return tools.ErrorResult(errors.New(t.unproven)), nil
	}
	if id == "" || (decision != "approve" && decision != "reject") {
		return tools.ErrorResult(fmt.Errorf("id and a decision of approve or reject are required")), nil
	}
	p, err := t.store.GetProposal(id)
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	if p == nil {
		return tools.ErrorResult(fmt.Errorf("no such proposal")), nil
	}
	if p.Status != "pending" {
		return tools.ErrorResult(fmt.Errorf("proposal is already %s", p.Status)), nil
	}
	if p.Kind == api.WorkProposal && t.work != nil {
		done, err := t.work(ctx, id, decision, note)
		if err != nil {
			return tools.ErrorResult(err), nil
		}
		return tools.SuccessResult(map[string]any{"id": id, "decision": decision, "title": p.Title, "done": done}), nil
	}
	if p.Kind == api.HowtoProposal && decision == "approve" {
		if t.proven == nil {
			return tools.ErrorResult(errors.New("nothing was approved: nobody can say who wrote this")), nil
		}
		if err := t.proven(); err != nil {
			return tools.ErrorResult(err), nil
		}
	}
	if err := t.agreed(ctx, *p, decision); err != nil {
		return tools.ErrorResult(err), nil
	}
	if err := t.decide(id, decision, note, byOperatorsChat); err != nil {
		return tools.ErrorResult(err), nil
	}
	return tools.SuccessResult(map[string]any{"id": id, "decision": decision, "title": p.Title}), nil
}

// agreed refuses a decision that the operator's message does not make plain:
// it has to say yes, in their own words, to this approval and no other, and to a
// text they were shown whole. Where it is not plain, they are asked in their
// chat, by code; who asks here is not told the code.
func (t *proposalDecideTool) agreed(ctx context.Context, p store.StoredProposal, decision string) error {
	own, about, err := answerIn(t.store, t.said)
	switch {
	case err != nil:
		return err
	case about != "" && about != p.ID:
		return errors.New("the operator's message replies to another approval, not to this one")
	case decision != "approve":
		return nil
	case own == "":
		return errors.New("the operator's message has no words of their own, so it approves nothing; ask them to write their answer as a new message")
	case agreesTo(approvalCode(shownEvent(p)), own):
		return nil
	}
	said := answerOf(own)
	switch said {
	case saysNo:
		return errors.New("the operator's message says no, or to wait, or asks something, so nothing was approved. Answer it; if they want this approved, they can say yes in a new message")
	case notOwn:
		return errors.New("the operator's message quotes somebody, which approves nothing; ask them to write their answer as a new message")
	}
	shown, err := shownOf(t.store, p)
	if err != nil {
		return err
	}
	// agrees comes last: only a yes that could be to this one is worth a
	// question to the decision model.
	agrees := func() error {
		if said == saysYes || judgedYes(ctx, t.judge, p, own) {
			return nil
		}
		return t.asked("the operator's words are no clear yes to this one, so nothing was approved. ", func() error { return t.show(p) })
	}
	at := cmp.Or(t.at, time.Now())
	late := errors.New("this was raised after the operator's message, so that does not answer it; show it to them and wait for their next message")
	if p.CreatedAt.After(at) {
		return late
	}
	if !shown.Whole {
		return t.asked("a plain yes does not approve this one: the operator was not shown all of it. ", func() error { return t.show(p) })
	}
	if about == p.ID {
		return agrees()
	}
	if !slices.ContainsFunc(shown.At, func(t time.Time) bool { return !t.After(at) }) {
		return late
	}
	if !shown.inMind(at) {
		return t.asked("a plain yes does not approve this one: the operator was shown it more than a day before they wrote. ", func() error { return t.show(p) })
	}
	open, err := shownLately(t.store, at)
	if err != nil {
		return err
	}
	if len(open) > 1 {
		return t.asked("the operator was shown more than one approval in the day before they wrote, so a plain yes approves none of them. ", func() error {
			if t.listed {
				return nil
			}
			err := t.which(p, open)
			t.listed = err == nil
			return err
		})
	}
	return agrees()
}

// asked is why nothing was approved, once the operator is asked in their chat.
func (t *proposalDecideTool) asked(why string, ask func() error) error {
	if t.show == nil {
		return errors.New(why + "They can approve it in the app")
	}
	if err := ask(); err != nil {
		return fmt.Errorf("%s%w; they can approve it in the app", why, err)
	}
	return errors.New(why + "Their chat has a message that says what to answer; wait for that answer")
}

// byOperatorsChat is who decides through proposal.decide.
const byOperatorsChat = "operator (whatsapp)"

// ownWords is the one message an answer is read from. A turn over several of
// the operator's messages has them all in its text, where what one of them
// quotes would pass for their own words, and an earlier yes for a later one.
func ownWords(evt bus.Event) bus.Event {
	own, several := evt.Meta[bus.MetaOwnWords]
	if !several {
		return evt
	}
	evt.Payload = maps.Clone(evt.Payload)
	evt.Payload["content"] = own
	return evt
}

// saidIn is the text of the message a turn answers.
func saidIn(evt bus.Event) string {
	s, _ := evt.Payload["content"].(string)
	return s
}

// writtenAt is when the message a turn answers was written, the turn's start if
// nothing says.
func writtenAt(evt bus.Event) time.Time {
	at := evt.Timestamp
	if in, ok := comms.InboundFromEvent(evt); ok && !in.At.IsZero() && (at.IsZero() || in.At.Before(at)) {
		at = in.At
	}
	if at.IsZero() {
		return time.Now()
	}
	return at
}

// proposalListTool reads the approvals KARMAX has asked for. Their titles and
// summaries are the operator's business, so it is lent like proposal.decide, and
// also to turns no person's message started (see operatorTurnTools).
type proposalListTool struct {
	store *store.Store
	// show is proposalDecideTool's, in the operator's own turns only.
	show func(store.StoredProposal) error
}

// showAtOnce is how many approvals one listing sends to the operator again.
const showAtOnce = 3

func (t *proposalListTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name:        "proposal.list",
		Description: "List approvals KARMAX has asked the operator for, oldest first, with their ids and how long they have waited. Read only. Check here before proposing something again.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"status": {"type": "string", "enum": ["pending", "approved", "rejected", "executed", "failed", "all"], "description": "Default pending."},
				"older_than": {"type": "string", "description": "Only those raised at least this long ago, e.g. '36h' or '7d'."},
				"newer_than": {"type": "string", "description": "Only those raised within this long, e.g. '24h' or '30d'."},
				"limit": {"type": "integer", "description": "Most to return. Default 50, at most 200."}
			}
		}`),
	}
}

func (t *proposalListTool) Execute(_ context.Context, in map[string]any) (tools.ToolResult, error) {
	status, _ := in["status"].(string)
	switch status = strings.ToLower(strings.TrimSpace(status)); status {
	case "":
		status = "pending"
	case "all":
		status = ""
	case "pending", "approved", "rejected", "executed", "failed":
	default:
		return tools.ErrorResult(fmt.Errorf("unknown status %q (use pending, approved, rejected, executed, failed or all)", status)), nil
	}
	now := time.Now()
	before, err := timeAgo(in["older_than"], now)
	if err != nil {
		return tools.ErrorResult(fmt.Errorf("older_than: %w", err)), nil
	}
	after, err := timeAgo(in["newer_than"], now)
	if err != nil {
		return tools.ErrorResult(fmt.Errorf("newer_than: %w", err)), nil
	}
	limit := 50
	if n, _ := in["limit"].(float64); n >= 1 {
		limit = int(math.Min(n, 200))
	}
	found, total, err := t.store.ProposalsByAge(status, before, after, limit)
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	rows, sent := make([]map[string]any, 0, len(found)), 0
	for _, p := range found {
		row := map[string]any{
			"id": p.ID, "status": p.Status, "title": p.Title, "summary": clipRunes(p.Summary, 300),
			"created_at": p.CreatedAt.Format(time.RFC3339), "age": roughAge(now.Sub(p.CreatedAt)),
		}
		if p.Kind != "" {
			row["kind"] = p.Kind
		}
		if p.DecidedAt != nil {
			row["decided_at"] = p.DecidedAt.Format(time.RFC3339)
		}
		if p.Status == "pending" && p.Kind != api.WorkProposal {
			shown, err := shownOf(t.store, p)
			if err != nil {
				return tools.ErrorResult(err), nil
			}
			if !shown.Whole {
				row["needs_code"] = "a plain yes does not approve it; the operator answers with the code in the message about it"
				if !shown.Asked && len(shown.At) > 0 && t.show != nil && sent < showAtOnce && t.show(p) == nil {
					sent++
				}
			} else if !shown.inMind(now) {
				row["needs_reply"] = "a plain yes does not approve it, since it was shown over a day ago; the operator replies to its message, or answers by its code"
			}
		}
		rows = append(rows, row)
	}
	return tools.SuccessResult(map[string]any{"total": total, "shown": len(rows), "proposals": rows}), nil
}

// timeAgo reads a duration such as "36h" or "7d" as that long before now. No
// value is the zero time: no bound.
func timeAgo(v any, now time.Time) (time.Time, error) {
	s, _ := v.(string)
	if s = strings.TrimSpace(s); s == "" {
		return time.Time{}, nil
	}
	var d time.Duration
	var err error
	if days, ok := strings.CutSuffix(s, "d"); ok {
		var n float64
		n, err = strconv.ParseFloat(days, 64)
		d = time.Duration(n * float64(24*time.Hour))
	} else {
		d, err = time.ParseDuration(s)
	}
	if err != nil || d <= 0 {
		return time.Time{}, fmt.Errorf("could not read %q as a duration: use forms like '36h' or '7d'", s)
	}
	return now.Add(-d), nil
}

func roughAge(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}

// isOperatorTurn is the deterministic gate: only a message the operator sent,
// or the app. A message that names no chat holds no rights either.
func isOperatorTurn(evt bus.Event, fromOperator func(bus.Event) bool) bool {
	if evt.Kind == bus.EventCommsMessage {
		if chatID, _ := evt.Payload["channel_id"].(string); chatID == "" {
			return false
		}
	}
	return fromOperator(evt)
}

// startedByNobody reports a turn that no message from a person began: a timer, a
// job, an alarm. A workflow's turn may be answering someone, so it is not one.
func startedByNobody(evt bus.Event) bool {
	if evt.Kind == bus.EventCommsMessage {
		return false
	}
	if loop, _ := evt.Payload["loopkit"].(string); loop != "" {
		return false
	}
	_, talking := bus.ConversationOf(evt)
	return !talking
}

// operatorTurnTools are the tools held only by the operator's own turns and,
// for reading approvals, by turns nobody's message started.
func (rt *KarmaxRuntime) operatorTurnTools(evt bus.Event) []tools.Tool {
	if rt.api == nil || rt.store == nil {
		return nil
	}
	list := &proposalListTool{store: rt.store}
	if isOperatorTurn(evt, rt.fromOperator) {
		evt = ownWords(evt)
		proven := func() error { return rt.provenOperator(evt) }
		decide := &proposalDecideTool{store: rt.store, decide: rt.api.DecideProposal, said: saidIn(evt), at: writtenAt(evt), proven: proven}
		if rt.mirror != nil {
			decide.show, list.show, decide.which = rt.mirror.askByCode, rt.mirror.askByCode, rt.mirror.askWhich
		}
		decide.judge, decide.unproven = rt.decide, rt.senderUnproven(evt)
		if asks := rt.workAsks(); asks != nil {
			decide.work = func(ctx context.Context, id, decision, note string) (string, error) {
				return asks.decide(ctx, evt, id, decision, note)
			}
		}
		lent := []tools.Tool{decide, list}
		if rt.people.Mode() != identity.ModeOff {
			lent = append(lent, &peopleConfirmTool{store: rt.store})
		}
		return lent
	}
	if startedByNobody(evt) {
		return []tools.Tool{list}
	}
	return nil
}
