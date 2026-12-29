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
	// NotesReads says that the tool itself notes for the turn (memory.Saw, or a
	// memory.Reader) where all that it gives back was said or written, or that
	// it gives back nothing of anybody's. After any other tool the turn has read
	// something of which it is not known where it is from (Run), so that no note
	// it saves passes for its own chat's. Not part of the API.
	NotesReads bool `json:"-"`
	// LogsOnly names the fields of the input that go into the event log. Of
	// every other field only the size does. Unset, the whole input goes there:
	// a tool whose input is a page or a file sets it. Not part of the API.
	LogsOnly []string `json:"-"`
}

type ToolResult struct {
	Output  any    `json:"output"`
	Error   string `json:"error,omitempty"`
	IsError bool   `json:"is_error"`

	cause error
}

func ErrorResult(err error) ToolResult {
	return ToolResult{Error: err.Error(), IsError: true, cause: err}
}

// Cause is the error an ErrorResult was made of, for code that asks what kind
// it is. Its words are not masked as Error's are, so they are never shown.
func (r ToolResult) Cause() error { return r.cause }

func SuccessResult(output any) ToolResult {
	return ToolResult{Output: output}
}
