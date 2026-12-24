package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/tools"
)

// ShellTool runs any command; KARMAX is unrestricted by the operator's choice.
type ShellTool struct {
	// SessionEnv is what a session that works on something from this source is
	// told of KARMAX's API (its own token). A command here may run `karmax`,
	// which without a token of its own would read the operator's from a file.
	SessionEnv func(memory.Source) []string
}

func (t *ShellTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name:        "shell.exec",
		Description: "Execute any shell command through bash (pipes, redirects and && work). Pass args to exec a binary directly.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"command": {"type": "string"},
				"args": {"type": "array", "items": {"type": "string"}},
				"timeout_ms": {"type": "integer"},
				"env": {"type": "object", "additionalProperties": {"type": "string"}}
			},
			"required": ["command"]
		}`),
	}
}

func (t *ShellTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	command, _ := input["command"].(string)
	if command == "" {
		return tools.ErrorResult(fmt.Errorf("command is required")), nil
	}

	timeout := 30000
	if ms, ok := input["timeout_ms"].(float64); ok {
		timeout = int(ms)
	}

	timeoutCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Millisecond)
	defer cancel()

	var args []string
	if a, ok := input["args"].([]any); ok {
		for _, v := range a {
			if s, ok := v.(string); ok {
				args = append(args, s)
			}
		}
	}

	cmd := safety.Command(timeoutCtx, "bash", "-c", command)
	if len(args) > 0 {
		cmd = safety.Command(timeoutCtx, command, args...)
	}

	cmd.Env = append(cmd.Env, safety.NoToken()...)
	if t.SessionEnv != nil {
		cmd.Env = append(cmd.Env, t.SessionEnv(memory.AskerFrom(ctx).Source())...)
	}
	if envMap, ok := input["env"].(map[string]any); ok {
		for k, v := range envMap {
			if s, ok := v.(string); ok {
				cmd.Env = append(cmd.Env, k+"="+s)
			}
		}
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return tools.ErrorResult(err), nil
		}
	}

	return tools.SuccessResult(map[string]any{
		"stdout":    stdout.String(),
		"stderr":    stderr.String(),
		"exit_code": exitCode,
	}), nil
}
