package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/tools"
)

// AppNotifyTool sends a notification to any person of the fleet, through
// fleetd: it knows who they are, keeps their inboxes and reaches their devices.
type AppNotifyTool struct {
	URL   string // fleetd's API
	Token string // its full token
}

func (t *AppNotifyTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		// Without StartsNothing it is the operator's alone: it sends with the full
		// token, and anybody else has their own right for that (notify.send).
		Name: "app.notify",
		Description: "Send a notification to a person who uses the fleet's phone app, by their name, email or login. It is kept in their inbox in the app and shown on their devices. " +
			"The answer says whether it went to their devices or is in the inbox only. When several people fit the name nothing is sent and you get them back: ask which one is meant, never guess, and send it to that login. " +
			"The title may be shown on a locked phone and passes through other companies' servers, so put nothing private in it: that goes in the body. For the operator themselves use app.push.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"to": {"type": "string", "description": "WHO: a login, an email, or a name"},
				"title": {"type": "string", "description": "What it is about, at most 120 characters"},
				"body": {"type": "string", "description": "The message itself"},
				"link": {"type": "string", "description": "Optional: a path of the app ('/intent/7') or an https address that a tap opens"}
			},
			"required": ["to", "title"]
		}`),
	}
}

func (t *AppNotifyTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	in := map[string]string{}
	for _, k := range []string{"to", "title", "body", "link"} {
		in[k], _ = input[k].(string)
	}
	if strings.TrimSpace(in["to"]) == "" || strings.TrimSpace(in["title"]) == "" {
		return tools.ErrorResult(fmt.Errorf("to and title are required")), nil
	}
	b, err := json.Marshal(in)
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 70*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.URL, "/")+"/v1/notifications/send", bytes.NewReader(b))
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+t.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return tools.ErrorResult(fmt.Errorf("fleetd does not answer, so it is not known whether this was sent: %w", err)), nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return tools.ErrorResult(fmt.Errorf("fleetd answered %d with no JSON", resp.StatusCode)), nil
	}
	if resp.StatusCode != http.StatusOK {
		return tools.ErrorResult(fmt.Errorf("fleetd: %v", out["error"])), nil
	}
	if out["outcome"] != "sent" {
		return tools.ErrorResult(fmt.Errorf("%v", out["text"])), nil
	}
	return tools.SuccessResult(out), nil
}
