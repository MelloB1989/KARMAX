package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/voice"
)

// Calling somebody and actually talking to them.
//
// The integration holds the call and every byte of audio; the brain decides the
// words. This tool only chooses WHO to ring and through WHICH integration —
// WhatsApp today, whatever registers tomorrow — which is the whole point of the
// registry: adding a voice integration must not mean touching this file.

// VoiceCallTool starts a spoken conversation through a registered integration.
type VoiceCallTool struct {
	Voice *voice.Registry
}

// providerHelp says which integrations a call can go through, once there is a choice.
func (t *VoiceCallTool) providerHelp() string {
	const base = "Which voice integration to call through. Omit for the default."
	if t.Voice == nil {
		return base
	}
	names := t.Voice.Names()
	if len(names) < 2 {
		return base
	}
	return "Which voice integration to call through: " + names[0] + " (the default) or " +
		strings.Join(names[1:], ", ") + ". Omit for the default."
}

func (t *VoiceCallTool) Manifest() tools.ToolManifest {
	providerHelp, _ := json.Marshal(t.providerHelp())
	return tools.ToolManifest{
		Name: "call.start",
		Description: "Ring somebody and TALK to them — a live two-way conversation, not a recorded " +
			"message. Use it when speaking is genuinely better than messaging: something urgent, or the " +
			"operator asked you to call. A phone call interrupts, so prefer comms.send otherwise. " +
			"The voice on the call is a separate, fast model that knows nothing of this conversation: " +
			"everything it should say, ask and bring back goes in `purpose`.",
		Parameters: comms.RepeatParam("call.start", json.RawMessage(strings.Replace(`{
			"type": "object",
			"properties": {
				"to": {"type": "string", "description": "Who to call: phone number, JID, or contact name."},
				"purpose": {"type": "string", "description": "Why you are calling, written for the voice that will speak: who it is calling for, what to tell them, each question to ask, and what to do with the answers (for example: relay them with orchestrator.send). It opens the call from this, so a call without it has nothing to say."},
				"provider": {"type": "string", "description": PROVIDER_HELP},
				"language": {"type": "string", "description": "Speech language, e.g. 'en-IN' or 'hi-IN'. Defaults to en-IN."},
				"voice": {"type": "string", "description": "Speaker voice. Omit for the default."},
				"ring_for_seconds": {"type": "integer", "description": "How long to ring before giving up."}
			},
			"required": ["to", "purpose"]
		}`, "PROVIDER_HELP", string(providerHelp), 1))),
	}
}

func (t *VoiceCallTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	ctx, input = comms.AskedAgain(ctx, "call.start", input)
	to, _ := input["to"].(string)
	if strings.TrimSpace(to) == "" {
		return tools.ErrorResult(fmt.Errorf("say who to call")), nil
	}
	if t.Voice == nil {
		return tools.ErrorResult(fmt.Errorf("voice calling is not available on this instance")), nil
	}
	purpose, _ := input["purpose"].(string)
	if strings.TrimSpace(purpose) == "" {
		return tools.ErrorResult(fmt.Errorf("say what the call is for (purpose): the voice on the call knows nothing of this conversation, " +
			"and a call with no purpose answers \"hello?\" with nothing")), nil
	}
	provider, _ := input["provider"].(string)
	opts := voice.CallOptions{Brief: strings.TrimSpace(purpose)}
	if v, ok := input["language"].(string); ok {
		opts.Language = strings.TrimSpace(v)
	}
	if v, ok := input["voice"].(string); ok {
		opts.Voice = strings.TrimSpace(v)
	}
	if n, ok := numberArg(input["ring_for_seconds"]); ok && n > 0 {
		opts.RingFor = int(n)
	}
	if err := t.Voice.Place(ctx, provider, strings.TrimSpace(to), opts); err != nil {
		// A call one integration cannot carry may be one another can. One that
		// rang, or may have, is not to be tried on another line.
		if names := t.Voice.Names(); len(names) > 1 && comms.DidNotSend(err) && !errors.Is(err, comms.ErrDuplicateSend) {
			tried := strings.ToLower(strings.TrimSpace(provider))
			if tried == "" {
				tried = names[0]
			}
			var others []string
			for _, n := range names {
				if n != tried {
					others = append(others, n)
				}
			}
			err = fmt.Errorf("%w (tried through %s; this instance can also call through: %s)", err, tried, strings.Join(others, ", "))
		}
		return tools.ErrorResult(err), nil
	}
	return tools.SuccessResult(map[string]any{
		"status": "ringing",
		"to":     to,
		"note": "they will hear you when they answer; the conversation runs until either side hangs up. " +
			"whatsapp_end_call ends it from here.",
	}), nil
}
