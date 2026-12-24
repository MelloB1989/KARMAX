package comms

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// SendingTools is every tool that writes to somebody through the send guard.
// Each takes "repeat" (and why) while the guard is on: RepeatParam adds it to
// the tool's parameters and AskedAgain reads it.
var SendingTools = map[string]bool{
	"comms.send":             true,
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
	props["repeat"] = map[string]any{"type": "boolean",
		"description": "Set only when the person asked for this same message again, or wants it sent although an earlier try may have arrived: an identical message is otherwise refused as a double."}
	props["repeat_reason"] = map[string]any{"type": "string", "description": "With repeat: who asked for it again, and why."}
	props["operator_words"] = map[string]any{"type": "string",
		"description": "With repeat, after a send whose outcome is unknown: the operator's own whole sentence asking for it again, copied exactly from the message this turn answers. They are checked."}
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
		words, _ := in["operator_words"].(string)
		ctx = context.WithValue(WithRepeatFor(ctx, why), quotedKey{}, words)
	}
	rest := make(map[string]any, len(in))
	for k, v := range in {
		if k != "repeat" && k != "repeat_reason" && k != "operator_words" {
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

// quotedKey holds the words a repeat says the operator asked with.
type quotedKey struct{}

// Said is a message of the operator's own.
type Said struct {
	Text string
	At   time.Time
}

type saidKey struct{}

// WithOperatorSaid gives the sends under ctx the operator's messages the
// running turn answers. The caller vouches for them: sent by the operator, in
// a direct chat or the app. Never taken from a tool's input.
func WithOperatorSaid(ctx context.Context, said []Said) context.Context {
	return context.WithValue(ctx, saidKey{}, said)
}

// askedInWords reports whether the operator asked for a repeat after a lost
// send: the words quoted for it are a whole sentence, or all, of a message of
// theirs that this turn answers, sent after it. A part of a sentence may say
// the opposite ("do not send it again"), and a line they quoted is somebody
// else's: neither counts.
func askedInWords(ctx context.Context, lost time.Time) bool {
	quoted, _ := ctx.Value(quotedKey{}).(string)
	want := strings.Join(sentences(quoted), " ")
	if want == "" {
		return false
	}
	said, _ := ctx.Value(saidKey{}).([]Said)
	for _, s := range said {
		if !s.At.After(lost) {
			continue
		}
		var own []string
		for _, line := range strings.Split(s.Text, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), ">") {
				own = append(own, sentences(line)...)
			}
		}
		if strings.Join(own, " ") == want {
			return true
		}
		for _, one := range own {
			if one == want {
				return true
			}
		}
	}
	return false
}

// sentences is a line's sentences, in lower case, without the marks that end
// them and with single spaces.
func sentences(line string) (out []string) {
	const ends = ".!?…।"
	var words []string
	for _, w := range strings.Fields(strings.ToLower(line)) {
		bare := strings.TrimRight(w, ends)
		if bare != "" {
			words = append(words, bare)
		}
		if bare != w && len(words) > 0 {
			out, words = append(out, strings.Join(words, " ")), nil
		}
	}
	if len(words) > 0 {
		out = append(out, strings.Join(words, " "))
	}
	return out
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
