package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"runtime"

	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/tools"
)

type NotifyTool struct{}

func (t *NotifyTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "notify.send", StartsNothing: true, NotesReads: true,
		Description: "Send a desktop notification",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"title": {"type": "string"},
				"body": {"type": "string"},
				"urgency": {"type": "string", "enum": ["low", "normal", "critical"]}
			},
			"required": ["title", "body"]
		}`),
	}
}

func (t *NotifyTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	title, _ := input["title"].(string)
	body, _ := input["body"].(string)
	urgency, _ := input["urgency"].(string)

	if title == "" || body == "" {
		return tools.ErrorResult(fmt.Errorf("title and body are required")), nil
	}
	if urgency == "" {
		urgency = "normal"
	}

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "linux":
		cmd = safety.Command(ctx, "notify-send", "-u", urgency, "--", title, body)
	case "darwin":
		cmd = safety.Command(ctx, "osascript", macNotification(title, body)...)
	default:
		return tools.SuccessResult(map[string]any{
			"sent":    false,
			"message": "desktop notifications not supported on " + runtime.GOOS,
		}), nil
	}

	if err := cmd.Run(); err != nil {
		return tools.ErrorResult(err), nil
	}

	return tools.SuccessResult(map[string]any{"sent": true}), nil
}

// macNotification is osascript's arguments for a notification. The words are
// arguments to the script and never part of it: AppleScript can run a shell.
// The "--" keeps words that begin with a dash from being read as options.
func macNotification(title, body string) []string {
	return []string{
		"-e", "on run argv",
		"-e", "display notification (item 1 of argv) with title (item 2 of argv)",
		"-e", "end run",
		"--", body, title,
	}
}
