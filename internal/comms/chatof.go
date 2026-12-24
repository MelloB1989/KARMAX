package comms

import (
	"context"
	"strings"
)

// The one way a chat is compared, whoever writes it: a source names a
// conversation "<account>/<chat>" (as the conversation key, "chat:conv:
// <kind>:<account>/<chat>"), a tool or a channel names an account and a
// target apart, a phone chat is a number or a JID. SameChat says whether a
// chat so written is where a send goes.

type exitKey struct{}

// ExitOf is the send being checked at the door; ok false elsewhere.
func ExitOf(ctx context.Context) (Exit, bool) {
	e, ok := ctx.Value(exitKey{}).(Exit)
	return e, ok
}

// ChatOfExit is how a send's chat is written down: "<account>/<target>", or
// the target alone with no account.
func ChatOfExit(e Exit) string {
	t := strings.TrimSpace(e.Target)
	if a := strings.TrimSpace(e.Account); a != "" && t != "" {
		return a + "/" + t
	}
	return t
}

// SameChat reports whether chat, written as above, is where e goes. A chat
// that cannot be told is not the same.
func SameChat(chat string, e Exit) bool {
	chat = strings.TrimSpace(chat)
	if chat == "" || strings.TrimSpace(e.Target) == "" {
		return false
	}
	kind := strings.ToLower(strings.TrimSpace(e.Service))
	chat = strings.TrimPrefix(chat, "chat:")
	if rest, ok := strings.CutPrefix(chat, "conv:"); ok {
		if k, id, ok := strings.Cut(rest, ":"); ok {
			if kind == "" {
				kind = k
			}
			chat = id
		}
	}
	if sameTarget(kind, chat, e) {
		return true
	}
	account, inner, ok := strings.Cut(chat, "/")
	return ok && (e.Account == "" || strings.EqualFold(strings.TrimSpace(account), strings.TrimSpace(e.Account))) && sameTarget(kind, inner, e)
}

// sameTarget: c names e's target, its thread, or a thread within it.
func sameTarget(kind, c string, e Exit) bool {
	t := strings.TrimSpace(e.Target)
	switch {
	case c == t, e.Thread != "" && c == strings.TrimSpace(e.Thread):
		return true
	case strings.EqualFold(c, t), strings.HasPrefix(c, t+"/"):
		return true
	}
	return ChatKey(kind, c) != "" && ChatKey(kind, c) == ChatKey(kind, t)
}
