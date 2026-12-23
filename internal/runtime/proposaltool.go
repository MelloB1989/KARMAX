package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
)

// proposalDecideTool approves or rejects a pending approval on the operator's say-so.
// It is lent only to operator turns (see operatorTurnTools), never registered globally.
type proposalDecideTool struct {
	store  *store.Store
	decide func(id, decision, note, by string) error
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

func (t *proposalDecideTool) Execute(_ context.Context, in map[string]any) (tools.ToolResult, error) {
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
	if err := t.decide(id, decision, note, "operator (whatsapp)"); err != nil {
		return tools.ErrorResult(err), nil
	}
	return tools.SuccessResult(map[string]any{"id": id, "decision": decision, "title": p.Title}), nil
}

// proposalListTool reads the approvals KARMAX has asked for. Unlike deciding
// one, reading them needs no operator turn: a loop or a scheduled job may. A
// turn someone else started may not, for what they say is private.
type proposalListTool struct {
	store *store.Store
	// refuse reports that the call may be for someone who is not the operator.
	refuse func(context.Context) bool
}

func (t *proposalListTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name:        "proposal.list",
		Description: "List approvals KARMAX has asked the operator for, oldest first, with their ids and how long they have waited. Read only, and refused while a turn someone else started is running. Check here before proposing something again.",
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

func (t *proposalListTool) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	if t.refuse == nil || t.refuse(ctx) {
		return tools.ErrorResult(errors.New("approvals are private to the operator, and a turn started by someone else is running or has just timed out; " +
			"do not tell them about approvals. Work for the operator can try again later")), nil
	}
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
		chatID, _ := evt.Payload["channel_id"].(string)
		return chatID != "" && isOperatorChat(evt.AgentID, chatID)
	case "api.chat":
		return true
	}
	return false
}

// operatorTurnTools are the tools only the operator's own turns may hold.
func (rt *KarmaxRuntime) operatorTurnTools(evt bus.Event) []tools.Tool {
	if rt.api == nil || rt.store == nil || !isOperatorTurn(evt, rt.isOperatorChat) {
		return nil
	}
	return []tools.Tool{&proposalDecideTool{store: rt.store, decide: rt.api.DecideProposal}}
}
