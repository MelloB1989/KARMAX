package fleetapi

// PathChatSettings: POST PathChat + "/{id}/settings" with ChatSet switches a
// session's model or effort, from its next turn on.
const PathChatSettings = "/settings"

// EventSettings is the stream's event with ChatSettings: at its start and when
// they change, for a caller who may switch them.
const EventSettings = "settings"

// ChatSettings is what a session answers with. Model and Effort are left out
// while they are not known, and May for a caller who may not switch.
type ChatSettings struct {
	Model  *ChatModel `json:"model,omitempty"`
	Effort string     `json:"effort,omitempty"` // low, medium, high, xhigh or max
	May    *ChatMay   `json:"may,omitempty"`
}

// ChatModel is a model by the name Claude Code takes, and the one people read.
type ChatModel struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// ChatMay is what the caller may switch a session to.
type ChatMay struct {
	Models []ChatMayModel `json:"models"`
}

type ChatMayModel struct {
	ChatModel
	Efforts []string `json:"efforts,omitempty"`
}

// ChatSet is a switch; what is left out stays as it is.
type ChatSet struct {
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}
