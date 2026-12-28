package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/clock"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/scheduler"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/google/uuid"
)

type SchedulerTool struct {
	Scheduler *scheduler.Scheduler
	// Clock runs the one-shot delays; the scheduler only knows recurring jobs.
	Clock   *clock.Clock
	AgentID string
}

func (t *SchedulerTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name:        "scheduler.add",
		NotesReads:  true,
		Description: "Schedule a task to run at a future time. Use this when the user asks you to do something later, in N minutes, at a specific time, or on a recurring schedule. The payload will be delivered back to you as an event.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"name": {"type": "string", "description": "Short name for the scheduled task"},
				"delay_minutes": {"type": "integer", "description": "Run after this many minutes from now (for one-shot delays). Use this OR cron, not both."},
				"at": {"type": "string", "description": "Run once at this time, RFC3339 with the offset, e.g. '2027-03-03T09:00:00+05:30'. Use this for a reminder on a date. Use this OR delay_minutes OR cron."},
				"cron": {"type": "string", "description": "Cron expression for recurring tasks (e.g. '*/5 * * * *' for every 5 mins, '0 9 * * *' for daily at 9am). Use this OR delay_minutes, not both. A cron that names one day of one month comes back every year: for a single run use at."},
				"yearly": {"type": "boolean", "description": "Required with a cron that names one day of one month: true says that it is meant to come back every year (a birthday, a renewal)."},
				"payload": {"type": "string", "description": "JSON payload describing what to do when the task fires. This will be delivered back to you as an event."}
			},
			"required": ["name", "payload"]
		}`),
	}
}

func (t *SchedulerTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	name, _ := input["name"].(string)
	payloadStr, _ := input["payload"].(string)
	delayMin, _ := input["delay_minutes"].(float64)
	cronExpr, _ := input["cron"].(string)

	if name == "" {
		return tools.ToolResult{IsError: true, Error: "name is required"}, nil
	}

	var payload map[string]any
	if payloadStr != "" {
		json.Unmarshal([]byte(payloadStr), &payload)
	}
	if payload == nil {
		payload = map[string]any{"task": name}
	}
	payload = circle.Carry(ctx, memory.CarrySource(ctx, payload))

	// AgentID is bound per-agent (bindAgentTools). An unbound instance would
	// schedule jobs that fire to a nonexistent agent and vanish, so refuse.
	agentID := t.AgentID
	if agentID == "" {
		return tools.ToolResult{IsError: true, Error: "scheduler tool is not bound to an agent"}, nil
	}

	at, _ := input["at"].(string)
	at = strings.TrimSpace(at)
	if at != "" && (cronExpr != "" || delayMin > 0) {
		return tools.ToolResult{IsError: true, Error: "give one of at, delay_minutes and cron"}, nil
	}
	if at != "" || cronExpr == "" && delayMin > 0 {
		if t.Clock == nil {
			return tools.ToolResult{IsError: true, Error: "timers are not available on this instance"}, nil
		}
		fireAt := time.Now().Add(time.Duration(delayMin * float64(time.Minute)))
		if at != "" {
			var err error
			if fireAt, err = whenToFire(map[string]any{"at": at}); err != nil {
				return tools.ToolResult{IsError: true, Error: err.Error()}, nil
			}
			if !fireAt.After(time.Now()) {
				return tools.ToolResult{IsError: true, Error: at + " is not in the future"}, nil
			}
		}
		timer := scheduler.OneShot(agentID, name, payload, fireAt)
		if err := t.Clock.Arm(timer); err != nil {
			return tools.ToolResult{IsError: true, Error: fmt.Sprintf("failed to schedule: %v", err)}, nil
		}
		return tools.ToolResult{Output: map[string]any{
			"job_id":  timer.ID,
			"name":    name,
			"status":  "scheduled",
			"runs_at": fireAt.Format(time.RFC3339),
			"message": fmt.Sprintf("Task '%s' scheduled to run once", name),
		}}, nil
	}

	job := scheduler.ScheduledJob{
		ID:      uuid.New().String(),
		Name:    name,
		AgentID: agentID,
		Payload: payload,
		Enabled: true,
	}

	if cronExpr != "" {
		job.Cron = cronExpr
	} else {
		return tools.ToolResult{IsError: true, Error: "one of at, delay_minutes and cron is required"}, nil
	}

	message := fmt.Sprintf("Task '%s' scheduled successfully", name)
	if scheduler.PinnedToOneDate(job.Cron) {
		if yearly, _ := input["yearly"].(bool); !yearly {
			return tools.ToolResult{IsError: true, Error: "nothing was scheduled: this cron names one date, so it comes back every year. " +
				"For a single run use at (e.g. '2027-03-03T09:00:00+05:30'); if every year is meant, call again with yearly: true"}, nil
		}
		job.Mark = scheduler.MarkYearly
		message += "; it runs every year on that date"
	}
	if err := t.Scheduler.AddJob(job); err != nil {
		return tools.ToolResult{IsError: true, Error: fmt.Sprintf("failed to schedule: %v", err)}, nil
	}

	result := map[string]any{
		"job_id":  job.ID,
		"name":    job.Name,
		"cron":    job.Cron,
		"status":  "scheduled",
		"message": message,
	}

	return tools.ToolResult{Output: result}, nil
}
