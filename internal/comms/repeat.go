package comms

import (
	"context"
	"encoding/json"
	"strings"
)

// SendingTools is every tool that writes to somebody through the send guard.
// Each takes "repeat" (and why) while the guard is on: RepeatParam adds it to
// the tool's parameters and AskedAgain reads it.
var SendingTools = map[string]bool{
	"comms.send":             true,
	"call.start":             true,
	"email.send":             true,
	"whatsapp_send_message":  true,
	"gchat.send":             true,
	"gmail.send":             true,
	"gmail.reply":            true,
	"gcal.create":            true,
	"slack.send_as_operator": true,
	"slack.post":             true,
	"github.reply":           true,
	"github.review":          true,
	"github.comment":         true,
	"google.mail.send":       true,
	"google.chat.post":       true,
	"google.calendar.create": true,
}

// sendingTool also knows a connector's second account ("github.comment@work").
func sendingTool(name string) bool {
	base, _, _ := strings.Cut(name, "@")
	return SendOnce() && SendingTools[base]
}

// RepeatParam is a tool's parameters with the repeat flag, for a sending tool
// while the guard is on; otherwise the parameters as they are.
func RepeatParam(tool string, params json.RawMessage) json.RawMessage {
	if !sendingTool(tool) {
		return params
	}
	var schema map[string]any
	if json.Unmarshal(params, &schema) != nil || schema == nil {
		return params
	}
	props, _ := schema["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
	}
	when, what := "the person asked for this same message again", "message"
	if tool == "call.start" {
		when, what = "the person asked for this same call again, or nobody picked up", "call"
	}
	props["repeat"] = map[string]any{"type": "boolean",
		"description": "Set only when " + when + ": an identical " + what + " is otherwise refused as a double. It does not repeat a send whose outcome is unknown; the refusal of that one says what the operator has to reply."}
	props["repeat_reason"] = map[string]any{"type": "string", "description": "With repeat: who asked for it again, and why."}
	schema["properties"] = props
	raw, err := json.Marshal(schema)
	if err != nil {
		return params
	}
	return raw
}

// AskedAgain reads the repeat flag of a sending tool's input: ctx marked as a
// repeat with its reason, and the input without the flag.
func AskedAgain(ctx context.Context, tool string, in map[string]any) (context.Context, map[string]any) {
	if !sendingTool(tool) {
		return ctx, in
	}
	if again, _ := in["repeat"].(bool); again {
		why, _ := in["repeat_reason"].(string)
		ctx = WithRepeatFor(ctx, why)
	}
	rest := make(map[string]any, len(in))
	for k, v := range in {
		if k != "repeat" && k != "repeat_reason" {
			rest[k] = v
		}
	}
	return ctx, rest
}

type repeatKey struct{}

// WithRepeat marks every send under ctx as asked for again on purpose.
func WithRepeat(ctx context.Context) context.Context { return WithRepeatFor(ctx, "") }

// WithRepeatFor is WithRepeat with who asked for it and why, which the ledger
// keeps.
func WithRepeatFor(ctx context.Context, why string) context.Context {
	return context.WithValue(ctx, repeatKey{}, "asked again: "+strings.TrimSpace(why))
}

// RepeatOf reports whether ctx carries WithRepeat.
func RepeatOf(ctx context.Context) bool {
	_, ok := ctx.Value(repeatKey{}).(string)
	return ok
}

// repeatReason is what the ledger keeps of a repeat: the reason given, or the
// turn that asked for it.
func repeatReason(ctx context.Context) string {
	why, _ := ctx.Value(repeatKey{}).(string)
	why = strings.TrimSpace(strings.TrimPrefix(why, "asked again:"))
	if why == "" {
		why = "no reason given"
	}
	if t := TurnOf(ctx); t != "" {
		why += " (turn " + t + ")"
	}
	return clipText(why, 300)
}
