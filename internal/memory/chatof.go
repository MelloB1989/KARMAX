package memory

import "strings"

// WholeChat is the key of the chat that this conversation is, or is a part of:
// for a thread its space or channel. "" when no conversation is known.
func (s Source) WholeChat() string {
	if s.Wider != "" {
		return s.Wider
	}
	return chatOf(s.Conversation)
}

// chatOf reads it from the key alone, for a record from before Wider. A thread of a
// chat space or of a Slack channel is a conversation of its own
// ("conv:gchat:<account>/spaces/<id>/threads/<id>", "conv:slack:<workspace>/<channel>/<ts>"),
// and who is in it is who is in the space or the channel. Any other
// conversation is its own chat. A long key has its end cut off and a hash there:
// when that cut the id of the space too, the thread stays a chat of its own.
func chatOf(conversation string) string {
	rest, ok := strings.CutPrefix(conversation, "conv:")
	channel, id, named := strings.Cut(rest, ":")
	if !ok || !named {
		return conversation
	}
	before, in := "", ""
	if i := strings.Index(id, "/spaces/"); i >= 0 {
		before, in = id[:i+len("/spaces/")], id[i+len("/spaces/"):]
	} else if account, chat, has := strings.Cut(id, "/"); has && channel == "slack" {
		before, in = account+"/", chat
	}
	chat, _, longer := strings.Cut(in, "/")
	if !longer || chat == "" {
		return conversation
	}
	return "conv:" + channel + ":" + before + chat
}
