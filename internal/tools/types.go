package tools

import (
	"context"
	"encoding/json"
)

type Tool interface {
	Manifest() ToolManifest
	Execute(ctx context.Context, input map[string]any) (ToolResult, error)
}

type ToolManifest struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	// ReadOnly says the tool only reads: calling it changes nothing and
	// reaches nobody. A turn that failed having called only such tools may
	// run again. Unset, the tool counts as acting.
	ReadOnly bool `json:"read_only,omitempty"`
	// StartsNothing says that no call of the tool can start code, a model, a
	// session, a shell or a phone call that a model speaks in. Only such a tool
	// may be used for somebody other than the operator (internal/toolscope): one
	// that does not say it is the operator's alone. Not part of the API.
	StartsNothing bool `json:"-"`
}

type ToolResult struct {
	Output  any    `json:"output"`
	Error   string `json:"error,omitempty"`
	IsError bool   `json:"is_error"`
}

func ErrorResult(err error) ToolResult {
	return ToolResult{Error: err.Error(), IsError: true}
}

func SuccessResult(output any) ToolResult {
	return ToolResult{Output: output}
}
