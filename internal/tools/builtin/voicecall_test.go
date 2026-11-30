package builtin

import (
	"context"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/voice"
)

type recordingVoice struct {
	to   string
	opts voice.CallOptions
}

func (r *recordingVoice) Name() string { return "test" }
func (r *recordingVoice) Place(_ context.Context, to string, opts voice.CallOptions) error {
	r.to, r.opts = to, opts
	return nil
}

// The voice on a call knows nothing of the conversation that placed it: a
// call says what it is for, and that reaches the integration that rings.
func TestACallCarriesItsPurpose(t *testing.T) {
	p := &recordingVoice{}
	reg := voice.NewRegistry()
	reg.Register(p)
	tool := &VoiceCallTool{Voice: reg}

	res, err := tool.Execute(context.Background(), map[string]any{"to": "15555550101"})
	if err != nil || !res.IsError || !strings.Contains(res.Error, "purpose") {
		t.Fatalf("a call with no purpose was placed: %+v %v", res, err)
	}
	if p.to != "" {
		t.Fatal("the integration rang for a call that was refused")
	}

	res, err = tool.Execute(context.Background(), map[string]any{
		"to": "15555550101", "purpose": "  Tell Priya the review is done and ask whether to merge today.  ", "language": "en-IN"})
	if err != nil || res.IsError {
		t.Fatalf("call: %+v %v", res, err)
	}
	if p.to != "15555550101" || p.opts.Brief != "Tell Priya the review is done and ask whether to merge today." || p.opts.Language != "en-IN" {
		t.Fatalf("placed %q with %+v", p.to, p.opts)
	}
	if !strings.Contains(string(tool.Manifest().Parameters), `"required": ["to", "purpose"]`) {
		t.Error("the tool does not require a purpose")
	}
}
