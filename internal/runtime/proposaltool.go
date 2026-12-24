package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
)

// proposalDecideTool approves or rejects a pending approval on the operator's say-so.
// It is lent only to operator turns (see operatorTurnTools), never registered globally.
type proposalDecideTool struct {
	store  *store.Store
	decide func(id, decision, note, by string) error
	said   string // the message this turn answers
	// work decides a change to the record of work, which only this turn's
	// message can approve (workproposal.go). Nil while the record is off.
	work func(ctx context.Context, id, decision, note string) (string, error)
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
	if err := t.showed(*p, decision); err != nil {
		return tools.ErrorResult(err), nil
	}
	if err := t.decide(id, decision, note, "operator (whatsapp)"); err != nil {
		return tools.ErrorResult(err), nil
	}
	return tools.SuccessResult(map[string]any{"id": id, "decision": decision, "title": p.Title}), nil
}

// showed refuses a yes to an approval on the hard floor, or not known to be off
// it, that the operator was shown a part of only, unless they name its code.
func (t *proposalDecideTool) showed(p store.StoredProposal, decision string) error {
	if decision != "approve" || p.Floor == store.FloorOff {
		return nil
	}
	if p.Floor == store.FloorClassified {
		p.Floor = "" // found out while it was announced, so not in the message
	}
	ev := builtin.ApprovalEvent(p, "")
	if _, cut := approvalText(ev, mirrorApprovalLimit); !cut || agreesTo(approvalCode(ev), t.said) {
		return nil
	}
	return fmt.Errorf("the operator was shown a part of this approval only, so a yes is not enough. Ask them to read the whole text, in the app or here, "+
		"and then to write exactly: yes %s", approvalCode(ev))
}

// saidIn is the text of the message a turn answers.
func saidIn(evt bus.Event) string {
	s, _ := evt.Payload["content"].(string)
	return s
}

// proposalListTool reads the approvals KARMAX has asked for. Their titles and
// summaries are the operator's business, so it is lent like proposal.decide, and
// also to turns no person's message started (see operatorTurnTools).
type proposalListTool struct{ store *store.Store }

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
	rows := make([]map[string]any, 0, len(found))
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

// isOperatorTurn is the deterministic gate: only the operator's own chat or the app.
func isOperatorTurn(evt bus.Event, isOperatorChat func(agentID, chatID string) bool) bool {
	switch evt.Kind {
	case bus.EventCommsMessage:
		// A channel that checks no token takes any chat id a caller writes.
		if unverified, _ := evt.Payload[comms.PayloadSenderUnverified].(bool); unverified {
			return false
		}
		chatID, _ := evt.Payload["channel_id"].(string)
		return chatID != "" && isOperatorChat(evt.AgentID, chatID)
	case "api.chat":
		return true
	}
	return false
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
	if isOperatorTurn(evt, rt.isOperatorChat) {
		decide := &proposalDecideTool{store: rt.store, decide: rt.api.DecideProposal, said: saidIn(evt)}
		if asks := rt.workAsks(); asks != nil {
			decide.work = func(ctx context.Context, id, decision, note string) (string, error) {
				return asks.decide(ctx, evt, id, decision, note)
			}
		}
		return []tools.Tool{decide, list}
	}
	if startedByNobody(evt) {
		return []tools.Tool{list}
	}
	return nil
}
