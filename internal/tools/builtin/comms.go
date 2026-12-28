package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
)

// sendLimit is how long one comms.send may take, whatever its caller does.
const sendLimit = 2 * time.Minute

type CommsSendTool struct {
	// SendFunc sends a message via the specified channel.
	// Accepts channelID, target, and content. Using a function type
	// avoids circular imports with the comms package.
	SendFunc func(channelID, target, content string) error
	// SendContext, when set, is used instead of SendFunc: it takes the
	// turn's context, which says what the message answers (comms' door) and
	// whether it is asked for again on purpose (comms.WithRepeat).
	SendContext func(ctx context.Context, channelID, target, content string) error
	// SendAgain is SendFunc for a message asked for again on purpose; ctx
	// says so, and which turn asks. Used when SendContext is not set.
	SendAgain func(ctx context.Context, channelID, target, content string) error
	// DefaultChannelID resolves the channel to use when the caller omits
	// channel_id (injected by the runtime; never a hardcoded name).
	DefaultChannelID func() (string, bool)
	// KnownChannelID reports whether a string names a registered channel.
	// Used to catch a channel id passed where a recipient belongs — the two
	// arrive side by side in every event payload and are easy to swap.
	KnownChannelID func(string) bool
	// SentToDefault reports that a message to target went to the channel's
	// default chat, because target is not configured there. Nil is never.
	SentToDefault func(channelID, target string) bool
	// HeardFromSince reports whether the target has written since a time; a new message from them starts a new exchange.
	HeardFromSince func(target string, since time.Time) bool

	// sent remembers who has already been written to recently, so a second
	// send to the same person can say so.
	//
	// A turn is not one model call. The agent answers, asks for a tool, is
	// re-prompted with the tool available, and answers again — and each pass
	// decides independently whether to reply, because nothing in the
	// conversation says the earlier reply actually went out. Observed: one
	// incoming message, three passes, three replies inside eighty-three
	// seconds, each a different reading of the same request ("9:30 PM IST",
	// "9:30 AM EDT", "call set for 9:30 PM IST"). The recipient sees an
	// assistant arguing with itself.
	//
	// This does not forbid the second send. It tells the model the first one
	// landed and what it said, which is the fact it was missing; deciding
	// whether there is anything left to add is the model's job.
	mu   sync.Mutex
	sent map[string]sentNote
}

type sentNote struct {
	at   time.Time
	text string
}

// alreadySaidWindow is how long a delivered message stays worth mentioning
// back to the model. Long enough to span a multi-pass turn, short enough that
// a genuine follow-up minutes later is not second-guessed.
const alreadySaidWindow = 3 * time.Minute

// noteSent records a delivery and reports what was said to the same recipient
// within the window, if anything.
func (t *CommsSendTool) noteSent(target, content string) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sent == nil {
		t.sent = map[string]sentNote{}
	}
	key := strings.ToLower(strings.TrimSpace(target))
	prev, ok := t.sent[key]
	t.sent[key] = sentNote{at: time.Now(), text: content}
	// Old entries go, so this cannot grow with every chat ever written to.
	for k, v := range t.sent {
		if time.Since(v.at) > alreadySaidWindow {
			delete(t.sent, k)
		}
	}
	if !ok || time.Since(prev.at) > alreadySaidWindow {
		return "", false
	}
	if t.HeardFromSince != nil && t.HeardFromSince(target, prev.at) {
		return "", false
	}
	return prev.text, true
}

func (t *CommsSendTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "comms.send", StartsNothing: true, NotesReads: true,
		Description: "Send a message via a communication channel (WhatsApp, Discord, etc.). Omit channel_id to use the default channel. " +
			"On WhatsApp the target may be a contact or group NAME — it is resolved before sending. If the name matches " +
			"several conversations nothing is sent and you get the candidates back; retry with one of their jids.",
		Parameters: comms.RepeatParam("comms.send", json.RawMessage(`{
			"type": "object",
			"properties": {
				"channel_id": {"type": "string", "description": "Which channel to send THROUGH (e.g. 'whatsapp-main'). Optional: defaults to the primary channel. Never put this in 'target'."},
				"target": {"type": "string", "description": "WHO to send to: a chat JID, a phone number, or a contact/group name. When replying, use the incoming event's 'channel_id' field."},
				"to": {"type": "string", "description": "Alias for target."},
				"content": {"type": "string", "description": "The message content to send"}
			},
			"required": ["content"]
		}`)),
	}
}

