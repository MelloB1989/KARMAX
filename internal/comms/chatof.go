package comms

import (
	"context"
	"strings"
	"sync/atomic"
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

// NameResolver turns a send's target that is a contact's name into the chat it
// names, resolved the way the sending channel resolves a name before a send,
// so an answer addressed by name is matched to the chat it goes to. ok is
// false when the name is unknown, or fits more than one chat: a name that
// names no single chat is the same chat as none.
type NameResolver func(ctx context.Context, service, account, target string) (chat string, ok bool)

// ChatResolver is a channel that turns a target given as a contact's name into
// the chat to send to, the same way it resolves a name before a send.
type ChatResolver interface {
	ResolveChat(ctx context.Context, target string) (chat string, ok bool)
}

var nameResolver atomic.Pointer[NameResolver]

// SetNameResolver installs the resolver SameChat uses for a target given as a
// name; nil removes it.
func SetNameResolver(f NameResolver) {
	if f == nil {
		nameResolver.Store(nil)
		return
	}
	nameResolver.Store(&f)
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
	if matchesChat(chat, kind, e.Account, e) {
		return true
	}
	// A target given as a contact's name does not compare to a chat written as
	// a number or a JID, yet it is the same chat. Resolve the name the way the
	// sender does and compare that; a name that fits two chats, or none, is no
	// match.
	if !isAddress(kind, e.Target) {
		if f := nameResolver.Load(); f != nil {
			if resolved, ok := (*f)(context.Background(), kind, strings.TrimSpace(e.Account), strings.TrimSpace(e.Target)); ok && resolved != "" {
				return matchesChat(chat, kind, e.Account, Exit{Service: e.Service, Account: e.Account, Target: resolved, Thread: e.Thread})
			}
		}
	}
	return false
}

// matchesChat is SameChat's comparison of chat (already stripped of its
// prefix) against the exit's target, by the target alone and by account/target.
func matchesChat(chat, kind, account string, e Exit) bool {
	if sameTarget(kind, chat, e) {
		return true
	}
	acc, inner, ok := strings.Cut(chat, "/")
	return ok && (account == "" || strings.EqualFold(strings.TrimSpace(acc), strings.TrimSpace(account))) && sameTarget(kind, inner, e)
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

// isAddress reports whether target already identifies a conversation (a JID, a
// phone number, or a channel's own id), so it names a chat without resolving.
func isAddress(kind, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return true
	}
	if strings.Contains(target, "@") || PrivateChat(kind, target) {
		return true
	}
	if isPhoneKind(kind) {
		return PlainNumber(target) != target || rePhoneNumber.MatchString(target)
	}
	// On another channel an id carries a ":" or is otherwise not a plain word;
	// a bare word is treated as a name to resolve.
	return strings.ContainsAny(target, ":/")
}
