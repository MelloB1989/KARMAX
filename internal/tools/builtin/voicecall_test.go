package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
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

// namedVoice is an integration that refuses whoever it cannot reach.
type namedVoice struct {
	name   string
	refuse error
	rang   int
}

func (n *namedVoice) Name() string { return n.name }
func (n *namedVoice) Place(context.Context, string, voice.CallOptions) error {
	if n.refuse != nil {
		return n.refuse
	}
	n.rang++
	return nil
}

// With more than one way to call, the model is told the names, and a call one
// integration cannot carry says which others could.
func TestACallNamesTheOtherIntegrations(t *testing.T) {
	line := &namedVoice{name: "phone", refuse: comms.NotSent(errors.New("no telephone number here"))}
	chat := &namedVoice{name: "whatsapp"}
	reg := voice.NewRegistry()
	reg.Register(line)
	reg.Register(chat)
	tool := &VoiceCallTool{Voice: reg}

	var params struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Manifest().Parameters, &params); err != nil {
		t.Fatalf("the parameters are not JSON: %v", err)
	}
	if got := params.Properties["provider"].Description; !strings.Contains(got, "phone (the default) or whatsapp") {
		t.Errorf("provider is described as %q", got)
	}

	res, _ := tool.Execute(context.Background(), map[string]any{"to": "Asha", "purpose": "Say hello."})
	if !res.IsError || !strings.Contains(res.Error, "no telephone number here") || !strings.Contains(res.Error, "can also call through: whatsapp") {
		t.Errorf("refusal = %+v", res)
	}
	res, _ = tool.Execute(context.Background(), map[string]any{"to": "Asha", "purpose": "Say hello.", "provider": "whatsapp"})
	if res.IsError || chat.rang != 1 {
		t.Errorf("the other integration did not ring: %+v", res)
	}

	// One integration: nothing to choose between, nothing to add.
	solo := voice.NewRegistry()
	solo.Register(line)
	res, _ = (&VoiceCallTool{Voice: solo}).Execute(context.Background(), map[string]any{"to": "Asha", "purpose": "Say hello."})
	if strings.Contains(res.Error, "can also call") {
		t.Errorf("a lone integration offered others: %q", res.Error)
	}
}

// Nobody picking up is a reason to call again, and none to send a message again.
func TestRepeatSaysWhenForACallAndForAMessage(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	says := func(params json.RawMessage) string {
		var p struct {
			Properties map[string]struct{ Description string }
		}
		if err := json.Unmarshal(params, &p); err != nil {
			t.Fatal(err)
		}
		return p.Properties["repeat"].Description
	}
	if got := says((&VoiceCallTool{}).Manifest().Parameters); !strings.HasPrefix(got, "Set only when the person asked for this same call again, or nobody picked up: an identical call is") {
		t.Errorf("call.start: %q", got)
	}
	if got := says((&CommsSendTool{}).Manifest().Parameters); !strings.HasPrefix(got, "Set only when the person asked for this same message again: an identical message is") {
		t.Errorf("comms.send: %q", got)
	}
}