func (t *CommsSendTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	ctx, input = comms.AskedAgain(ctx, "comms.send", input)
	channelID, _ := input["channel_id"].(string)
	if channelID == "" && t.DefaultChannelID != nil {
		if id, ok := t.DefaultChannelID(); ok {
			channelID = id
		}
	}
	if channelID == "" {
		return tools.ErrorResult(fmt.Errorf("channel_id is required (no default channel is registered)")), nil
	}

	target, _ := input["target"].(string)
	if target == "" {
		target, _ = input["to"].(string)
	}
	if target == "" {
		return tools.ErrorResult(fmt.Errorf("target is required: for a reply, pass the incoming event's channel_id (the chat JID) as target")), nil
	}
	// Every comms.message event carries channel_id (the chat) and
	// karmax_channel_id (the transport) next to each other, and reaching for the
	// wrong one sends the transport's name to WhatsApp as if it were a person.
	// wacli answers "no matches found for \"whatsapp-main\"", which the send
	// path escalated into a critical alert to the operator — a delivery failure
	// reported as a system fault, for what is a caller mistake.
	if t.KnownChannelID != nil && t.KnownChannelID(target) {
		return tools.ErrorResult(fmt.Errorf(
			"%q is a channel, not a recipient — it names HOW to send, not WHO to. "+
				"Pass the conversation as target: for a reply use the incoming event's 'channel_id' "+
				"(the chat JID or phone number), and put %q in 'channel_id' instead",
			target, target)), nil
	}

	content, _ := input["content"].(string)
	for _, alias := range []string{"text", "message"} {
		if content == "" {
			content, _ = input[alias].(string)
		}
	}
	if content == "" {
		return tools.ErrorResult(fmt.Errorf("content is required")), nil
	}

	if t.SendFunc == nil && t.SendContext == nil {
		return tools.ErrorResult(fmt.Errorf("comms send function not configured")), nil
	}

	send := func() error {
		if t.SendContext != nil {
			// The send keeps the turn's values (what it answers) but not its
			// cancelling: a turn past its budget, or a caller that hung up,
			// does not cut a message off half way, as SendFunc never did. It
			// has a limit of its own instead.
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendLimit)
			defer cancel()
			return t.SendContext(sctx, channelID, target, content)
		}
		// A send without the context is still the turn's: the door knows
		// it by the chat (comms.Carry).
		defer comms.Carry(ctx, target)()
		if t.SendAgain != nil && comms.RepeatOf(ctx) {
			return t.SendAgain(ctx, channelID, target, content)
		}
		return t.SendFunc(channelID, target, content)
	}
	if err := send(); err != nil {
		// An ambiguous name is answerable — the candidates come back as data so
		// the next call can name one, instead of the model re-sending to the same
		// unresolvable string or giving up on a message it could deliver.
		var ambiguous *comms.AmbiguousTargetError
		if errors.As(err, &ambiguous) {
			options := make([]map[string]any, 0, len(ambiguous.Candidates))
			for _, c := range ambiguous.Candidates {
				options = append(options, map[string]any{
					"jid": c.JID, "name": c.Name, "phone": c.Phone, "is_group": c.IsGroup,
				})
			}
			return tools.ToolResult{
				Output: map[string]any{
					"status":     "ambiguous_target",
					"target":     ambiguous.Target,
					"candidates": options,
					"hint": "nothing was sent. Retry with one candidate's jid as target. " +
						"If you cannot tell which is right, ask the operator — sending to the wrong one cannot be undone",
				},
				Error:   ambiguous.Error(),
				IsError: true,
			}, nil
		}
		return tools.ErrorResult(fmt.Errorf("failed to send message: %w", err)), nil
	}

	out := map[string]any{
		"channel_id": channelID,
		"target":     target,
		"status":     "sent",
	}
	if t.SentToDefault != nil && t.SentToDefault(channelID, target) {
		out["sent_to_default_chat"] = true
		out["warning"] = fmt.Sprintf("%s isn't configured on this channel, so the message was sent to its default chat. Do not say that %s got it.", target, target)
	}
	if previous, repeat := t.noteSent(target, content); repeat {
		// Another turn may have written it, to a chat that is not this turn's.
		if own := memory.SourceFrom(ctx); target == "" || own.Chat != target || own.Account != channelID {
			memory.SawChat(ctx, channelID, "", target)
		}
		out["already_replied_this_turn"] = true
		out["previous_message"] = previous
		out["note"] = "this message WAS delivered. You had already sent this recipient a message moments ago (quoted above) and they have seen it. " +
			"Do not restate or re-answer it. Send again only if you have something genuinely new to add."
	}
	return tools.SuccessResult(out), nil
}
