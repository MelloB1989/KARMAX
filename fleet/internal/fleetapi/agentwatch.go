package fleetapi

import "time"

// PathAgentChat is an agent's slot at its work, read only, for the group
// entries that give agents.watch: GET is AgentChat, GET + PathChatMessages is
// ChatMessages (without after: about the last 200), POST there AgentSteer, POST + PathChatAnswer AgentAnswer, GET + PathChatStream the
// events of a session's stream and EventSession. {slot} is a name as GET
// PathBoard has it, "agent-02:2" with its colon escaped or not.
const PathAgentChat = "/v1/agents/{slot}/chat"

// EventSession is an AgentSession: the slot went on to another task or session.
// What came before is over; what follows is the new one's.
const EventSession = "session"

// AgentChat is what a slot is at.
type AgentChat struct {
	Agent string    `json:"agent"`
	State string    `json:"state"` // as BoardRow.State
	Since time.Time `json:"since,omitzero"`
	Title string    `json:"title,omitempty"`
	// Project and Repo are its task's.
	Project  string        `json:"project,omitempty"`
	Repo     string        `json:"repo,omitempty"`
	Settings *ChatSettings `json:"settings,omitempty"`
	Can      []string      `json:"can"` // CanRead, CanWrite
	// Session is an opaque id of what is shown, "" for nothing: AgentSteer.Seen gives it back.
	Session string `json:"session,omitempty"`
	// Question is what the agent waits for an answer to: one part, without options.
	Question *ChatQuestion `json:"question,omitempty"`
	Why      string        `json:"why"` // Watch*, "" when there is a session to show
}

// AgentChat.Why, ChatMessages.Why and ChatStatus.Why of a slot that shows nothing.
const (
	WatchIdle    = "idle"    // it has no task
	WatchPrivate = "private" // its task is another person's
	WatchOffline = "offline" // its container or host is not there
)

// AgentChat.Can: to watch a slot, and to write to it about its open task.
const (
	CanRead  = "read"
	CanWrite = "write"
)

// AgentSteer is a word to a slot about the task it is at, for agents.steer.
// Request, an id of the writer's own, is done once however often it is sent.
type AgentSteer struct {
	Text    string   `json:"text"`
	Files   []string `json:"files,omitempty"` // as ChatSend's
	Request string   `json:"request"`
	Seen    string   `json:"seen"` // AgentChat.Session or AgentSession.Session: 409 when the slot is at another
}

// AgentAnswer is POST PathAgentChat + PathChatAnswer: ChatAnswer, and Seen as in
// AgentSteer. The first answer counts; 409 for any after it.
type AgentAnswer struct {
	ChatAnswer
	Seen string `json:"seen"`
}

// AgentSteered answers it. Queued: the agent is away, and is told when it is back.
type AgentSteered struct {
	OK     bool `json:"ok"`
	Queued bool `json:"queued,omitempty"`
}

// AgentSession is EventSession's data.
type AgentSession struct {
	Title   string    `json:"title,omitempty"`
	Project string    `json:"project,omitempty"`
	Repo    string    `json:"repo,omitempty"`
	Since   time.Time `json:"since,omitzero"`
	Session string    `json:"session,omitempty"`
}
