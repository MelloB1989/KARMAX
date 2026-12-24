package comms

import (
	"regexp"
	"strings"
)

// ChatKey is a chat id in the form it is compared in. Only a WhatsApp id (or a
// phone number) has a server and a device to leave out; on any other channel a
// ":" or an "@" is part of the id, and ids that differ after it are different
// chats, so those compare whole.
func ChatKey(kind, id string) string {
	if isPhoneKind(kind) {
		return normalizeTarget(id)
	}
	return strings.TrimSpace(id)
}

func isPhoneKind(kind string) bool {
	kind = strings.ToLower(strings.TrimSpace(kind))
	return kind == "whatsapp" || kind == "phone"
}

var (
	rePhoneNumber = regexp.MustCompile(`^\+?\d{5,15}$`)
	reSlackDirect = regexp.MustCompile(`^[DUW][A-Z0-9]{6,}$`)
)

// PrivateChat reports whether a chat is known, from its id alone, to be with
// one person. A group is not, and neither is a chat whose id does not say.
func PrivateChat(kind, id string) bool {
	id = strings.TrimSpace(id)
	switch {
	case isPhoneKind(kind):
		user, server, ok := strings.Cut(strings.ToLower(id), "@")
		if ok && server != "s.whatsapp.net" && server != "c.us" && server != "lid" {
			return false
		}
		user, _, _ = strings.Cut(user, ":")
		return rePhoneNumber.MatchString(user)
	case strings.EqualFold(strings.TrimSpace(kind), "slack"):
		return reSlackDirect.MatchString(id)
	}
	return false
}
