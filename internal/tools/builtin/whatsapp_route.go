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
	Send(ctx context.Context, target, content string) error
	// Exclusive runs fn holding the target chat's turn.
	Exclusive(ctx context.Context, target string, fn func(context.Context) error) error
}

// RouteWhatsAppSend makes wacli's whatsapp_send_message go through the
// channel, so a reply to another person from the agent or a workflow is paced
// and ordered like any other, instead of talking to wacli directly and landing
// in the middle of a paced send.
//
//   - Plain text goes through ChannelSend: resolved, paced when it is a
//     conversation with one other person, and in the chat's order.
//   - A send with media or reply_to cannot (the channel's Send has neither), so
//     the wacli tool still makes it, but holding the chat's turn: ordered with
//     the text around it, and instant.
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
	if str("media") != "" || str("reply_to") != "" || text == "" {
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
	err := r.ch.Send(ctx, to, input["text"].(string))
	var unresolved *comms.UnresolvedTargetError
	var ambiguous *comms.AmbiguousTargetError
	if errors.As(err, &unresolved) || errors.As(err, &ambiguous) {
		return r.inner.Execute(ctx, input)
	}
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	raw, _ := json.Marshal(map[string]any{"ok": true, "to": to})
	return tools.SuccessResult(map[string]any{"raw": string(raw)}), nil
}
