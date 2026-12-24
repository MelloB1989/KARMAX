package mcp

import (
	"context"
	"regexp"

	"github.com/MelloB1989/karmax/internal/fsscope"
	"github.com/MelloB1989/karmax/internal/tools"
)

type MCPToolProxy struct {
	bridge   *MCPBridge
	serverID string
	toolName string
	manifest tools.ToolManifest
}

func (p *MCPToolProxy) Manifest() tools.ToolManifest {
	return p.manifest
}

func (p *MCPToolProxy) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	if sendingName.MatchString(p.toolName) {
		if err := checkFiles(ctx, input); err != nil {
			return tools.ErrorResult(err), nil
		}
	}
	return p.bridge.CallTool(ctx, p.serverID, p.toolName, input)
}

// sendingName is a server's tool that sends something, going by its name.
var sendingName = regexp.MustCompile(`(?i)upload|attach|send|share|post`)

// checkFiles holds every file a sending tool's input names to fsscope's check.
func checkFiles(ctx context.Context, v any) error {
	switch x := v.(type) {
	case string:
		if !fsscope.IsFile(x) {
			return nil
		}
		f, _, err := fsscope.OpenToSend(ctx, x)
		if err == nil {
			f.Close()
		}
		return err
	case map[string]any:
		for _, e := range x {
			if err := checkFiles(ctx, e); err != nil {
				return err
			}
		}
	case []any:
		for _, e := range x {
			if err := checkFiles(ctx, e); err != nil {
				return err
			}
		}
	}
	return nil
}
