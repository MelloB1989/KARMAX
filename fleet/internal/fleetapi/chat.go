package fleetapi

import "time"

// The chat API: Claude Code sessions on fleetd's machine, for people on the
// tailnet. Who may do what is Tailscale's word and customize.yaml's groups;
// no token opens it. See docs/FLEET-CHAT-API.md.
const (
	// PathChat: GET lists the sessions the caller may see (ChatList), POST
	// ChatCreate starts one and answers it. GET PathChat + "/{id}" is one;
	// DELETE ends it. GET PathChat + "/{id}/messages?after=C&wait=S" is its
	// messages after cursor C (ChatMessages), held up to S seconds (at most
	// ChatMaxWait) for the first; POST ChatSend there writes to it.
	PathChat         = "/v1/chat/sessions"
	PathChatMessages = "/messages"
	// PathChatProfiles: GET is the kinds of chat with a fleet agent the caller
	// may start (ChatProfiles).
	PathChatProfiles = "/v1/chat/profiles"
)

const (
	ChatMaxWait = 50       // seconds a GET for messages is held
	ChatMaxText = 64 << 10 // bytes of one message
	ChatMaxOpen = 5        // sessions one login of a group may have
	ChatMaxHeld = 10       // reads one login may have open, and as many writes
)

// RoleGroup is a caller whose device has no tag and whom a group of
// customize.yaml lets in to the chat API alone.
const RoleGroup Role = "group"

// ChatSession.Status.
const (
	ChatStarting = "starting" // Claude Code is not taking messages yet
	ChatWorking  = "working"  // in a turn; a message waits for a pause in it
	ChatIdle     = "idle"     // its turn is over
	ChatAsking   = "asking"   // a dialog waits for a person at its terminal
	ChatEnded    = "ended"    // no Claude Code runs in it any more
)

// ChatSession is one session.
type ChatSession struct {
	ID      string    `json:"id"` // the same over a restart of fleetd
	Title   string    `json:"title"`
	Dir     string    `json:"dir"`
	Status  string    `json:"status"`
	Created time.Time `json:"created"`
	Owner   string    `json:"owner"`           // the login that started it; "operator" for one of the desk's own
	Model   string    `json:"model,omitempty"` // as asked for at its start
	// Warning is why the first message of a new session was not delivered.
	Warning string `json:"warning,omitempty"`
}

// ChatList is GET PathChat.
type ChatList struct {
	Sessions []ChatSession `json:"sessions"`
}

// ChatCreate is POST PathChat's body; Text, when set, is the first message.
type ChatCreate struct {
	Title string `json:"title,omitempty"`
	Dir   string `json:"dir"`
	Model string `json:"model,omitempty"`
	Text  string `json:"text,omitempty"`
}

// ChatSend is a message to a session.
type ChatSend struct {
	Text string `json:"text"`
}

// ChatMessage is one message; Role is TurnUser, TurnAssistant or TurnTool. A
// tool's Text is its input, as JSON, cut when long.
type ChatMessage struct {
	ID   string    `json:"id"`
	Role string    `json:"role"`
	Text string    `json:"text"`
	Tool string    `json:"tool,omitempty"`
	Time time.Time `json:"time"`
}

// ChatMessages is a session's messages after a cursor, oldest first. More
// says there are later ones already: ask again with Cursor.
type ChatMessages struct {
	Messages []ChatMessage `json:"messages"`
	Cursor   string        `json:"cursor"`
	Status   string        `json:"status"`
	More     bool          `json:"more,omitempty"`
}
