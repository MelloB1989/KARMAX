package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/tools"
)

// ChatSender is the WhatsApp channel as the send tool sees it.
type ChatSender interface {
	// SendReplying sends text, quoting replyTo when set, paced and in the chat's
	// order, and returns what wacli answered (JSON, nil if it said nothing).
	SendReplying(ctx context.Context, target, content, replyTo string) ([]byte, error)
	// Exclusive runs fn holding the target chat's turn.
	Exclusive(ctx context.Context, target string, fn func(context.Context) error) error
}

// RouteWhatsAppSend makes wacli's whatsapp_send_message go through the
// channel, so a reply to another person from the agent or a workflow is paced
// and ordered like any other, instead of talking to wacli directly and landing
// in the middle of a paced send.
//
//   - Text, quoted (reply_to) or not, goes through the channel: resolved, paced
//     when it is a conversation with one other person, in the chat's order, and
//     answered with wacli's own result — ok, resolved_to and the message record
//     with its id — so edit, delete and reply_to still have what they need.
//   - A send with media is not a conversation: the wacli tool makes it, holding
//     the chat's turn (ordered with the text around it) and instant.
//   - A recipient that does not resolve is left to the wacli tool to explain,
//     in its own words, before anything is sent.
func RouteWhatsAppSend(in []tools.Tool, ch ChatSender) []tools.Tool {
	out := make([]tools.Tool, 0, len(in))
	for _, t := range in {
		if t.Manifest().Name == "whatsapp_send_message" {
			t = &routedSend{inner: t, ch: ch}
		}
		out = append(out, t)
	}
	return out
}

type routedSend struct {
	inner tools.Tool
	ch    ChatSender
}

func (r *routedSend) Manifest() tools.ToolManifest { return r.inner.Manifest() }

func (r *routedSend) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	str := func(k string) string { s, _ := input[k].(string); return strings.TrimSpace(s) }
	to, text := str("to"), str("text")
	if to == "" {
		return r.inner.Execute(ctx, input)
	}
	if str("media") != "" || text == "" {
		var res tools.ToolResult
		var innerErr error
		err := r.ch.Exclusive(ctx, to, func(ctx context.Context) error {
			res, innerErr = r.inner.Execute(ctx, input)
			return nil
		})
		if err != nil {
			return r.inner.Execute(ctx, input) // unresolved: the tool says why
		}
		return res, innerErr
	}
	rawText, _ := input["text"].(string) // as given: not trimmed
	answer, err := r.ch.SendReplying(ctx, to, rawText, str("reply_to"))
	var unresolved *comms.UnresolvedTargetError
	var ambiguous *comms.AmbiguousTargetError
	if errors.As(err, &unresolved) || errors.As(err, &ambiguous) {
		return r.inner.Execute(ctx, input)
	}
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	// The same JSON the wacli tool returns: it decodes the API's answer and
	// encodes it again, so this does too.
	var decoded map[string]any
	if json.Unmarshal(answer, &decoded) != nil || decoded == nil {
		decoded = map[string]any{"ok": true}
	}
	raw, _ := json.Marshal(decoded)
	return tools.SuccessResult(map[string]any{"raw": string(raw)}), nil
}
