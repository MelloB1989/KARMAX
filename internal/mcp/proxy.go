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
		if err := fsscope.CheckFiles(input, false); err != nil {
			return tools.ErrorResult(err), nil
		}
	}
	return p.bridge.CallTool(ctx, p.serverID, p.toolName, input)
}

// sendingName is a server's tool that sends something, going by its name.
var sendingName = regexp.MustCompile(`(?i)upload|attach|send|share|post`)
