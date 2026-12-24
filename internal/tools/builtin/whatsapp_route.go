package builtin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
//   - Nothing to send, or wacli's {"ok":false} (a success to its tool), is an error; "message" is the text.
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

// Manifest is the wacli tool's, and with the send guard on (comms.SendOnce)
// a repeat flag: a message sent a moment ago goes out again only when it
// says it is asked for again.
func (r *routedSend) Manifest() tools.ToolManifest {
	m := r.inner.Manifest()
	if !comms.SendOnce() {
		return m
	}
	var schema map[string]any
	if json.Unmarshal(m.Parameters, &schema) != nil {
		return m
	}
	props, _ := schema["properties"].(map[string]any)
	if props == nil {
		return m
	}
	if _, has := props["repeat"]; has {
		return m
	}
	with := make(map[string]any, len(props)+1)
	for k, v := range props {
		with[k] = v
	}
	with["repeat"] = map[string]any{"type": "boolean",
		"description": "Set only when the person asked for this same message again: an identical message sent a moment ago is otherwise refused as a double."}
	schema["properties"] = with
	if raw, err := json.Marshal(schema); err == nil {
		m.Parameters = raw
	}
	return m
}

func (r *routedSend) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	input = withTextAlias(input)
	str := func(k string) string { s, _ := input[k].(string); return strings.TrimSpace(s) }
	if again, _ := input["repeat"].(bool); again {
		ctx = comms.WithRepeat(ctx)
	}
	if _, has := input["repeat"]; has {
		// Ours, not wacli's.
		rest := make(map[string]any, len(input))
		for k, v := range input {
			if k != "repeat" {
				rest[k] = v
			}
		}
		input = rest
	}
	to, text := str("to"), str("text")
	if text == "" && str("media") == "" {
		return tools.ErrorResult(errors.New("nothing to send: give text, media, or both")), nil
	}
	if to == "" {
		return refused(r.inner.Execute(ctx, input))
	}
	if str("media") != "" {
		var res tools.ToolResult
		var innerErr, guardErr error
		err := r.ch.Exclusive(ctx, to, func(ctx context.Context) error {
			// Once only: the same file and caption to the same chat.
			guardErr = comms.Guarded(ctx, comms.Outgoing{Service: "whatsapp", Account: accountOf(r.ch), Target: to,
				Key: fileKey(str("media")) + " " + str("reply_to"), Text: "[" + filepath.Base(str("media")) + "] " + text}, func(ctx context.Context) error {
				res, innerErr = r.inner.Execute(ctx, input)
				if innerErr == nil && res.IsError {
					return errors.New("not sent")
				}
				return innerErr
			})
			return nil
		})
		if errors.Is(guardErr, comms.ErrDuplicateSend) || errors.Is(guardErr, comms.ErrUnknownOutcome) ||
			errors.Is(guardErr, comms.ErrAnswered) || errors.Is(guardErr, comms.ErrNoEvent) {
			return tools.ErrorResult(guardErr), nil // held back: it did not go
		}
		if err != nil {
			return refused(r.inner.Execute(ctx, input)) // unresolved: the tool says why
		}
		return refused(res, innerErr)
	}
	rawText, _ := input["text"].(string) // as given: not trimmed
	var answer []byte
	err := comms.Guarded(ctx, comms.Outgoing{Service: "whatsapp", Account: accountOf(r.ch), Target: to, Key: str("reply_to"), Text: rawText},
		func(ctx context.Context) (err error) {
			answer, err = r.ch.SendReplying(ctx, to, rawText, str("reply_to"))
			return err
		})
	var unresolved *comms.UnresolvedTargetError
	var ambiguous *comms.AmbiguousTargetError
	if errors.As(err, &unresolved) || errors.As(err, &ambiguous) {
		return refused(r.inner.Execute(ctx, input))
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

// withTextAlias reads "message" as the text, on a copy, when no text is given.
func withTextAlias(in map[string]any) map[string]any {
	msg, ok := in["message"].(string)
	if text, _ := in["text"].(string); !ok || strings.TrimSpace(text) != "" {
		return in
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		if k != "message" {
			out[k] = v
		}
	}
	out["text"] = msg
	return out
}

// refused makes wacli's {"ok":false,"error":...} an error result, keeping its answer for the caller.
func refused(res tools.ToolResult, err error) (tools.ToolResult, error) {
	if err != nil || res.IsError {
		return res, err
	}
	out, _ := res.Output.(map[string]any)
	raw, _ := out["raw"].(string)
	var answer struct {
		OK    *bool  `json:"ok"`
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(raw), &answer) != nil || answer.OK == nil || *answer.OK {
		return res, nil
	}
	reason := strings.TrimSpace(answer.Error)
	if reason == "" {
		reason = "wacli did not send it"
	}
	return tools.ToolResult{Output: res.Output, Error: reason, IsError: true}, nil
}

// accountOf is the channel's id, which the manager's own sends on it are
// written down under, so the tool's sends and the manager's are one ledger.
// A quoted reply is told apart by the message it quotes (Outgoing.Key).
func accountOf(ch ChatSender) string {
	if c, ok := ch.(interface{ ID() string }); ok {
		return c.ID()
	}
	return ""
}

// fileKey names a file by its content, so an updated file under the same
// name is a new send and the same file again is not; its path when it cannot
// be read.
func fileKey(path string) string {
	if !comms.SendOnce() {
		return "" // the guard is off: nothing reads the file
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return path
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
